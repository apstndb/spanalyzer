package querycli

import (
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/sqlinspect"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

// annotateScanRelationships adds logical hints and physical lineage to the
// access paths. declared holds the scan targets of the target's own catalog:
// its DDL tables resolve table references even when the optimizer removed
// their scans, for example by join elimination over a foreign key.
func annotateScanRelationships(sql string, plan *spannerpb.QueryPlan, paths []planReportAccessPath, declared []plancontract.ScanTarget) {
	if len(paths) == 0 {
		return
	}
	visible := map[string]bool{}
	for _, path := range paths {
		if path.BaseTable != "" {
			visible[strings.ToLower(path.BaseTable)] = true
		}
	}
	for _, target := range declared {
		name := strings.ToLower(target.Name)
		// Builtin system tables are views over metadata, not DDL tables.
		if target.Kind != "table" || name == "" ||
			strings.HasPrefix(name, "information_schema.") || strings.HasPrefix(name, "spanner_sys.") {
			continue
		}
		visible[name] = true
	}
	counts, repeated := scanRelationshipOccurrences(sql, visible)
	lineage := newScanLineage(plan, paths)
	for i := range paths {
		path := &paths[i]
		if path.ScanTargetKind != "table" {
			continue
		}
		base := strings.ToLower(path.BaseTable)
		count := counts[base]
		if count > 0 {
			path.LogicalTableReferenceCount = &count
		}
		if repeated[base] {
			path.RelationshipHint = "self_join_input"
		}
		if lineage == nil {
			continue
		}
		source, ok := lineage.primaryKeySource(path)
		if !ok {
			continue
		}
		path.PhysicalSourceIndexScan = &source
		if count == 1 {
			path.RelationshipHint = "index_back_join_candidate"
			path.SourceIndexScan = &source
		}
	}
}

// scanRelationshipOccurrences counts logical table references in a query,
// UPDATE or DELETE. A reference resolves through lexically scoped WITH names:
// CTE i is visible to later CTEs and to its query body, and inside its own
// body its name still names a table. Every other one-part FROM name, the DML
// target and a schema-qualified path name a table.
//
// A reference's use count is syntactic: one in the statement body, and for a
// reference inside a CTE the sum of the use counts of that CTE's references.
// It is not an execution count; correlation can still run one source many
// times. counts holds the number of a table's references when every one of
// them has use count 1. A reference in an unused or reused CTE leaves its
// table without a count, because the PLAN can evaluate a CTE once or per
// reference. One counted reference lets us attribute a proven physical lookup
// to it. With several, the same PLAN shape can feed a lookup from another
// reference's index scan.
//
// repeated identifies tables whose references all sit in one SELECT block's
// FROM clause. It is textual and ignores use counts: a self-join inside a
// reused CTE is still a self-join, although its table has no count and no
// single-owner hint.
//
// A visible table has a base-table scan in the PLAN or is a DDL table of the
// target's catalog. Views, synonyms, TVFs, GRAPH_TABLE, nested DML and other
// sources that can hide references make the statement opaque. A two-part path
// is a schema-qualified table only when its first part names no range
// variable or alias in the statement; otherwise it can be a correlated array
// path such as s.Arr that happens to spell a declared table. Pipe operators
// parse only when they add no relation (memefish supports SELECT, WHERE, AS,
// SET and LIMIT); their subqueries are walked like any other.
func scanRelationshipOccurrences(sql string, visible map[string]bool) (counts map[string]int, repeated map[string]bool) {
	statements, _, err := sqlinspect.ParseWithIntervalOperands("", sql, memefish.ParseStatements)
	if err != nil || len(statements) != 1 {
		return nil, nil
	}

	// cte is a WITH definition. uses holds the definition that contains each
	// reference to it; nil stands for the statement body.
	type cte struct {
		uses         []*cte
		multiplicity int
		resolved     bool
	}
	type scope struct {
		parent *scope
		name   string
		def    *cte
	}
	lookup := func(env *scope, name string) *cte {
		for ; env != nil; env = env.parent {
			if env.name == name {
				return env.def
			}
		}
		return nil
	}
	type reference struct {
		name  string
		owner *cte
		block *ast.Select
	}
	var refs []reference
	opaque := false
	// Range variables: table names, implicit path tail names, CTE names, FROM
	// aliases, pipe AS names and the DML target name anywhere in the
	// statement. Scopes are not resolved for path qualifiers, so a qualifier
	// that names one in any scope fails closed, even when the name is not
	// visible at the path. Select-list aliases cannot qualify a FROM path.
	ranges := map[string]bool{}
	selectAliases := map[*ast.AsAlias]bool{}
	var qualifiers []string
	// blocks maps a direct FROM table of a SELECT block to that block.
	blocks := map[ast.Node]*ast.Select{}
	table := func(node ast.Node, name string, owner *cte) {
		refs = append(refs, reference{strings.ToLower(name), owner, blocks[node]})
	}

	var walk func(root ast.Node, env *scope, owner *cte)
	walk = func(root ast.Node, env *scope, owner *cte) {
		ast.Inspect(root, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.Query:
				inner := env
				if n.With != nil {
					for _, c := range n.With.CTEs {
						def := &cte{}
						walk(c.QueryExpr, inner, def)
						name := strings.ToLower(c.Name.Name)
						inner = &scope{inner, name, def}
						ranges[name] = true
					}
				}
				walk(n.Query, inner, owner)
				if n.OrderBy != nil {
					walk(n.OrderBy, inner, owner)
				}
				if n.Limit != nil {
					walk(n.Limit, inner, owner)
				}
				for _, op := range n.PipeOperators {
					if as, ok := op.(*ast.PipeAs); ok {
						ranges[strings.ToLower(as.Alias.Name)] = true
					}
					walk(op, inner, owner)
				}
				return false
			case *ast.TVFCallExpr, *ast.GraphTableExpr, *ast.UpdateItemDML:
				opaque = true
			case *ast.Alias:
				selectAliases[n.As] = true
			case *ast.AsAlias:
				if !selectAliases[n] {
					ranges[strings.ToLower(n.Alias.Name)] = true
				}
			case *ast.TableName:
				name := strings.ToLower(n.Table.Name)
				ranges[name] = true
				if def := lookup(env, name); def != nil {
					def.uses = append(def.uses, owner)
				} else {
					table(n, n.Table.Name, owner)
				}
			case *ast.PathTableExpr:
				ids := n.Path.Idents
				// Without AS, a path's last part is its implicit range variable
				// (FROM app.Records, Records.Arr). WITH OFFSET applies only to
				// arrays, and its default name is offset.
				if n.As == nil {
					ranges[strings.ToLower(ids[len(ids)-1].Name)] = true
				}
				if n.WithOffset != nil {
					opaque = true
					if n.WithOffset.As == nil {
						ranges["offset"] = true
					}
				}
				if len(ids) == 2 {
					table(n, ids[0].Name+"."+ids[1].Name, owner)
					qualifiers = append(qualifiers, strings.ToLower(ids[0].Name))
				} else {
					opaque = true
				}
			case *ast.Select:
				if n.From == nil {
					break
				}
				if direct, ok := directFromTables(n.From.Source); ok {
					for _, t := range direct {
						blocks[t] = n
					}
				}
			}
			return true
		})
	}

	switch stmt := statements[0].(type) {
	case *ast.QueryStatement:
		walk(stmt, nil, nil)
	case *ast.Update:
		dmlTarget(stmt.TableName, stmt.As, ranges, &qualifiers, &opaque, func(name string) { table(nil, name, nil) })
		walk(stmt, nil, nil)
	case *ast.Delete:
		dmlTarget(stmt.TableName, stmt.As, ranges, &qualifiers, &opaque, func(name string) { table(nil, name, nil) })
		walk(stmt, nil, nil)
	default:
		return nil, nil
	}
	for _, ref := range refs {
		if !visible[ref.name] {
			opaque = true
		}
	}
	for _, qualifier := range qualifiers {
		if ranges[qualifier] {
			opaque = true
		}
	}
	if opaque {
		return nil, nil
	}

	// A definition's use count is the sum of its references' use counts; the
	// statement body counts once. Non-recursive WITH makes the uses acyclic.
	// Only 0, 1 and more matter, so the sum saturates at 2: chained CTEs that
	// each reference the previous one twice would otherwise overflow.
	var multiplicity func(def *cte) int
	multiplicity = func(def *cte) int {
		if def == nil {
			return 1
		}
		if !def.resolved {
			def.resolved = true
			for _, use := range def.uses {
				if def.multiplicity += multiplicity(use); def.multiplicity >= 2 {
					def.multiplicity = 2
					break
				}
			}
		}
		return def.multiplicity
	}
	counts = map[string]int{}
	total := map[string]int{}
	withheld := map[string]bool{}
	perBlock := map[*ast.Select]map[string]int{}
	for _, ref := range refs {
		total[ref.name]++
		if multiplicity(ref.owner) == 1 {
			counts[ref.name]++
		} else {
			withheld[ref.name] = true
		}
		if ref.block != nil {
			if perBlock[ref.block] == nil {
				perBlock[ref.block] = map[string]int{}
			}
			perBlock[ref.block][ref.name]++
		}
	}
	for name := range withheld {
		delete(counts, name)
	}
	repeated = map[string]bool{}
	for _, block := range perBlock {
		for name, count := range block {
			if count > 1 && count == total[name] {
				repeated[name] = true
			}
		}
	}
	return counts, repeated
}

