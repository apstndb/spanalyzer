package analyze

import (
	"slices"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/schema"
	"github.com/cloudspannerecosystem/memefish/token"
	googlesql "github.com/goccy/go-googlesql"
)

// Keep column IDs and aliases local to the analyzed statement. A join or a
// nested query may have several incompatible access paths for the same table.
type designQuery struct {
	nullOnRequired                 bool
	unhandledPredicates            int
	unhandledOrder, unhandledGroup bool
	unresolvedPrimaryKey           bool
	otherFilters                   []googlesql.ResolvedExprNode
	limited, aggregated            bool
	table                          schema.Table
	columns                        map[int32]string
	computed                       map[int32]googlesql.ResolvedExprNode
	raw                            map[string]bool
	expressions                    map[string]string // synthesized expression -> source column
	equality, ranges, order, group []schema.Key
	unsupported                    bool
}

func resolveDesign(stmt *googlesql.ResolvedQueryStmt, u *columnUses) (*designQuery, error) {
	q := &designQuery{
		table: u.inspector.table, columns: u.scanned[""],
		computed: make(map[int32]googlesql.ResolvedExprNode),
		raw:      make(map[string]bool), expressions: make(map[string]string),
	}
	if err := q.visit(stmt); err != nil {
		return nil, err
	}
	// Treat conjunct order as immaterial. Declaration order is a reproducible
	// tie-breaker when there are no selectivity or workload weights.
	q.sortTerms(q.equality)
	q.sortTerms(q.ranges)
	// Only the next PK column after the fixed prefix can extend that
	// prefix. Inspect the other filters after collecting all equalities.
	for _, pk := range q.table.PrimaryKey {
		if containsTerm(q.equality, pk) {
			continue
		}
		for _, expr := range q.otherFilters {
			hit, err := q.pointFilter(expr, pk)
			if err != nil {
				return nil, err
			}
			if hit {
				q.unresolvedPrimaryKey = true
				break
			}
		}
		break
	}
	return q, nil
}

func (q *designQuery) sortTerms(keys []schema.Key) {
	position := func(k schema.Key) int {
		name := k.Name
		if name == "" {
			name = q.expressions[k.Expression]
		}
		return slices.IndexFunc(q.table.Columns, func(c schema.Column) bool { return c.Name == name })
	}
	slices.SortFunc(keys, func(a, b schema.Key) int {
		if d := position(a) - position(b); d != 0 {
			return d
		}
		return strings.Compare(a.Expression, b.Expression)
	})
}

func designColumnID(c *googlesql.ResolvedColumn, err error) (int32, error) {
	if err != nil {
		return 0, err
	}
	return c.ColumnId()
}

func (q *designQuery) readColumn(c *googlesql.ResolvedColumn, err error) error {
	id, err := designColumnID(c, err)
	if err != nil {
		return err
	}
	if name, ok := q.columns[id]; ok {
		q.raw[name] = true
	}
	return nil
}

