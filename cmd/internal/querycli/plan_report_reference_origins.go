package querycli

import (
	"fmt"
	"strconv"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

// These annotations explain selected scalar references. In particular,
// field links and an adjacent ordering operator are not whole-value definitions.
// Keep them out of the scan's column bindings and contract input.
type planReportReferenceOrigin struct {
	ReferenceIndex     int32                       `json:"reference_index" yaml:"reference_index"`
	Reference          string                      `json:"reference" yaml:"reference"`
	ConsumerIndex      int32                       `json:"consumer_index" yaml:"consumer_index"`
	Kind               string                      `json:"kind" yaml:"kind"`
	OperatorIndex      int32                       `json:"operator_index" yaml:"operator_index"`
	Operator           string                      `json:"operator" yaml:"operator"`
	CandidateOperators []int32                     `json:"candidate_operator_indices,omitempty" yaml:"candidate_operator_indices,omitempty"`
	FieldPath          []planReportFieldStep       `json:"field_path,omitempty" yaml:"field_path,omitempty"`
	Outputs            []planReportReferenceOutput `json:"outputs,omitempty" yaml:"outputs,omitempty"`
}

type planReportFieldSource struct {
	OperatorIndex int32  `json:"operator_index" yaml:"operator_index"`
	Variable      string `json:"variable" yaml:"variable"`
	ChildIndex    int32  `json:"child_index" yaml:"child_index"`
}

type planReportFieldStep struct {
	Candidates []planReportFieldSource `json:"candidates,omitempty" yaml:"candidates,omitempty"`
	Source     *planReportFieldSource  `json:"source,omitempty" yaml:"source,omitempty"`
	Index      int32                   `json:"index" yaml:"index"`
	Name       string                  `json:"name,omitempty" yaml:"name,omitempty"`
	Ordinal    *int32                  `json:"ordinal,omitempty" yaml:"ordinal,omitempty"`
}

// A SpoolScan can rename a value each time a CTE is read. The slot
// ordinal addresses a SpoolBuild input and says nothing about field offsets.
type planReportSpoolInput struct {
	ScanIndex      int32  `json:"scan_index" yaml:"scan_index"`
	SlotIndex      int32  `json:"slot_index" yaml:"slot_index"`
	Slot           string `json:"slot" yaml:"slot"`
	BuildIndex     int32  `json:"build_index" yaml:"build_index"`
	ReferenceIndex int32  `json:"reference_index" yaml:"reference_index"`
	Reference      string `json:"reference" yaml:"reference"`
}

type planReportReferenceOutput struct {
	Spool          *planReportSpoolInput    `json:"spool,omitempty" yaml:"spool,omitempty"`
	DuplicateName  bool                     `json:"duplicate_name,omitempty" yaml:"duplicate_name,omitempty"`
	Variable       string                   `json:"variable" yaml:"variable"`
	ChildIndex     int32                    `json:"child_index" yaml:"child_index"`
	Expression     string                   `json:"expression" yaml:"expression"`
	InputReference string                   `json:"input_reference,omitempty" yaml:"input_reference,omitempty"`
	Scan           *planReportReferenceScan `json:"scan,omitempty" yaml:"scan,omitempty"`
}

type planReportReferenceScan struct {
	Index  int32  `json:"index" yaml:"index"`
	Target string `json:"target" yaml:"target"`
	Column string `json:"column" yaml:"column"`
}

// Unlike the exact-match candidates on scan conditions, these references
// depend on the consumer's link type and the shape of its input.
type referenceTracer struct {
	*scanLineage
	names      map[string]int
	owner      map[int32]*spannerpb.PlanNode
	arrayRoles map[*spannerpb.PlanNode_ChildLink]bool
}

func planReportReferenceDetails(plan *spannerpb.QueryPlan, paths []planReportAccessPath) ([]planReportReferenceOrigin, []planReportComputedField) {
	l := newScanLineage(plan, paths)
	if l == nil {
		return nil, nil
	}
	// A dangling declaration must not make another declaration look unique.
	t := referenceTracer{
		scanLineage: l,
		names:       map[string]int{},
		owner:       map[int32]*spannerpb.PlanNode{},
		arrayRoles:  map[*spannerpb.PlanNode_ChildLink]bool{},
	}
	for _, n := range plan.GetPlanNodes() {
		// A nested ARRAY field can also have an unlabelled Scalar
		// link on the same constructor. Count that pair as one use
		// regardless of link order. A second declaration or another
		// parent still invalidates ownership.
		arrayFields := map[int32]bool{}
		if n.GetDisplayName() == "Compute Struct" && n.GetKind() == spannerpb.PlanNode_RELATIONAL {
			for _, link := range n.GetChildLinks() {
				i := link.GetChildIndex()
				if link.GetType() == "" && link.GetVariable() != "" &&
					l.nodes[i].GetKind() == spannerpb.PlanNode_SCALAR && l.nodes[i].GetDisplayName() == "Array Subquery" {
					arrayFields[i] = true
				}
			}
		}
		for _, link := range n.GetChildLinks() {
			if link == nil {
				return nil, nil
			}
			i := link.GetChildIndex()
			if link.GetType() == "Scalar" && link.GetVariable() == "" && arrayFields[i] {
				delete(arrayFields, i)
				t.arrayRoles[link] = true
				continue
			}
			if _, seen := t.owner[i]; seen {
				t.owner[i] = nil
			} else {
				t.owner[i] = n
			}
			if name := link.GetVariable(); name != "" {
				t.names[name]++
			}
		}
	}
	var out []planReportReferenceOrigin
	var computed []planReportComputedField
	var pending []*spannerpb.PlanNode
	for _, n := range plan.GetPlanNodes() {
		if len(n.GetShortRepresentation().GetSubqueries()) != 0 {
			continue
		}
		if n.GetDisplayName() == "Field" {
			if field, ok := t.computedField(n); ok {
				computed = append(computed, field)
			}
		}
		for _, link := range n.GetChildLinks() {
			ref := l.nodes[link.GetChildIndex()]
			slot := scalarSlotReference(ref)
			if slot == "" || t.owner[ref.GetIndex()] != n {
				continue
			}
			origin, ok := t.origin(n, link, slot)
			if !ok && n.GetDisplayName() == "SpoolBuild" && n.GetKind() == spannerpb.PlanNode_RELATIONAL && t.names[slot] == 0 &&
				(len(pending) == 0 || pending[len(pending)-1] != n) {
				pending = append(pending, n)
			}
			if ok {
				origin.ReferenceIndex = ref.GetIndex()
				origin.Reference = scalarColumn(ref)
				origin.ConsumerIndex = n.GetIndex()
				out = append(out, origin)
			}
		}
	}
	for _, build := range pending {
		out = append(out, t.spoolOrigins(build, out)...)
	}
	t.completeSpoolFields(out)
	return excludeConflictingConstructors(out), computed
}

func (t referenceTracer) origin(n *spannerpb.PlanNode, link *spannerpb.PlanNode_ChildLink, slot string) (planReportReferenceOrigin, bool) {
	var o planReportReferenceOrigin
	var op *spannerpb.PlanNode
	var output *spannerpb.PlanNode_ChildLink
	switch {
	case n.GetDisplayName() == "Field":
		op, output, o.FieldPath = t.fieldSource(n, slot)
		if op == nil {
			return o, false
		}
		o.Kind = "field_access"
		o.Outputs = []planReportReferenceOutput{t.describe(op, output)}
		if s := o.Outputs[0].Spool; s != nil {
			t.traceSpoolFields(s, o.FieldPath)
		}
	case t.names[slot] > 1:
		return t.batchCollision(n, slot)
	case t.names[slot] == 1 && n.GetDisplayName() == "SpoolBuild" && n.GetKind() == spannerpb.PlanNode_RELATIONAL &&
		link.GetVariable() == "" && link.GetType() == "":
		// An explicitly projected CTE value may itself come from another
		// materialization. Record each link, including the intermediate slot.
		op, output = t.namedInput(t.onlyInput(n), slot)
		if op == nil || op == n || t.owner[output.GetChildIndex()] != op {
			return o, false
		}
		value := t.describe(op, output)
		if value.Spool == nil || value.Spool.BuildIndex == n.GetIndex() {
			return o, false
		}
		o.Kind = "spool_projection"
		o.Outputs = []planReportReferenceOutput{value}
	case t.names[slot] == 1:
		// An exact spelling always takes priority over a diagnostic fallback.
		return o, false
	case n.GetDisplayName() == "Serialize Result" && link.GetType() == "" && link.GetVariable() == "" && slot == "ChangeRecord":
		op = t.onlyInput(n)
		if op.GetDisplayName() != "ChangeStream TVF" {
			return o, false
		}
		o.Kind = "change_stream_context"
	case n.GetDisplayName() == "Minor Sort" && link.GetType() == "MajorKey" &&
		(slot == "map_order_batch_index" || (slot == "map_order_batch_index (ASC NULLS FIRST)" && t.names["map_order_batch_index"] == 0)):
		// Adjacent operator only. There is no named definition in this shape.
		op = t.onlyInput(n)
		if op.GetDisplayName() != "MiniBatchAssign" {
			return o, false
		}
		o.Kind = "batch_order_context"
	case orderingReferenceLink(n, link):
		name, kind := orderingSlot(slot)
		if kind == "" {
			return o, false
		}
		op, output = t.namedInput(t.onlyInput(n), name)
		if op == nil || op == n {
			return o, false
		}
		o.Kind = kind
		o.Outputs = []planReportReferenceOutput{t.describe(op, output)}
	default:
		op = t.structInput(n, link, slot)
		if op.GetDisplayName() != "Compute Struct" || op.GetKind() != spannerpb.PlanNode_RELATIONAL {
			return o, false
		}
		o.Kind = "struct_fields"
		if n.GetDisplayName() == "Create Batch" && strings.HasSuffix(link.GetVariable(), ".Batch") && len(op.GetChildLinks()) == 1 && t.onlyInput(op) != nil && !t.hasField(slot) {
			o.Kind = "empty_struct_context"
		} else if o.Outputs = t.fields(op, slot); len(o.Outputs) == 0 {
			return o, false
		} else if n.GetDisplayName() == "SpoolBuild" && t.competingSpoolPrefix(n, op, slot) {
			// Only the one-to-one spool assignment can disambiguate these.
			return o, false
		}
	}
	if op.GetDisplayName() == "" {
		return o, false
	}
	o.OperatorIndex = op.GetIndex()
	o.Operator = op.GetDisplayName()
	return o, true
}

// A shared branch can have different scopes at different uses. Only
// attribute a source when the incoming edge is unique. This constraint
// applies to report diagnostics and does not change scan-column proofs.
func (t referenceTracer) ownedInputs(n *spannerpb.PlanNode) (*spannerpb.PlanNode, *spannerpb.PlanNode) {
	input, mapped := t.relationalInputs(n)
	if (input != nil && t.owner[input.GetIndex()] != n) || (mapped != nil && t.owner[mapped.GetIndex()] != n) {
		return nil, nil
	}
	return input, mapped
}

func (t referenceTracer) ownsScalar(op *spannerpb.PlanNode, link *spannerpb.PlanNode_ChildLink) bool {
	child := t.nodes[link.GetChildIndex()]
	return op != nil && child.GetKind() == spannerpb.PlanNode_SCALAR && child.GetDisplayName() != "" && t.owner[child.GetIndex()] == op
}

func (t referenceTracer) onlyInput(n *spannerpb.PlanNode) *spannerpb.PlanNode {
	input, mapped := t.ownedInputs(n)
	if mapped != nil || n == input {
		return nil
	}
	return input
}

// Read names from consecutive scalar Field nodes, never by splitting a
// description. A field may itself contain a dot or repeat a previous name.
// Require one named output on the input side of the enclosing relation.
func (t referenceTracer) fieldSource(n *spannerpb.PlanNode, slot string) (*spannerpb.PlanNode, *spannerpb.PlanNode_ChildLink, []planReportFieldStep) {
	if t.names[slot] != 1 || len(t.producers[slot]) != 1 {
		return nil, nil, nil
	}
	op := t.nodes[t.producers[slot][0]]
	output, ok := outputSlot(op, slot)
	if !ok || output == nil || !t.ownsScalar(op, output) {
		return nil, nil, nil
	}
	var steps []planReportFieldStep
	for n.GetDisplayName() == "Field" && len(steps) < len(t.nodes) {
		step, ok := fieldStep(n)
		links := n.GetChildLinks()
		if !ok || n.GetKind() != spannerpb.PlanNode_SCALAR || len(links) != 1 || links[0].GetType() != "" || links[0].GetVariable() != "" || len(n.GetShortRepresentation().GetSubqueries()) != 0 {
			return nil, nil, nil
		}
		steps = append(steps, step)
		n = t.owner[n.GetIndex()]
	}
	for hops := 0; n.GetKind() == spannerpb.PlanNode_SCALAR && hops < len(t.nodes); hops++ {
		n = t.owner[n.GetIndex()]
	}
	if n.GetKind() == spannerpb.PlanNode_RELATIONAL && n != op && (t.below(op, n) || t.fromApplyInput(op, n)) {
		return op, output, steps
	}
	return nil, nil, nil
}

// A spool slot gives the whole reference. Field metadata gives exactly one
// name, including any dots. Their combination can identify a single field
// even when two constructors share the same prefix. The next level needs a
// new Reference on that field link. Do not flatten a nested path.
func (t referenceTracer) traceSpoolFields(s *planReportSpoolInput, steps []planReportFieldStep) {
	input := t.onlyInput(t.nodes[s.BuildIndex])
	root := scalarSlotReference(t.nodes[s.ReferenceIndex])
	for i, step := range steps {
		if root == "" || t.names[root] != 0 || step.Name == "" {
			return
		}
		name := root + "." + step.Name
		op, link := t.namedInput(input, name)
		if op.GetDisplayName() != "Compute Struct" || op.GetKind() != spannerpb.PlanNode_RELATIONAL ||
			link.GetType() != "" || t.owner[link.GetChildIndex()] != op || !t.allNamedFieldsMatch(op, root) {
			return
		}
		steps[i].Source = &planReportFieldSource{OperatorIndex: op.GetIndex(), Variable: name, ChildIndex: link.GetChildIndex()}
		root = scalarSlotReference(t.nodes[link.GetChildIndex()])
		input = t.onlyInput(op)
	}
}

func fieldStep(n *spannerpb.PlanNode) (planReportFieldStep, bool) {
	md := n.GetMetadata().GetFields()
	step := planReportFieldStep{Index: n.GetIndex(), Name: md["name"].GetStringValue()}
	if step.Name != "" {
		return step, md["index"] == nil
	}
	idx := md["index"].GetStringValue()
	v, err := strconv.ParseInt(idx, 10, 32)
	if md["name"] != nil || err != nil || v < 0 || strconv.FormatInt(v, 10) != idx {
		return step, false
	}
	pos := int32(v)
	step.Ordinal = &pos
	return step, true
}

// A Field in an Apply map can reference a struct carried by the input.
// Ordinary Compute nodes may project the inner side before the Apply.
// Keep this traversal separate from the stricter scan-column proof.
func (t referenceTracer) fromApplyInput(op, use *spannerpb.PlanNode) bool {
	for hops := 0; hops < len(t.nodes); hops++ {
		parents := t.parents[use.GetIndex()]
		if len(parents) != 1 {
			return false
		}
		parent := parents[0]
		input, mapped := t.ownedInputs(parent)
		switch parent.GetDisplayName() {
		case "Cross Apply", "Outer Apply", "Distributed Cross Apply":
			if mapped == use && t.below(op, input) {
				return true
			}
			if input == nil || mapped == nil {
				return false
			}
		case "Compute":
			if input != use || mapped != nil {
				return false
			}
		default:
			if !lineagePassThrough(parent) || input != use || mapped != nil {
				return false
			}
		}
		use = parent
	}
	return false
}

// Follow a single chain of relational parents up to the use site or
// a correlated Apply input. Scalar subqueries have their own scope.
func (t referenceTracer) below(node, root *spannerpb.PlanNode) bool {
	for hops := 0; root != nil && node != nil && hops < len(t.nodes); hops++ {
		if node == root {
			return true
		}
		parents := t.parents[node.GetIndex()]
		if len(parents) != 1 {
			break
		}
		node = parents[0]
	}
	return false
}

// Choose the input branch from the consumer. A CTE can stack multiple
// Compute Struct operators, including one for a value in an outer field.
// Follow projections on that branch only. Reject mixed prefixes in fields.
func (t referenceTracer) structInput(n *spannerpb.PlanNode, link *spannerpb.PlanNode_ChildLink, slot string) *spannerpb.PlanNode {
	var input *spannerpb.PlanNode
	switch {
	case n.GetDisplayName() == "Create Batch" && link.GetType() == "" && n.GetKind() == spannerpb.PlanNode_RELATIONAL,
		n.GetDisplayName() == "Array Subquery" && link.GetType() == "" && n.GetKind() == spannerpb.PlanNode_SCALAR:
		input = t.onlyInput(n)
		if input.GetDisplayName() == "Limit" {
			input = t.onlyInput(input)
		}
	case n.GetDisplayName() == "Compute Struct" && n.GetKind() == spannerpb.PlanNode_RELATIONAL && link.GetType() == "" && link.GetVariable() != "",
		n.GetDisplayName() == "SpoolBuild" && link.GetType() == "" && link.GetVariable() == "" && n.GetKind() == spannerpb.PlanNode_RELATIONAL,
		n.GetDisplayName() == "Sort Limit" && link.GetType() == "Value" && n.GetKind() == spannerpb.PlanNode_RELATIONAL:
		input = t.onlyInput(n)
	case n.GetDisplayName() == "Function" && n.GetKind() == spannerpb.PlanNode_SCALAR && link.GetType() == "" && link.GetVariable() == "":
		// Only the argument consumes this struct. No lineage through the
		// function result is implied, even for a formatting function.
		outer := t.owner[n.GetIndex()]
		if outer.GetDisplayName() != "Compute" || outer.GetKind() != spannerpb.PlanNode_RELATIONAL {
			return nil
		}
		input = t.onlyInput(outer)
		if input.GetDisplayName() != "Compute Struct" {
			return nil
		}
	case n.GetDisplayName() == "Array Constructor" && link.GetType() == "" && n.GetKind() == spannerpb.PlanNode_SCALAR:
		outer := t.owner[n.GetIndex()]
		if outer.GetDisplayName() != "Compute Struct" || len(n.GetChildLinks()) != 1 {
			return nil
		}
		apply := t.onlyInput(outer)
		if apply.GetDisplayName() == "Compute Struct" {
			input = apply
			break
		}
		if apply.GetDisplayName() != "Cross Apply" {
			return nil
		}
		left, right := t.ownedInputs(apply)
		if left == nil || left == right || right == outer {
			return nil
		}
		input = right
	case n.GetDisplayName() == "Distributed Cross Apply" && link.GetType() == "Map" && link.GetVariable() != "":
		left, right := t.ownedInputs(n)
		if left == nil || left == right {
			return nil
		}
		input = right
	default:
		return nil
	}
	for hops := 0; input != nil && input != n && hops < len(t.nodes); hops++ {
		switch input.GetDisplayName() {
		case "Distributed Union", "Compute":
		case "Compute Struct":
			if len(input.GetChildLinks()) == 1 {
				return input
			}
			for _, field := range input.GetChildLinks() {
				if strings.HasPrefix(field.GetVariable(), slot+".") {
					return input
				}
			}
		default:
			return nil
		}
		input = t.onlyInput(input)
	}
	return nil
}

func (t referenceTracer) hasField(slot string) bool {
	for name := range t.names {
		if strings.HasPrefix(name, slot+".") {
			return true
		}
	}
	return false
}

// A field name can contain a dot. "v.box.Y" alone cannot establish
// that a constructor with a sibling "v.Z" builds "v.box".
func (t referenceTracer) allNamedFieldsMatch(op *spannerpb.PlanNode, slot string) bool {
	prefix := slot + "."
	for _, link := range op.GetChildLinks() {
		name := link.GetVariable()
		if name == "" {
			// Only a relational input or a paired subquery role may
			// lack a field name. A partial list cannot prove the slot.
			if !t.arrayRoles[link] && t.nodes[link.GetChildIndex()].GetKind() != spannerpb.PlanNode_RELATIONAL {
				return false
			}
			continue
		}
		if !strings.HasPrefix(name, prefix) || name == prefix {
			return false
		}
	}
	return true
}

func (t referenceTracer) localFields(op *spannerpb.PlanNode, slot string) []planReportReferenceOutput {
	if !t.allNamedFieldsMatch(op, slot) {
		return nil
	}
	var out []planReportReferenceOutput
	for _, link := range op.GetChildLinks() {
		name := link.GetVariable()
		if name == "" {
			continue
		}
		if link.GetType() != "" || !t.ownsScalar(op, link) {
			return nil
		}
		field := t.describe(op, link)
		_, unique := outputSlot(op, name)
		field.DuplicateName = !unique
		out = append(out, field)
	}
	return out
}

func (t referenceTracer) fields(op *spannerpb.PlanNode, slot string) []planReportReferenceOutput {
	prefix := slot + "."
	// Never collect fields from another producer. A dotted alias in the
	// input is harmless only if the constructor actually reads that output.
	var from *spannerpb.PlanNode
	for name := range t.names {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if len(t.producers[name]) != t.names[name] {
			return nil
		}
		for _, idx := range t.producers[name] {
			if idx == op.GetIndex() {
				continue
			}
			if from == nil {
				from = t.dottedInput(op, prefix)
			}
			if from == nil || idx != from.GetIndex() || t.names[name] != 1 {
				return nil
			}
		}
	}
	return t.localFields(op, slot)
}

// A Sort can rename the array value. Follow the actual scalar edge through
// its named projection without stripping a prefix such as "sort_".
func (t referenceTracer) dottedInput(op *spannerpb.PlanNode, prefix string) *spannerpb.PlanNode {
	input := t.onlyInput(op)
	if !t.constructorMatches(op, prefix) {
		return nil
	}
	for _, l := range op.GetChildLinks() {
		slot := scalarSlotReference(t.nodes[l.GetChildIndex()])
		if t.names[slot] != 1 {
			continue
		}
		array := input
		if input.GetDisplayName() == "Sort" {
			key, ok := outputSlot(input, slot)
			if !ok || key == nil || (key.GetType() != "Key" && key.GetType() != "Value") || t.owner[key.GetChildIndex()] != input {
				continue
			}
			slot = scalarSlotReference(t.nodes[key.GetChildIndex()])
			array = t.onlyInput(input)
			if array == nil || t.owner[array.GetIndex()] != input {
				continue
			}
		}
		if array.GetDisplayName() != "Array Unnest" || !strings.HasPrefix(slot, prefix) || t.names[slot] != 1 {
			continue
		}
		src, ok := outputSlot(array, slot)
		if ok && src != nil && src.GetType() == "" && t.owner[src.GetChildIndex()] == array && t.nodes[src.GetChildIndex()].GetKind() == spannerpb.PlanNode_SCALAR {
			return array
		}
	}
	return nil
}

func orderingSlot(slot string) (string, string) {
	const desc = " (DESC)"
	const asc = " (ASC NULLS FIRST)"
	for _, order := range []struct{ suffix, kind string }{{desc, "descending_key"}, {asc, "ascending_key"}} {
		base, ok := strings.CutSuffix(slot, order.suffix)
		if ok && base != "" && !strings.HasSuffix(base, desc) && !strings.HasSuffix(base, asc) {
			return base, order.kind
		}
	}
	return "", ""
}

func orderingReferenceLink(n *spannerpb.PlanNode, link *spannerpb.PlanNode_ChildLink) bool {
	if n.GetKind() != spannerpb.PlanNode_RELATIONAL {
		return false
	}
	switch n.GetDisplayName() {
	case "Sort", "Sort Limit":
		return link.GetType() == "Key"
	case "Minor Sort", "Minor Sort Limit":
		return link.GetType() == "MajorKey" || link.GetType() == "MinorKey"
	case "Distributed Union":
		return link.GetType() == "" && link.GetVariable() == ""
	}
	return false
}

// Require a unique named scalar output visible through this input. A shared
// name elsewhere, a different branch or a projection boundary is not enough.
func (t referenceTracer) namedInput(input *spannerpb.PlanNode, slot string) (*spannerpb.PlanNode, *spannerpb.PlanNode_ChildLink) {
	if t.names[slot] != 1 {
		return nil, nil
	}
	for hops := 0; input != nil && hops < len(t.nodes); hops++ {
		if link, ok := outputSlot(input, slot); ok && link != nil {
			if !t.ownsScalar(input, link) {
				break
			}
			return input, link
		}
		next, other := t.ownedInputs(input)
		switch input.GetDisplayName() {
		case "Cross Apply", "Distributed Cross Apply":
			if next == nil || other == nil {
				return nil, nil
			}
			input = t.producerSide(slot, input, next, other)
		case "Merge Join":
			if input.GetMetadata().GetFields()["join_type"].GetStringValue() != "INNER" {
				return nil, nil
			}
			left, right := t.joinInputs(input, "Left", "Right")
			if left == nil || right == nil {
				return nil, nil
			}
			input = t.producerSide(slot, input, left, right)
		// Compute adds expressions to its input row. The direct output
		// check above consumes any new slot before we follow the row.
		// Keep this diagnostic traversal separate from scan bindings.
		case "Compute", "MiniBatchAssign", "MiniBatchKeyOrder", "RowCount", "Compute Struct":
			if other != nil {
				return nil, nil
			}
			input = next
		default:
			if !lineagePassThrough(input) || other != nil {
				return nil, nil
			}
			input = next
		}
	}
	return nil, nil
}

func (t referenceTracer) describe(op *spannerpb.PlanNode, link *spannerpb.PlanNode_ChildLink) planReportReferenceOutput {
	expr := t.nodes[link.GetChildIndex()]
	out := planReportReferenceOutput{Variable: link.GetVariable(), ChildIndex: expr.GetIndex(), Expression: expr.GetDisplayName()}
	if scalarSlotReference(expr) != "" {
		out.InputReference = scalarColumn(expr)
	}
	// Only direct references preserve a column. A computed key or a constant
	// still has a named output and a scalar index, but no proven scan column.
	for hops := 0; op != nil && hops < len(t.nodes); hops++ {
		if op.GetDisplayName() == "SpoolScan" {
			if link.GetType() == "" && t.owner[link.GetChildIndex()] == op {
				out.Spool = t.spoolInput(op, link)
			}
			break
		}
		if op.GetDisplayName() == "Scan" {
			scan := t.scans[op.GetIndex()]
			col := scalarColumn(t.nodes[link.GetChildIndex()])
			if scan != nil && scan.ScanTarget != "" && !strings.HasPrefix(scan.ScanTarget, "$") && link.GetType() == "" && col != "" && !strings.HasPrefix(col, "$") {
				out.Scan = &planReportReferenceScan{Index: scan.ScanIndex, Target: scan.ScanTarget, Column: col}
			}
			break
		}
		slot := scalarSlotReference(t.nodes[link.GetChildIndex()])
		if base, kind := orderingSlot(slot); kind != "" && orderingReferenceLink(op, link) && t.names[slot] == 0 {
			slot = base
		}
		input, mapped := t.ownedInputs(op)
		if op.GetDisplayName() == "Hash Join" {
			input = t.hashOutputInput(op, link)
		}
		if slot == "" || mapped != nil {
			break
		}
		op, link = t.namedInput(input, slot)
	}
	return out
}

// A projected Hash Join value names its source side on the scalar link.
// Only follow a direct reference through a complete, unambiguous pair of
// relational inputs. The scan-column and contract walkers stay independent.
func (t referenceTracer) hashOutputInput(join *spannerpb.PlanNode, output *spannerpb.PlanNode_ChildLink) *spannerpb.PlanNode {
	build, probe := t.joinInputs(join, "Build", "Probe")
	switch output.GetType() {
	case "Build":
		return build
	case "Probe":
		return probe
	}
	return nil
}

func (t referenceTracer) joinInputs(join *spannerpb.PlanNode, first, second string) (*spannerpb.PlanNode, *spannerpb.PlanNode) {
	var a, b *spannerpb.PlanNode
	for _, l := range join.GetChildLinks() {
		child := t.nodes[l.GetChildIndex()]
		if child.GetKind() == spannerpb.PlanNode_SCALAR {
			continue
		}
		if child.GetKind() != spannerpb.PlanNode_RELATIONAL || l.GetVariable() != "" || t.owner[child.GetIndex()] != join {
			return nil, nil
		}
		switch {
		case l.GetType() == first && a == nil:
			a = child
		case l.GetType() == second && b == nil:
			b = child
		default:
			return nil, nil
		}
	}
	if a == nil || b == nil || a == b {
		return nil, nil
	}
	return a, b
}

// Match the slot displayed by SpoolScan against a single build on the
// input side of an Apply. Never infer a source by stripping a numeric suffix.
func (t referenceTracer) spoolInput(scan *spannerpb.PlanNode, link *spannerpb.PlanNode_ChildLink) *planReportSpoolInput {
	slot := scalarColumn(t.nodes[link.GetChildIndex()])
	name := scan.GetMetadata().GetFields()["spool_name"].GetStringValue()
	if name == "" || !strings.HasPrefix(slot, "Spool["+name+"#") {
		return nil
	}
	var build *spannerpb.PlanNode
	for _, n := range t.nodes {
		if n.GetDisplayName() != "SpoolBuild" || n.GetMetadata().GetFields()["spool_name"].GetStringValue() != name {
			continue
		}
		if build != nil {
			return nil
		}
		build = n
	}
	if build == nil || t.onlyInput(build) == nil || len(t.parents[build.GetIndex()]) != 1 {
		return nil
	}
	apply := t.parents[build.GetIndex()][0]
	in, mapped := t.ownedInputs(apply)
	if apply.GetDisplayName() != "Cross Apply" || in != build || !t.below(scan, mapped) {
		return nil
	}
	var match *planReportSpoolInput
	ordinal := 0
	for _, l := range build.GetChildLinks() {
		ref := t.nodes[l.GetChildIndex()]
		if ref.GetKind() == spannerpb.PlanNode_RELATIONAL {
			continue
		}
		if l.GetVariable() != "" || l.GetType() != "" || scalarSlotReference(ref) == "" {
			return nil
		}
		if t.owner[ref.GetIndex()] != build {
			return nil
		}
		if slot == fmt.Sprintf("Spool[%s#%d]", name, ordinal) {
			match = &planReportSpoolInput{
				ScanIndex: scan.GetIndex(), SlotIndex: link.GetChildIndex(), Slot: slot,
				BuildIndex: build.GetIndex(), ReferenceIndex: ref.GetIndex(), Reference: scalarColumn(ref),
			}
		}
		ordinal++
	}
	return match
}

func referenceLabel(label string) string {
	if strings.ContainsAny(label, "\r\n") {
		return strconv.Quote(label)
	}
	return label
}

func writeReferenceOriginsMarkdown(b *strings.Builder, origins []planReportReferenceOrigin) {
	if len(origins) == 0 {
		return
	}
	b.WriteString("Reference origins\n\n```text\n")
	for _, o := range origins {
		fmt.Fprintf(b, "#%d %q [%s] -> #%d %s (consumer #%d)\n", o.ReferenceIndex, o.Reference, o.Kind, o.OperatorIndex, referenceLabel(o.Operator), o.ConsumerIndex)
		if len(o.CandidateOperators) > 0 {
			fmt.Fprint(b, "  candidate operators")
			for _, id := range o.CandidateOperators {
				fmt.Fprintf(b, " #%d", id)
			}
			b.WriteByte('\n')
		}
		for _, step := range o.FieldPath {
			if step.Ordinal != nil {
				fmt.Fprintf(b, "  field #%d offset %d\n", step.Index, *step.Ordinal)
			} else {
				fmt.Fprintf(b, "  field #%d %q", step.Index, step.Name)
				if src := step.Source; src != nil {
					fmt.Fprintf(b, " <- Compute Struct #%d %q <- #%d", src.OperatorIndex, src.Variable, src.ChildIndex)
				}
				for _, c := range step.Candidates {
					fmt.Fprintf(b, " [candidate #%d %q <- #%d]", c.OperatorIndex, c.Variable, c.ChildIndex)
				}
				b.WriteByte('\n')
			}
		}
		for _, v := range o.Outputs {
			fmt.Fprintf(b, "  %q <- #%d %s", v.Variable, v.ChildIndex, referenceLabel(v.Expression))
			if v.DuplicateName {
				b.WriteString(" (duplicate name)")
			}
			if v.InputReference != "" {
				fmt.Fprintf(b, " %q", v.InputReference)
			}
			if s := v.Spool; s != nil {
				if s.ScanIndex != o.OperatorIndex {
					fmt.Fprintf(b, " <- SpoolScan #%d slot #%d", s.ScanIndex, s.SlotIndex)
				}
				fmt.Fprintf(b, " %q <- SpoolBuild #%d input #%d %q", s.Slot, s.BuildIndex, s.ReferenceIndex, s.Reference)
			}
			if s := v.Scan; s != nil {
				fmt.Fprintf(b, " <- #%d %q.%q", s.Index, s.Target, s.Column)
			}
			b.WriteByte('\n')
		}
	}
	b.WriteString("```\n\n")
}

func planFieldStepJSONSchema(includeSource bool) map[string]interface{} {
	properties := map[string]interface{}{
		"index":   nonNegativeIntegerSchema("Scalar Field PlanNode index."),
		"name":    stringSchema("Field name recorded in metadata."),
		"ordinal": nonNegativeIntegerSchema("Zero-based offset when Field metadata supplies an index."),
	}
	named := map[string]interface{}{"required": []string{"name"}}
	offset := map[string]interface{}{"required": []string{"ordinal"}}
	if includeSource {
		source := objectSchema([]interface{}{"operator_index", "variable", "child_index"}, map[string]interface{}{
			"operator_index": nonNegativeIntegerSchema("Compute Struct containing the field output."),
			"variable":       stringSchema("Complete output name on the constructor."),
			"child_index":    nonNegativeIntegerSchema("Scalar expression for this field."),
		})
		properties["source"] = source
		candidates := arraySchema(source)
		candidates["minItems"] = 2
		properties["candidates"] = candidates
		// Only a named field can match constructor outputs, with a unique
		// source or multiple candidates. An ordinal carries no such link.
		named["not"] = map[string]interface{}{"required": []string{"source", "candidates"}}
		offset["not"] = anyRequired("source", "candidates")
	}
	field := objectSchema([]interface{}{"index"}, properties)
	field["oneOf"] = []interface{}{named, offset}
	field["not"] = map[string]interface{}{"required": []string{"name", "ordinal"}}
	return field
}

func planReferenceOriginJSONSchema() map[string]interface{} {
	scan := objectSchema([]interface{}{"index", "target", "column"}, map[string]interface{}{
		"index":  nonNegativeIntegerSchema("Scan PlanNode index."),
		"target": stringSchema("Scan target in the captured plan."),
		"column": stringSchema("Column read through a chain of direct references."),
	})
	output := objectSchema([]interface{}{"variable", "child_index", "expression"}, map[string]interface{}{
		"variable":    stringSchema("Verbatim output link variable."),
		"child_index": nonNegativeIntegerSchema("Scalar output PlanNode index."),
		"expression":  stringSchema("Scalar node display name."),
		"spool": objectSchema([]interface{}{"scan_index", "slot_index", "slot", "build_index", "reference_index", "reference"}, map[string]interface{}{
			"scan_index":      nonNegativeIntegerSchema("SpoolScan PlanNode index."),
			"slot_index":      nonNegativeIntegerSchema("Scalar slot PlanNode index on SpoolScan."),
			"slot":            stringSchema("Slot read by SpoolScan."),
			"build_index":     nonNegativeIntegerSchema("Matching SpoolBuild index."),
			"reference_index": nonNegativeIntegerSchema("Scalar reference at the observed slot ordinal."),
			"reference":       stringSchema("Verbatim reference on SpoolBuild."),
		}),
		"input_reference": stringSchema("Verbatim input symbol for a direct slot reference."),
		"scan":            scan,
		"duplicate_name":  boolSchema("The same field name occurs on another child of this Compute Struct."),
	})
	candidates := arraySchema(nonNegativeIntegerSchema("Candidate operator with no uniquely assigned source."))
	candidates["minItems"] = 2
	return objectSchema([]interface{}{"reference_index", "reference", "consumer_index", "kind", "operator_index", "operator"}, map[string]interface{}{
		"reference_index":            nonNegativeIntegerSchema("Scalar Reference PlanNode index."),
		"reference":                  stringSchema("Verbatim reference including any sort direction."),
		"consumer_index":             nonNegativeIntegerSchema("PlanNode index with the link to the reference."),
		"kind":                       enumSchema([]interface{}{"descending_key", "ascending_key", "struct_fields", "spool_struct_fields", "spool_projection", "input_reference", "ambiguous_name_context", "spool_slot_context", "field_access", "batch_order_context", "empty_struct_context", "change_stream_context"}, "Evidence for a sort key, struct field access, related field outputs or operator context."),
		"operator_index":             nonNegativeIntegerSchema("PlanNode index for the observed evidence."),
		"operator":                   stringSchema("Display name of the operator carrying the evidence."),
		"candidate_operator_indices": candidates,
		"field_path":                 arraySchema(planFieldStepJSONSchema(true)),
		"outputs":                    arraySchema(output),
	})
}
