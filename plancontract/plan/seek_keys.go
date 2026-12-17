package plan

import (
	"sort"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

// Seek key predicate kinds. A kind describes the shape of one Seek Condition
// conjunct as rendered by the backend; it is not a selectivity or a range
// width claim.
const (
	// SeekKeyPredicateEquality is `$col = operand` (either side) or
	// `IS_NOT_DISTINCT_FROM($col, operand)` (either argument order).
	SeekKeyPredicateEquality = "equality"
	// SeekKeyPredicateRange is a one-sided comparison or BETWEEN.
	SeekKeyPredicateRange = "range"
	// SeekKeyPredicateInList is `$col IN [...]`.
	SeekKeyPredicateInList = "in_list"
	// SeekKeyPredicatePrefix is `STARTS_WITH($col, operand)`.
	SeekKeyPredicatePrefix = "prefix"
	// SeekKeyPredicateNullPoint matches the NULL key value without SQL equality.
	SeekKeyPredicateNullPoint = "null_point"
	// SeekKeyPredicateNotNull is `$col IS NOT NULL`.
	SeekKeyPredicateNotNull = "not_null"
	// SeekKeyPredicateExclusion is `$col != operand` (either side): the scan
	// skips one key value. It is classified whether or not an adjacent range
	// bounds the same column, and it is not an equality.
	SeekKeyPredicateExclusion = "exclusion"
	// SeekKeyPredicateGuard is a conjunct without any Reference, such as a
	// parameter null check or a boolean parameter.
	SeekKeyPredicateGuard = "guard"
	// SeekKeyPredicateOuterGuard is a conjunct that references no column of
	// this scan, where every Reference has exactly one producer in the plan
	// and that producer feeds this scan from the input side of an enclosing
	// apply (a Map child) or of the operator owning a scalar subquery. Like a
	// guard, it does not constrain this scan's keys.
	SeekKeyPredicateOuterGuard = "outer_guard"
	// SeekKeyPredicateUnknown is any other conjunct, including one whose
	// references cannot be proven to be this scan's columns or values
	// produced upstream of it, such as a lost binding or an ambiguous producer.
	SeekKeyPredicateUnknown = "unknown"
)

// SeekKeyPredicate classifies one conjunct of a scan-owned Seek Condition.
// Only a structurally verified top-level AND is split: the parent description
// must equal its children's descriptions joined by " AND ", with optional outer parentheses.
// Column is set only for a single Reference bound by the owning scan, with
// no reference to this scan's columns on the operand side. Bindings are
// matched by their exact variable name, so prime suffixes are never stripped.
// KeyPosition is the zero-based ordinal in KeyColumns, or null when schema
// facts are unavailable or the column is not a declared key column.
type SeekKeyPredicate struct {
	ConditionIndex int32  `json:"condition_index" yaml:"condition_index"`
	Index          int32  `json:"index" yaml:"index"`
	Expression     string `json:"expression" yaml:"expression"`
	Kind           string `json:"kind" yaml:"kind"`
	Operator       string `json:"operator" yaml:"operator"`
	Column         string `json:"column" yaml:"column"`
	KeyPosition    *int64 `json:"key_position" yaml:"key_position"`
}

// seekKeyPredicates splits and classifies the Seek Condition roots of one
// access path. The result is ordered by key position, with predicates that
// have no key position last, then by condition and conjunct index.
func seekKeyPredicates(conditions []ScanCondition, nodes map[int32]*spannerpb.PlanNode, bindings map[string]string, keyColumns []string, upstream func(variable string) bool) []SeekKeyPredicate {
	out := []SeekKeyPredicate{}
	for _, condition := range conditions {
		seen := map[int32]bool{}
		for _, conjunct := range seekConjuncts(nodes[condition.Index], nodes, seen) {
			predicate := classifySeekConjunct(conjunct, nodes, bindings, upstream)
			predicate.ConditionIndex = condition.Index
			if predicate.Column != "" {
				predicate.KeyPosition = declaredKeyPosition(keyColumns, predicate.Column)
			}
			out = append(out, predicate)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.KeyPosition == nil) != (b.KeyPosition == nil) {
			return a.KeyPosition != nil
		}
		if a.KeyPosition != nil && *a.KeyPosition != *b.KeyPosition {
			return *a.KeyPosition < *b.KeyPosition
		}
		if a.ConditionIndex != b.ConditionIndex {
			return a.ConditionIndex < b.ConditionIndex
		}
		return a.Index < b.Index
	})
	return out
}