// dmlTarget records an UPDATE or DELETE target: one part names a table and
// two parts a schema-qualified table. Its alias or last part is a range
// variable of the statement.
func dmlTarget(path *ast.Path, as *ast.AsAlias, ranges map[string]bool, qualifiers *[]string, opaque *bool, table func(string)) {
	ids := path.Idents
	if as == nil {
		ranges[strings.ToLower(ids[len(ids)-1].Name)] = true
	}
	switch len(ids) {
	case 1:
		table(ids[0].Name)
	case 2:
		table(ids[0].Name + "." + ids[1].Name)
		*qualifiers = append(*qualifiers, strings.ToLower(ids[0].Name))
	default:
		*opaque = true
	}
}

// directFromTables returns the table sources of a FROM clause made only of
// tables and joins of tables. Its callers use the nodes to associate each
// table reference with its SELECT block.
func directFromTables(expr ast.TableExpr) ([]ast.Node, bool) {
	switch t := expr.(type) {
	case *ast.TableName:
		return []ast.Node{t}, true
	case *ast.PathTableExpr:
		if len(t.Path.Idents) != 2 || t.WithOffset != nil {
			return nil, false
		}
		return []ast.Node{t}, true
	case *ast.Join:
		left, ok := directFromTables(t.Left)
		if !ok {
			return nil, false
		}
		right, ok := directFromTables(t.Right)
		return append(left, right...), ok
	}
	return nil, false
}