func (q *designQuery) visit(n googlesql.ResolvedNode) error {
	switch v := n.(type) {
	case *googlesql.ResolvedQueryStmt, *googlesql.ResolvedProjectScan, *googlesql.ResolvedTableScan,
		*googlesql.ResolvedLimitOffsetScan, *googlesql.ResolvedFilterScan, *googlesql.ResolvedOrderByScan, *googlesql.ResolvedAggregateScan:
	case googlesql.ResolvedScanNode, *googlesql.ResolvedSubqueryExpr:
		q.unsupported = true
		return nil
	case *googlesql.ResolvedComputedColumn:
		id, err := designColumnID(v.Column())
		if err != nil {
			return err
		}
		if q.computed[id], err = v.Expr(); err != nil {
			return err
		}
	case *googlesql.ResolvedOutputColumn:
		// A direct projection can have an output column without a column ref.
		return q.readColumn(v.Column())
	case *googlesql.ResolvedColumnRef:
		return q.readColumn(v.Column())
	case *googlesql.ResolvedFunctionCall:
		// Do not count the argument as a second, raw read. The expression
		// can supply this use only if it is actually in the proposed key.
		k, err := q.expression(v)
		if err != nil || k.Expression != "" {
			return err
		}
	}
	children, err := n.GetChildNodes()
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := q.visit(child); err != nil {
			return err
		}
		if q.unsupported {
			return nil
		}
	}
	// A derived table's LIMIT is a barrier. A filter or ordering above
	// that barrier cannot be applied directly to its base table.
	if q.limited {
		switch n.(type) {
		case *googlesql.ResolvedFilterScan, *googlesql.ResolvedAggregateScan, *googlesql.ResolvedLimitOffsetScan, *googlesql.ResolvedOrderByScan:
			q.unsupported = true
			return nil
		}
	}
	// Resolve ORDER BY only after we have seen its input's computed columns.
	switch v := n.(type) {
	case *googlesql.ResolvedLimitOffsetScan:
		q.limited = true
	case *googlesql.ResolvedFilterScan:
		expr, err := v.FilterExpr()
		if err != nil {
			return err
		}
		if q.aggregated {
			// HAVING and predicates above a derived aggregate are not
			// base-row filters. A rollup in particular can introduce NULLs.
			q.unhandledPredicates++
			return nil
		}
		return q.filter(expr)
	case *googlesql.ResolvedOrderByScan:
		// The outermost ordering replaces any order of its input, even
		// when one of its terms falls outside the supported subset.
		q.order = nil
		q.unhandledOrder = false
		// The frontend clears is_ordered on a derived table's unused
		// ordering, but keeps it when an inner LIMIT consumes the sort.
		ordered, err := v.IsOrdered()
		if err != nil || !ordered {
			return err
		}
		q.unhandledOrder = true
		items, err := v.OrderByItemList()
		if err != nil {
			return err
		}
		var order []schema.Key
		for _, item := range items {
			ref, err := item.ColumnRef()
			if err != nil {
				return err
			}
			key, err := q.key(ref)
			if err != nil || key == (schema.Key{}) {
				return err
			}
			nulls, err := item.NullOrder()
			if err != nil || nulls != googlesql.ResolvedOrderByItemEnums_NullOrderModeOrderUnspecified {
				return err
			}
			collation, err := item.CollationName()
			if err != nil || collation != nil {
				return err
			}
			if key.Desc, err = item.IsDescending(); err != nil {
				return err
			}
			order = append(order, key)
		}
		q.order = order
		q.unhandledOrder = false
	case *googlesql.ResolvedAggregateScan:
		sets, err := v.GroupingSetListSize()
		if err != nil {
			return err
		}
		if q.aggregated || sets > 0 {
			q.unsupported = true
			return nil
		}
		q.aggregated = true
		q.order = nil
		q.unhandledOrder = false
		q.unhandledGroup = true
		items, err := v.GroupByList()
		if err != nil {
			return err
		}
		var group []schema.Key
		for _, item := range items {
			expr, err := item.Expr()
			if err != nil {
				return err
			}
			key, err := q.key(expr)
			if err != nil || key == (schema.Key{}) {
				return err
			}
			group = append(group, key)
		}
		q.group = group
		q.unhandledGroup = false
	}
	return nil
}

func builtinName(call *googlesql.ResolvedFunctionCall) (string, error) {
	f, err := call.Function()
	if err != nil {
		return "", err
	}
	ok, err := f.IsGoogleSQLBuiltin()
	if err != nil || !ok {
		return "", err
	}
	return f.Name()
}

// Only synthesize keys for a small allowlist of built-ins with a direct
// STRING argument. Never reproduce arbitrary SQL, function names or literals.
func (q *designQuery) expression(call *googlesql.ResolvedFunctionCall) (schema.Key, error) {
	name, err := builtinName(call)
	if err != nil || (name != "lower" && name != "upper") {
		return schema.Key{}, err
	}
	args, err := call.ArgumentList()
	if err != nil || len(args) != 1 {
		return schema.Key{}, err
	}
	ref, ok := args[0].(*googlesql.ResolvedColumnRef)
	if !ok {
		return schema.Key{}, nil
	}
	id, err := designColumnID(ref.Column())
	if err != nil {
		return schema.Key{}, err
	}
	for _, c := range q.table.Columns {
		if c.Name == q.columns[id] && c.Type.GetCode() == spannerpb.TypeCode_STRING && !c.Tokenlist {
			expr := strings.ToUpper(name) + "(" + token.QuoteSQLIdent(c.Name) + ")"
			q.expressions[expr] = c.Name
			return schema.Key{Expression: expr}, nil
		}
	}
	return schema.Key{}, nil
}

func (q *designQuery) key(expr googlesql.ResolvedExprNode) (schema.Key, error) {
	switch v := expr.(type) {
	case *googlesql.ResolvedFunctionCall:
		return q.expression(v)
	case *googlesql.ResolvedColumnRef:
		id, err := designColumnID(v.Column())
		if err != nil {
			return schema.Key{}, err
		}
		if def := q.computed[id]; def != nil {
			return q.key(def)
		}
		for _, c := range q.table.Columns {
			if c.Name != q.columns[id] || c.Tokenlist {
				continue
			}
			// FLOAT32, unlike FLOAT64, is not a valid index key.
			// https://docs.cloud.google.com/spanner/docs/reference/standard-sql/data-types#valid_key_column_types
			switch c.Type.GetCode() {
			case spannerpb.TypeCode_BOOL, spannerpb.TypeCode_INT64, spannerpb.TypeCode_STRING,
				spannerpb.TypeCode_BYTES, spannerpb.TypeCode_DATE, spannerpb.TypeCode_TIMESTAMP,
				spannerpb.TypeCode_FLOAT64, spannerpb.TypeCode_NUMERIC,
				spannerpb.TypeCode_UUID, spannerpb.TypeCode_ENUM:
				return schema.Key{Name: c.Name}, nil
			}
		}
	}
	return schema.Key{}, nil
}

func (q *designQuery) notNull(name string) bool {
	return slices.ContainsFunc(q.table.Columns, func(c schema.Column) bool { return c.Name == name && c.NotNull })
}