// leadingEqualityPrefix counts leading declared key columns constrained by an
// equality conjunct. It returns null unless the scan's conditions are
// complete, declared keys are known, and every conjunct was classified.
// Guards and outer guards do not constrain keys and therefore neither extend
// nor end a prefix. An exclusion constrains its key but is not an equality.
func leadingEqualityPrefix(path AccessPath) *int64 {
	if !path.ConditionsComplete || path.DeclaredKeyCount == nil {
		return nil
	}
	equal := map[int64]bool{}
	for _, predicate := range path.SeekKeyPredicates {
		if predicate.Kind == SeekKeyPredicateUnknown {
			return nil
		}
		if predicate.Kind == SeekKeyPredicateEquality && predicate.KeyPosition != nil {
			equal[*predicate.KeyPosition] = true
		}
	}
	var prefix int64
	for prefix < int64(len(path.KeyColumns)) && equal[prefix] {
		prefix++
	}
	return &prefix
}

func declaredKeyPosition(keyColumns []string, column string) *int64 {
	position := int64(-1)
	for i, key := range keyColumns {
		if key == column {
			position = int64(i)
			break
		}
		// Spanner identifiers are case-insensitive. Accept a case-folded
		// match only when it is unique.
		if strings.EqualFold(key, column) {
			if position >= 0 {
				return nil
			}
			position = int64(i)
		}
	}
	if position < 0 {
		return nil
	}
	return &position
}

// seekConjuncts returns the conjunct nodes of a condition root. A node that
// cannot be split is returned as a single conjunct; a missing root yields one
// placeholder so that the caller still reports an unknown predicate.
func seekConjuncts(root *spannerpb.PlanNode, nodes map[int32]*spannerpb.PlanNode, seen map[int32]bool) []*spannerpb.PlanNode {
	root = unwrapSeekNode(root, nodes)
	if root == nil {
		return []*spannerpb.PlanNode{nil}
	}
	if seen[root.GetIndex()] {
		return nil
	}
	seen[root.GetIndex()] = true
	children, ok := functionChildren(root, nodes)
	if !ok || len(children) < 2 {
		return []*spannerpb.PlanNode{root}
	}
	descriptions := make([]string, 0, len(children))
	for _, child := range children {
		descriptions = append(descriptions, child.GetShortRepresentation().GetDescription())
	}
	conjunction := strings.Join(descriptions, " AND ")
	rendered := root.GetShortRepresentation().GetDescription()
	if rendered != conjunction && rendered != "("+conjunction+")" {
		return []*spannerpb.PlanNode{root}
	}
	var out []*spannerpb.PlanNode
	for _, child := range children {
		out = append(out, seekConjuncts(child, nodes, seen)...)
	}
	return out
}

// unwrapSeekNode follows Function nodes whose single child is a Function with
// an identical description, as emitted for some Apply-side seek conditions.
func unwrapSeekNode(node *spannerpb.PlanNode, nodes map[int32]*spannerpb.PlanNode) *spannerpb.PlanNode {
	seen := map[int32]bool{}
	for node != nil && !seen[node.GetIndex()] {
		seen[node.GetIndex()] = true
		children, ok := functionChildren(node, nodes)
		if !ok || len(children) != 1 || children[0].GetDisplayName() != "Function" ||
			children[0].GetShortRepresentation().GetDescription() != node.GetShortRepresentation().GetDescription() {
			return node
		}
		node = children[0]
	}
	return node
}

// functionChildren returns the resolved scalar children of a Function node.
// It fails when the node is not a Function or any child link is dangling.
func functionChildren(node *spannerpb.PlanNode, nodes map[int32]*spannerpb.PlanNode) ([]*spannerpb.PlanNode, bool) {
	if node == nil || node.GetDisplayName() != "Function" || node.GetKind() != spannerpb.PlanNode_SCALAR {
		return nil, false
	}
	children := make([]*spannerpb.PlanNode, 0, len(node.GetChildLinks()))
	for _, link := range node.GetChildLinks() {
		child := nodes[link.GetChildIndex()]
		if child == nil || child.GetKind() != spannerpb.PlanNode_SCALAR {
			return nil, false
		}
		children = append(children, child)
	}
	return children, true
}