type scanLineage struct {
	nodes   map[int32]*spannerpb.PlanNode
	parents map[int32][]*spannerpb.PlanNode
	scans   map[int32]*planReportAccessPath
	// producers maps a slot name to every relational node that declares it
	// through a child link variable.
	producers map[string][]int32
}

func newScanLineage(plan *spannerpb.QueryPlan, paths []planReportAccessPath) *scanLineage {
	l := &scanLineage{
		nodes:     make(map[int32]*spannerpb.PlanNode, len(plan.GetPlanNodes())),
		parents:   make(map[int32][]*spannerpb.PlanNode),
		scans:     make(map[int32]*planReportAccessPath, len(paths)),
		producers: make(map[string][]int32),
	}
	for _, node := range plan.GetPlanNodes() {
		if node == nil || node.GetIndex() < 0 || l.nodes[node.GetIndex()] != nil {
			return nil
		}
		l.nodes[node.GetIndex()] = node
	}
	for _, node := range plan.GetPlanNodes() {
		if node.GetKind() != spannerpb.PlanNode_RELATIONAL {
			continue
		}
		for _, link := range node.GetChildLinks() {
			if link.GetVariable() != "" {
				l.producers[link.GetVariable()] = append(l.producers[link.GetVariable()], node.GetIndex())
			}
			if child := l.nodes[link.GetChildIndex()]; child.GetKind() == spannerpb.PlanNode_RELATIONAL {
				l.parents[child.GetIndex()] = append(l.parents[child.GetIndex()], node)
			}
		}
	}
	for i := range paths {
		l.scans[paths[i].ScanIndex] = &paths[i]
	}
	return l
}

