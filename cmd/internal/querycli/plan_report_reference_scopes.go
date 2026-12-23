package querycli

import (
	"slices"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

// Match independent whole-struct slots only within their own materialization.
// A scalar Field on a later spool read can constrain an earlier slot. Neither
// plan order nor dotted SQL aliases provide an ordinal for that assignment.
func (t referenceTracer) spoolOrigins(build *spannerpb.PlanNode, known []planReportReferenceOrigin) []planReportReferenceOrigin {
	refs := t.spoolReferences(build)
	if len(refs) < 2 {
		return nil
	}
	makers := t.independentConstructors(build)
	if len(makers) != len(refs) {
		return nil
	}
	anchors := map[int32]int32{}
	seen := map[int32]bool{}
	for _, o := range known {
		if o.ConsumerIndex == build.GetIndex() {
			seen[o.ReferenceIndex] = true
		}
		if o.Kind != "field_access" || len(o.Outputs) != 1 || len(o.FieldPath) == 0 {
			continue
		}
		s, src := o.Outputs[0].Spool, o.FieldPath[0].Source
		if s == nil || s.BuildIndex != build.GetIndex() || src == nil {
			continue
		}
		if prev, ok := anchors[s.ReferenceIndex]; ok && prev != src.OperatorIndex {
			return nil
		}
		anchors[s.ReferenceIndex] = src.OperatorIndex
	}
	choices := make([][]int32, len(refs))
	for i, r := range refs {
		fixed, anchored := anchors[r.GetIndex()]
		prefix := scalarSlotReference(r) + "."
		for _, op := range makers {
			if anchored && fixed != op.GetIndex() {
				continue
			}
			if t.constructorMatches(op, prefix) {
				choices[i] = append(choices[i], op.GetIndex())
			}
		}
	}
	if !constrainSpoolChoices(choices) {
		return nil
	}
	var out []planReportReferenceOrigin
	for i, r := range refs {
		if seen[r.GetIndex()] {
			continue
		}
		o := planReportReferenceOrigin{ReferenceIndex: r.GetIndex(), Reference: scalarColumn(r), ConsumerIndex: build.GetIndex()}
		if len(choices[i]) == 1 {
			op := t.nodes[choices[i][0]]
			o.Kind = "spool_struct_fields"
			o.OperatorIndex, o.Operator = op.GetIndex(), op.GetDisplayName()
			o.Outputs = t.localFields(op, scalarSlotReference(r))
			if len(o.Outputs) == 0 {
				return nil
			}
		} else {
			o.Kind = "spool_slot_context"
			o.OperatorIndex, o.Operator = build.GetIndex(), build.GetDisplayName()
			o.CandidateOperators = choices[i]
		}
		out = append(out, o)
	}
	return out
}

// A non-empty constructor may match two whole slots such as v and v.box
// even when no other constructor declares a single matching field.
func (t referenceTracer) competingSpoolPrefix(build, op *spannerpb.PlanNode, slot string) bool {
	for _, link := range build.GetChildLinks() {
		other := scalarSlotReference(t.nodes[link.GetChildIndex()])
		if other != "" && other != slot && t.names[other] == 0 && t.allNamedFieldsMatch(op, other) {
			return true
		}
	}
	return false
}

// Ignore names with a direct definition. Reusing a missing name twice
// would invalidate the one-to-one premise even when the counts agree.
func (t referenceTracer) spoolReferences(build *spannerpb.PlanNode) []*spannerpb.PlanNode {
	var refs []*spannerpb.PlanNode
	names := map[string]bool{}
	for _, link := range build.GetChildLinks() {
		ref := t.nodes[link.GetChildIndex()]
		if ref.GetKind() == spannerpb.PlanNode_RELATIONAL {
			continue
		}
		slot := scalarSlotReference(ref)
		if slot == "" || link.GetType() != "" || link.GetVariable() != "" || t.owner[ref.GetIndex()] != build || names[slot] {
			return nil
		}
		if t.names[slot] == 0 {
			names[slot] = true
			refs = append(refs, ref)
		}
	}
	return refs
}

// A nested constructor may be an input to another constructor rather than
// a separate spool column. Require independent scalar inputs on this path.
func (t referenceTracer) independentConstructors(build *spannerpb.PlanNode) []*spannerpb.PlanNode {
	var makers []*spannerpb.PlanNode
	seen := map[int32]bool{build.GetIndex(): true}
	for parent := build; ; {
		n := t.onlyInput(parent)
		if n == nil || seen[n.GetIndex()] || t.owner[n.GetIndex()] != parent {
			return nil
		}
		seen[n.GetIndex()] = true
		parent = n
		switch n.GetDisplayName() {
		case "Distributed Union", "Compute":
			continue
		case "Compute Struct":
			makers = append(makers, n)
		default:
			return makers
		}
		for _, l := range n.GetChildLinks() {
			expr := t.nodes[l.GetChildIndex()]
			if expr.GetKind() == spannerpb.PlanNode_RELATIONAL {
				continue
			}
			if expr.GetDisplayName() == "Constant" && len(expr.GetChildLinks()) == 0 && len(expr.GetShortRepresentation().GetSubqueries()) == 0 {
				continue
			}
			source, _ := t.namedInput(t.onlyInput(n), scalarSlotReference(expr))
			if source == nil || source.GetDisplayName() == "Compute Struct" {
				return nil
			}
		}
	}
}

func (t referenceTracer) constructorMatches(op *spannerpb.PlanNode, prefix string) bool {
	if len(op.GetChildLinks()) < 2 || t.onlyInput(op) == nil {
		return false
	}
	for _, l := range op.GetChildLinks() {
		child := t.nodes[l.GetChildIndex()]
		if t.owner[l.GetChildIndex()] != op || l.GetType() != "" {
			return false
		}
		if child.GetKind() == spannerpb.PlanNode_RELATIONAL {
			continue
		}
		if child.GetKind() != spannerpb.PlanNode_SCALAR || !strings.HasPrefix(l.GetVariable(), prefix) || l.GetVariable() == prefix {
			return false
		}
	}
	return true
}

// Constructor sets for two prefixes are either nested or disjoint. A
// direct Field read may further restrict a set to a singleton. If k slots
// are confined to the same k constructors, those constructors cannot also
// serve a broader prefix. This also handles two tied slots and a third
// forced one, without enumerating permutations or guessing a tie-breaker.
func constrainSpoolChoices(choices [][]int32) bool {
	reserved := make(map[int32]int)
	for _, group := range choices {
		members := make(map[int32]bool, len(group))
		for _, id := range group {
			members[id] = true
		}
		confined := 0
		for _, other := range choices {
			if len(other) == 0 {
				return false
			}
			// Intersecting sets are nested, so size and one shared
			// member suffice to check containment.
			if len(other) <= len(group) && members[other[0]] {
				confined++
			}
		}
		if confined > len(group) {
			return false
		}
		if confined == len(group) {
			for _, id := range group {
				if size := reserved[id]; size == 0 || size > confined {
					reserved[id] = confined
				}
			}
		}
	}
	for i, group := range choices {
		choices[i] = slices.DeleteFunc(group, func(id int32) bool {
			return reserved[id] != 0 && reserved[id] < len(group)
		})
		if len(choices[i]) == 0 {
			return false
		}
	}
	return true
}

// Resolve a reused batch name only at a consumer of the inner input.
// The outer Split Range can see both spellings. Show both operators there
// without promoting either one to a proven output or a physical column.
func (t referenceTracer) batchCollision(n *spannerpb.PlanNode, slot string) (planReportReferenceOrigin, bool) {
	var o planReportReferenceOrigin
	if t.names[slot] != 2 || len(t.producers[slot]) != 2 {
		return o, false
	}
	var batch, unnest *spannerpb.PlanNode
	for _, id := range t.producers[slot] {
		op := t.nodes[id]
		switch op.GetDisplayName() {
		case "Create Batch":
			batch = op
		case "Array Unnest":
			unnest = op
		default:
			return o, false
		}
		l, ok := outputSlot(op, slot)
		if !ok || l == nil || l.GetType() != "" || !t.ownsScalar(op, l) {
			return o, false
		}
	}
	if batch == nil || unnest == nil || !t.below(unnest, t.onlyInput(batch)) {
		return o, false
	}
	if (n.GetDisplayName() == "Compute Struct" || n.GetDisplayName() == "Sort") && t.onlyInput(n) == unnest {
		l, _ := outputSlot(unnest, slot)
		o.Kind = "input_reference"
		o.OperatorIndex, o.Operator = unnest.GetIndex(), unnest.GetDisplayName()
		o.Outputs = []planReportReferenceOutput{t.describe(unnest, l)}
		return o, true
	}
	for hops := 0; n.GetDisplayName() == "Function" && hops < len(t.nodes); hops++ {
		parent := t.owner[n.GetIndex()]
		if parent.GetDisplayName() == "Distributed Cross Apply" {
			in, mapped := t.ownedInputs(parent)
			if in != batch || mapped == nil {
				return o, false
			}
			for _, l := range parent.GetChildLinks() {
				if l.GetType() == "Split Range" && l.GetChildIndex() == n.GetIndex() {
					o.Kind = "ambiguous_name_context"
					o.OperatorIndex, o.Operator = parent.GetIndex(), parent.GetDisplayName()
					o.CandidateOperators = []int32{batch.GetIndex(), unnest.GetIndex()}
					return o, true
				}
			}
		}
		n = parent
	}
	return o, false
}

// Field reads can constrain the constructor assignment, and a completed
// assignment can then identify more fields. This second pass uses only
// outputs on the chosen constructor, never unrelated global spellings.
// Repeated field names do not encode the requested SQL OFFSET.
func (t referenceTracer) completeSpoolFields(origins []planReportReferenceOrigin) {
	byRef := make(map[int32]*planReportReferenceOrigin)
	for i := range origins {
		o := &origins[i]
		switch o.Kind {
		case "struct_fields", "spool_struct_fields", "spool_projection":
			byRef[o.ReferenceIndex] = o
		}
	}
	for _, o := range origins {
		if o.Kind != "field_access" || len(o.Outputs) != 1 || o.Outputs[0].Spool == nil {
			continue
		}
		slot := o.Outputs[0].Spool
		ref := byRef[slot.ReferenceIndex]
		for hops := 0; ref != nil && ref.Kind == "spool_projection" && hops < len(byRef); hops++ {
			slot = ref.Outputs[0].Spool
			ref = byRef[slot.ReferenceIndex]
		}
		for i := range o.FieldPath {
			step := &o.FieldPath[i]
			if ref == nil || ref.Kind == "spool_projection" || step.Name == "" {
				break
			}
			name := scalarSlotReference(t.nodes[ref.ReferenceIndex]) + "." + step.Name
			op := t.nodes[ref.OperatorIndex]
			var matches []planReportFieldSource
			for _, v := range ref.Outputs {
				if v.Variable != name {
					continue
				}
				if t.owner[v.ChildIndex] != op {
					matches = nil
					break
				}

				matches = append(matches, planReportFieldSource{OperatorIndex: ref.OperatorIndex, Variable: name, ChildIndex: v.ChildIndex})
			}
			if len(matches) != 1 {
				if len(matches) > 1 {
					step.Source = nil
					step.Candidates = matches
				}
				break
			}
			step.Source = &matches[0]
			ref = byRef[matches[0].ChildIndex]
		}
	}
}

// A Compute Struct can describe one whole slot. If two consumers
// imply different slot names for the same operator, neither attribution
// is reliable. Repeated reads of a single slot remain valid. Check after
// assignment because CTE field reads can supply independent evidence.
func excludeConflictingConstructors(origins []planReportReferenceOrigin) []planReportReferenceOrigin {
	slots := make(map[int32]string)
	record := func(id int32, name string) {
		if previous, ok := slots[id]; ok && previous != name {
			slots[id] = "" // Conflicting claims stay unresolved.
			return
		}
		slots[id] = name
	}
	for _, o := range origins {
		switch o.Kind {
		case "struct_fields", "spool_struct_fields", "empty_struct_context":
			record(o.OperatorIndex, strings.TrimPrefix(o.Reference, "$"))
		case "field_access":
			for _, step := range o.FieldPath {
				if src := step.Source; src != nil {
					// Field names can contain dots. Remove exactly the
					// observed suffix, including any embedded dots.
					record(src.OperatorIndex, strings.TrimSuffix(src.Variable, "."+step.Name))
				}
			}
		}
	}
	conflicts := func(src planReportFieldSource) bool {
		name, seen := slots[src.OperatorIndex]
		return seen && name == ""
	}
	return slices.DeleteFunc(origins, func(o planReportReferenceOrigin) bool {
		switch o.Kind {
		case "struct_fields", "spool_struct_fields", "empty_struct_context":
			return slots[o.OperatorIndex] == ""
		case "field_access":
			for i, step := range o.FieldPath {
				if (step.Source != nil && conflicts(*step.Source)) || slices.ContainsFunc(step.Candidates, conflicts) {
					// Retain the original field path without claiming
					// this source or anything reached through it.
					for j := i; j < len(o.FieldPath); j++ {
						o.FieldPath[j].Source = nil
						o.FieldPath[j].Candidates = nil
					}
					break
				}
			}
		}
		return false
	})
}