func designBound(e googlesql.ResolvedExprNode) bool {
	switch e.(type) {
	case *googlesql.ResolvedLiteral, *googlesql.ResolvedParameter:
		return true
	}
	return false
}

// A cast or arithmetic term can fix a primary key without being a key
// expression we propose. Inspect every operand, including CAST format and
// time zone. A column reference or a volatile function may vary by row.
func fixedPointBound(n googlesql.ResolvedNode) (bool, error) {
	switch v := n.(type) {
	case *googlesql.ResolvedLiteral, *googlesql.ResolvedParameter:
		return true, nil
	case *googlesql.ResolvedCast:
	case *googlesql.ResolvedFunctionCall:
		name, err := builtinName(v)
		if err != nil {
			return false, err
		}
		switch name {
		case "$add", "$subtract", "$multiply", "$divide", "$unary_minus", "$make_array", "from_hex":
		default:
			return false, nil
		}
	default:
		return false, nil
	}
	children, err := n.GetChildNodes()
	if err != nil {
		return false, err
	}
	for _, child := range children {
		ok, err := fixedPointBound(child)
		if err != nil || !ok {
			return false, err
		}
	}
	return len(children) > 0, nil
}

// A predicate mentioning the primary key need not constrain it to a
// set of points. In particular, preserve secondary key suggestions for
// pagination across a sort tuple and for "Id != @self" exclusions.
func (q *designQuery) pointFilter(expr googlesql.ResolvedExprNode, pk schema.Key) (bool, error) {
	call, ok := expr.(*googlesql.ResolvedFunctionCall)
	if !ok {
		return false, nil
	}
	name, err := builtinName(call)
	if err != nil {
		return false, err
	}
	args, err := call.ArgumentList()
	if err != nil {
		return false, err
	}
	var subject googlesql.ResolvedExprNode
	switch name {
	case "$and", "$or":
		// One conjunct suffices. Every disjunct must restrict this key.
		all := name == "$or"
		for _, part := range args {
			hit, err := q.pointFilter(part, pk)
			if err != nil || hit != all {
				return hit, err
			}
		}
		return all && len(args) > 0, nil
	case "$in", "$in_array":
		if len(args) > 1 {
			for _, arg := range args[1:] {
				fixed, err := fixedPointBound(arg)
				if err != nil || !fixed {
					return false, err
				}
			}
			subject = args[0]
		}
	case "$equal", "$is_not_distinct_from":
		if len(args) == 2 {
			for i, arg := range args {
				key, err := q.key(arg)
				if err != nil {
					return false, err
				}
				if sameTerm(key, pk) {
					return fixedPointBound(args[1-i])
				}
			}
		}
	case "$is_null":
		if len(args) == 1 {
			subject = args[0]
		}
	}
	k, err := q.key(subject)
	return sameTerm(k, pk), err
}

func comparisonSubject(args []googlesql.ResolvedExprNode) googlesql.ResolvedExprNode {
	if len(args) == 2 {
		if designBound(args[1]) {
			return args[0]
		}
		if designBound(args[0]) {
			return args[1]
		}
	}
	return nil
}

func (q *designQuery) filter(expr googlesql.ResolvedExprNode) error {
	call, ok := expr.(*googlesql.ResolvedFunctionCall)
	if !ok {
		q.unhandledPredicates++
		return nil
	}
	name, err := builtinName(call)
	if err != nil {
		return err
	}
	args, err := call.ArgumentList()
	if err != nil {
		return err
	}
	var subject googlesql.ResolvedExprNode
	switch name {
	case "$and":
		for _, part := range args {
			if err := q.filter(part); err != nil {
				return err
			}
		}
		return nil
	case "$is_null":
		if len(args) == 1 {
			subject = args[0]
		}
	case "$between":
		if len(args) == 3 && designBound(args[1]) && designBound(args[2]) {
			subject = args[0]
		}
	case "$equal", "$less", "$less_or_equal", "$greater", "$greater_or_equal":
		subject = comparisonSubject(args)
	}
	// OR, column-to-column comparisons and unknown functions remain
	// ordinary coverage requirements, never equality prefixes.
	key, err := q.key(subject)
	if err != nil {
		return err
	}
	if key == (schema.Key{}) {
		q.unhandledPredicates++
		switch name {
		case "$in", "$in_array", "$or", "$equal", "$is_not_distinct_from":
			q.otherFilters = append(q.otherFilters, expr)
		}
		return nil
	}
	if name == "$is_null" {
		column := key.Name
		if key.Expression != "" {
			// The only synthesized expressions are LOWER and UPPER of
			// a STRING column. Both preserve the column's nullability.
			column = q.expressions[key.Expression]
		}
		if q.notNull(column) {
			q.nullOnRequired = true
			return nil
		}
	}
	terms := &q.ranges
	if name == "$equal" || name == "$is_null" {
		terms = &q.equality
	}
	if !slices.Contains(*terms, key) {
		*terms = append(*terms, key)
	}
	return nil
}