func (l *scanLineage) primaryKeySource(path *planReportAccessPath) (int32, bool) {
	if path.BaseTable == "" || !path.ConditionsComplete || !path.HasSeekCondition || len(path.KeyColumns) == 0 ||
		path.LeadingEqualityPrefix == nil || *path.LeadingEqualityPrefix != int64(len(path.KeyColumns)) {
		return 0, false
	}
	target := l.nodes[path.ScanIndex]
	input := l.applyInput(target, false)
	if input == nil {
		return 0, false
	}
	// The supported routes follow one input chain. Keep the scan identity as
	// part of the proof if future routes can choose between producers.
	var source int32
	traced := false
	seenKeys := map[int64]bool{}
	type invariantKey struct {
		column, operator string
		value            *spannerpb.PlanNode
	}
	var invariants []invariantKey
	for _, predicate := range path.SeekKeyPredicates {
		if predicate.Kind != plancontract.SeekKeyPredicateEquality || predicate.KeyPosition == nil {
			continue
		}
		pos := *predicate.KeyPosition
		if pos < 0 || pos >= int64(len(path.KeyColumns)) {
			return 0, false
		}
		column := path.KeyColumns[pos]
		seenKeys[pos] = true
		// A key bound to a parameter or literal does not come from the apply
		// input. It is accepted below only if the source index scan binds the
		// same key column to the same value.
		if value := l.seekInvariant(target, l.nodes[predicate.Index], column); value != nil {
			invariants = append(invariants, invariantKey{column, predicate.Operator, value})
			continue
		}
		operand := l.seekOperand(target, l.nodes[predicate.Index], column)
		got, key := l.traceOutput(input, operand)
		if got == nil || got.ScanTargetKind != "secondary_index" || !strings.EqualFold(got.BaseTable, path.BaseTable) ||
			!strings.EqualFold(key, column) || (traced && source != got.ScanIndex) {
			return 0, false
		}
		source = got.ScanIndex
		traced = true
	}
	if !traced || len(seenKeys) != len(path.KeyColumns) {
		return 0, false
	}
	for _, key := range invariants {
		if !l.indexBindsInvariant(l.scans[source], key.column, key.operator, key.value) {
			return 0, false
		}
	}
	return source, true
}

// indexBindsInvariant reports whether the source index scan has a complete
// equality seek on column with the same operator and the same parameter or
// literal. Every row the index returns then carries that value, so the
// lookup's invariant binding equals the index row's own key component.
func (l *scanLineage) indexBindsInvariant(index *planReportAccessPath, column, operator string, value *spannerpb.PlanNode) bool {
	if index == nil || !index.ConditionsComplete || !index.HasSeekCondition {
		return false
	}
	scan := l.nodes[index.ScanIndex]
	for _, predicate := range index.SeekKeyPredicates {
		if predicate.Kind != plancontract.SeekKeyPredicateEquality || predicate.KeyPosition == nil ||
			!strings.EqualFold(predicate.Column, column) || predicate.Operator != operator {
			continue
		}
		if sameInvariant(l.seekInvariant(scan, l.nodes[predicate.Index], column), value) {
			return true
		}
	}
	return false
}

// seekInvariant returns the parameter or literal operand of a binary
// equality whose other operand is the scan's own column. Expressions,
// references and typed NULL literals are not invariants here.
//
// Omni plan nodes carry no SQL type for either operand: a Parameter has only
// {name, type: "scalar"} metadata and a Constant has none. Both equalities
// compare the same key column with the same operator, so equal operands also
// have equal types. A NULL parameter value yields the same plan; with the same
// operator on both sides it selects the same rows in the index and the lookup.
func (l *scanLineage) seekInvariant(scan, predicate *spannerpb.PlanNode, column string) *spannerpb.PlanNode {
	links := predicate.GetChildLinks()
	if len(links) != 2 {
		return nil
	}
	for i, link := range links {
		local := scalarSlotReference(l.nodes[link.GetChildIndex()])
		if local == "" {
			continue
		}
		binding, unique := outputSlot(scan, local)
		if !unique || binding == nil || binding.GetType() != "" || !strings.EqualFold(column, scalarColumn(l.nodes[binding.GetChildIndex()])) {
			continue
		}
		value := l.nodes[links[1-i].GetChildIndex()]
		switch value.GetDisplayName() {
		case "Parameter", "Constant":
		default:
			continue
		}
		description := value.GetShortRepresentation().GetDescription()
		if value.GetKind() != spannerpb.PlanNode_SCALAR || len(value.GetChildLinks()) != 0 ||
			len(value.GetShortRepresentation().GetSubqueries()) != 0 || description == "" ||
			(value.GetDisplayName() == "Constant" && strings.EqualFold(description, "<typed null>")) ||
			(value.GetDisplayName() == "Parameter" && planParameterName(value) == "") {
			continue
		}
		return value
	}
	return nil
}