func classifySeekConjunct(node *spannerpb.PlanNode, nodes map[int32]*spannerpb.PlanNode, bindings map[string]string, upstream func(variable string) bool) SeekKeyPredicate {
	predicate := SeekKeyPredicate{Kind: SeekKeyPredicateUnknown}
	if node == nil {
		predicate.Index = -1
		return predicate
	}
	predicate.Index = node.GetIndex()
	description := node.GetShortRepresentation().GetDescription()
	predicate.Expression = description
	bound, references, unbound, complete := scalarReferences(node, nodes, bindings)
	if !complete {
		return predicate
	}
	if references == 0 {
		// No Reference at all: parameters, constants or functions of them.
		predicate.Kind = SeekKeyPredicateGuard
		return predicate
	}
	if bound == 0 {
		// Every reference must be positively traced to an upstream producer;
		// a lost or ambiguous binding stays unknown.
		if upstream == nil {
			return predicate
		}
		for _, variable := range unbound {
			if !upstream(variable) {
				return predicate
			}
		}
		predicate.Kind = SeekKeyPredicateOuterGuard
		return predicate
	}
	children, ok := functionChildren(node, nodes)
	if !ok || bound != 1 {
		return predicate
	}
	desc := func(i int) string { return children[i].GetShortRepresentation().GetDescription() }
	column := func(i int) string {
		child := children[i]
		if child.GetDisplayName() != "Reference" {
			return ""
		}
		return bindings[strings.TrimPrefix(child.GetShortRepresentation().GetDescription(), "$")]
	}
	set := func(kind, operator, name string) SeekKeyPredicate {
		predicate.Kind, predicate.Operator, predicate.Column = kind, operator, name
		return predicate
	}
	// bound == 1 and the column is a direct child, so the remaining operands
	// cannot reference another column of this scan.
	switch len(children) {
	case 1:
		if name := column(0); name != "" {
			switch description {
			case "ISNULL(" + desc(0) + ")", "(" + desc(0) + " IS NULL)":
				return set(SeekKeyPredicateNullPoint, "IS NULL", name)
			case "ISNOTNULL(" + desc(0) + ")", "(" + desc(0) + " IS NOT NULL)":
				return set(SeekKeyPredicateNotNull, "IS NOT NULL", name)
			}
		}
	case 2:
		if description == "IS_NOT_DISTINCT_FROM("+desc(0)+", "+desc(1)+")" {
			for i := range 2 {
				if name := column(i); name != "" {
					return set(SeekKeyPredicateEquality, "IS_NOT_DISTINCT_FROM", name)
				}
			}
		}
		if name := column(0); name != "" && description == "STARTS_WITH("+desc(0)+", "+desc(1)+")" {
			return set(SeekKeyPredicatePrefix, "STARTS_WITH", name)
		}
		// The backend renders both != and <> as !=; only the observed
		// spelling is recognized.
		for _, operator := range []string{"=", "!=", "<", "<=", ">", ">="} {
			if description != "("+desc(0)+" "+operator+" "+desc(1)+")" {
				continue
			}
			for i := range 2 {
				if name := column(i); name != "" {
					kind := SeekKeyPredicateRange
					switch operator {
					case "=":
						kind = SeekKeyPredicateEquality
					case "!=":
						kind = SeekKeyPredicateExclusion
					}
					return set(kind, operator, name)
				}
			}
		}
	case 3:
		if name := column(0); name != "" && description == "BETWEEN("+desc(0)+", "+desc(1)+", "+desc(2)+")" {
			return set(SeekKeyPredicateRange, "BETWEEN", name)
		}
	}
	if len(children) >= 2 {
		if name := column(0); name != "" && strings.HasPrefix(description, "("+desc(0)+" IN ") && strings.HasSuffix(description, ")") {
			return set(SeekKeyPredicateInList, "IN", name)
		}
	}
	return predicate
}

// scalarReferences counts Reference occurrences in a scalar subtree,
// separately counting those bound to this scan's columns, and returns the
// variable names of the other references. Shared DAG nodes
// are counted once per occurrence, so `$k = $k` built from one Reference node
// still has two bound references. Anything that could hide a reference counts
// as incomplete, which prevents classifying either a guard or a key comparison: subqueries,
// dangling links, cycles, nodes other than Function, Parameter, Constant and
// Reference, a compact non-constant leaf whose text mentions `$`, and oversized trees.
func scalarReferences(root *spannerpb.PlanNode, nodes map[int32]*spannerpb.PlanNode, bindings map[string]string) (bound, total int, unbound []string, complete bool) {
	complete = true
	const budget = 4096
	steps := 0
	active := map[int32]bool{}
	var visit func(*spannerpb.PlanNode)
	visit = func(node *spannerpb.PlanNode) {
		steps++
		if steps > budget || active[node.GetIndex()] || node.GetKind() != spannerpb.PlanNode_SCALAR {
			complete = false
			return
		}
		description := node.GetShortRepresentation().GetDescription()
		switch node.GetDisplayName() {
		case "Reference":
			total++
			variable := strings.TrimPrefix(description, "$")
			if _, ok := bindings[variable]; ok {
				bound++
			} else {
				unbound = append(unbound, variable)
			}
			return
		case "Function", "Parameter", "Constant":
		default:
			complete = false
			return
		}
		if node.GetDisplayName() != "Constant" && len(node.GetChildLinks()) == 0 && strings.Contains(description, "$") {
			// A compact expression can omit a reference. In a Constant leaf the dollar sign is data.
			complete = false
			return
		}
		active[node.GetIndex()] = true
		defer delete(active, node.GetIndex())
		for _, link := range node.GetChildLinks() {
			child := nodes[link.GetChildIndex()]
			if child == nil {
				complete = false
				return
			}
			visit(child)
			if !complete {
				return
			}
		}
	}
	if root == nil {
		return 0, 0, nil, false
	}
	visit(root)
	return bound, total, unbound, complete
}