// sameInvariant compares parameters by name and literals by their rendered
// value. Omni also renders auto-parameterized literals as named parameters.
func sameInvariant(a, b *spannerpb.PlanNode) bool {
	if a == nil || b == nil || a.GetDisplayName() != b.GetDisplayName() {
		return false
	}
	if a.GetDisplayName() == "Parameter" {
		return planParameterName(a) == planParameterName(b)
	}
	return a.GetShortRepresentation().GetDescription() == b.GetShortRepresentation().GetDescription()
}

func planParameterName(node *spannerpb.PlanNode) string {
	name := node.GetMetadata().GetFields()["name"].GetStringValue()
	if name == "" || node.GetShortRepresentation().GetDescription() != "@"+name {
		return ""
	}
	return name
}

// The normalized equality points at the exact binary Function. Only its
// direct, scan-unbound Reference argument can carry a pass-through PK slot.
func (l *scanLineage) seekOperand(scan, predicate *spannerpb.PlanNode, column string) string {
	links := predicate.GetChildLinks()
	if len(links) != 2 {
		return ""
	}
	for i, link := range links {
		local := scalarSlotReference(l.nodes[link.GetChildIndex()])
		if local == "" {
			continue
		}
		binding, unique := outputSlot(scan, local)
		if !unique || binding == nil || binding.GetType() != "" || !strings.EqualFold(column, scalarColumn(l.nodes[binding.GetChildIndex()])) {
			continue
		}
		operand := scalarSlotReference(l.nodes[links[1-i].GetChildIndex()])
		other, unique := outputSlot(scan, operand)
		if unique && other == nil {
			return operand
		}
	}
	return ""
}

// applyInput finds the nearest eligible Apply whose Map branch contains use.
// For a batch scan, the enclosing Distributed Cross Apply owns the batch;
// the local Cross Apply inside its Map consumes the batch rows.
func (l *scanLineage) applyInput(use *spannerpb.PlanNode, distributedOnly bool) *spannerpb.PlanNode {
	seen := map[int32]bool{}
	for use != nil && !seen[use.GetIndex()] {
		seen[use.GetIndex()] = true
		parents := l.parents[use.GetIndex()]
		if len(parents) != 1 {
			break
		}
		parent := parents[0]
		switch parent.GetDisplayName() {
		case "Cross Apply", "Distributed Cross Apply":
			in, mapped := l.relationalInputs(parent)
			if in == nil || mapped == nil {
				return nil
			}
			if mapped == use && (!distributedOnly || parent.GetDisplayName() == "Distributed Cross Apply") {
				return in
			}
		default:
			if !lineagePassThrough(parent) && !mapBranchWrapper(parent) {
				return nil
			}
			in, mapped := l.relationalInputs(parent)
			if in != use || mapped != nil {
				return nil
			}
		}
		use = parent
	}
	return nil
}

// traceOutput follows one selected output through known pass-through links.
// BatchScan's scalar column is a slot name within its own Apply's Create Batch.
func (l *scanLineage) traceOutput(node *spannerpb.PlanNode, slot string) (*planReportAccessPath, string) {
	type output struct {
		index int32
		slot  string
	}
	seen := map[output]bool{}
	for node != nil && slot != "" {
		key := output{node.GetIndex(), slot}
		if seen[key] {
			break
		}
		seen[key] = true
		link, unique := outputSlot(node, slot)
		if !unique {
			break
		}
		if scan := l.scans[node.GetIndex()]; scan != nil {
			if link == nil || link.GetType() != "" {
				break
			}
			column := scalarColumn(l.nodes[link.GetChildIndex()])
			if column == "" || scan.ScanTargetKind != "batch" {
				return scan, column
			}
			batch, ok := strings.CutPrefix(scan.ScanTarget, "$")
			if !ok || batch == "" {
				break
			}
			node = l.applyInput(node, true)
			if node.GetDisplayName() != "Create Batch" {
				break
			}
			slot = batch + ".Batch." + column
			continue
		}
		input, mapped := l.relationalInputs(node)
		switch node.GetDisplayName() {
		case "Cross Apply", "Distributed Cross Apply":
			// An inner apply emits its input row extended by its Map row.
			// A slot it does not declare passes through unchanged; a Batch or
			// Map output renames one bare slot. Either way the slot is followed
			// into the one side that contains its only producer.
			if input == nil || mapped == nil {
				return nil, ""
			}
			if link != nil {
				if link.GetType() != "Batch" && link.GetType() != "Map" {
					return nil, ""
				}
				slot = scalarSlotReference(l.nodes[link.GetChildIndex()])
			}
			node = l.producerSide(slot, node, input, mapped)
			continue
		case "Create Batch", "DataBlockToRow", "DataBlockToRowAdapter":
			// Both batch conversions declare the slots they publish.
			if link == nil || link.GetType() != "" || mapped != nil {
				return nil, ""
			}
		default:
			if !lineagePassThrough(node) || mapped != nil || (link != nil && link.GetType() != "") {
				return nil, ""
			}
		}
		if link != nil {
			slot = scalarSlotReference(l.nodes[link.GetChildIndex()])
		}
		node = input
	}
	return nil, ""
}

// producerSide returns input or mapped when the only producer of slot lies
// in exactly that subtree, following unique relational parents upward. A
// branch root shared with another parent, or linked twice by the apply, would
// make the producer reachable from both sides, so it fails closed.
func (l *scanLineage) producerSide(slot string, apply, input, mapped *spannerpb.PlanNode) *spannerpb.PlanNode {
	producers := l.producers[slot]
	if len(producers) != 1 {
		return nil
	}
	seen := map[int32]bool{}
	for node := l.nodes[producers[0]]; node != nil && !seen[node.GetIndex()]; {
		seen[node.GetIndex()] = true
		parents := l.parents[node.GetIndex()]
		if len(parents) != 1 {
			return nil
		}
		if node == input || node == mapped {
			if input == mapped || parents[0] != apply {
				return nil
			}
			return node
		}
		node = parents[0]
	}
	return nil
}

// The relevant wrappers preserve their single input's row columns. Avoid
// crossing e.g. a set, aggregate or an unrecognized multi-input operator.
func lineagePassThrough(node *spannerpb.PlanNode) bool {
	switch node.GetDisplayName() {
	case "DataBlockToRow", "DataBlockToRowAdapter", "Distributed Union", "Filter", "Filter Scan",
		"KeyRangeAccumulator", "Limit", "RowToDataBlock", "Serialize Result", "Sort":
		return true
	default:
		return false
	}
}

// mapBranchWrapper accepts local row reducers that Omni places inside an
// Apply's Map branch above the lookup. applyInput only climbs through them to
// find the Apply that owns the branch; the lookup's seek still reads that
// Apply's input. traceOutput must not cross them: an aggregate drops
// undeclared slots and a sort limit renames its outputs.
func mapBranchWrapper(node *spannerpb.PlanNode) bool {
	fields := node.GetMetadata().GetFields()
	if fields["call_type"].GetStringValue() != "Local" {
		return false
	}
	switch node.GetDisplayName() {
	case "Sort Limit":
		return true
	case "Aggregate":
		switch fields["iterator_type"].GetStringValue() {
		case "Hash", "Stream":
			return true
		}
	}
	return false
}

// The observed Apply layout has one untyped Input and one Map relation.
// Other links may carry scalars, but malformed or extra relations are opaque.
func (l *scanLineage) relationalInputs(node *spannerpb.PlanNode) (input, mapped *spannerpb.PlanNode) {
	for _, link := range node.GetChildLinks() {
		child := l.nodes[link.GetChildIndex()]
		switch child.GetKind() {
		case spannerpb.PlanNode_SCALAR:
		case spannerpb.PlanNode_RELATIONAL:
			switch {
			case link.GetVariable() != "":
				return nil, nil
			case link.GetType() == "" && input == nil:
				input = child
			case link.GetType() == "Map" && mapped == nil:
				mapped = child
			default:
				return nil, nil
			}
		default:
			return nil, nil
		}
	}
	return input, mapped
}

func outputSlot(node *spannerpb.PlanNode, slot string) (*spannerpb.PlanNode_ChildLink, bool) {
	var output *spannerpb.PlanNode_ChildLink
	if slot != "" {
		for _, link := range node.GetChildLinks() {
			if link.GetVariable() != slot {
				continue
			}
			if output != nil {
				return nil, false
			}
			output = link
		}
	}
	return output, true
}

func scalarSlotReference(node *spannerpb.PlanNode) string {
	slot, ok := strings.CutPrefix(scalarColumn(node), "$")
	if !ok {
		return ""
	}
	return slot
}

func scalarColumn(node *spannerpb.PlanNode) string {
	if node.GetKind() != spannerpb.PlanNode_SCALAR || node.GetDisplayName() != "Reference" ||
		len(node.GetChildLinks()) != 0 || len(node.GetShortRepresentation().GetSubqueries()) != 0 {
		return ""
	}
	return node.GetShortRepresentation().GetDescription()
}
