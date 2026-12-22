package analyze

import (
	"fmt"
	"strings"

	"github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/catalogmodel"
	"github.com/apstndb/spanalyzer/schema"
	googlesql "github.com/goccy/go-googlesql"
)

// queryColumns returns the values needed from one table in declaration order.
// An empty slice means the query scans the table but needs no column values.
func queryColumns(s schema.Snapshot, tableName, sql string, params, positional []string) ([]string, error) {
	table, ok := s.Table(tableName)
	if !ok {
		return nil, fmt.Errorf("unknown table %q", tableName)
	}
	catalog, err := catalogmodel.ForAnalysis(s)
	if err != nil {
		return nil, err
	}
	frontend, err := spanalyzer.BuildGoogleSQLCatalogFromSpannerCatalog(catalog, spanalyzer.WithPruneUnusedColumns(true))
	if err != nil {
		return nil, err
	}
	if len(params)+len(positional) > 0 {
		analyzer, err := spanalyzer.NewAnalyzerFromGoogleSQLCatalog(frontend)
		if err != nil {
			return nil, err
		}
		if err := addQueryParameters(analyzer, params, positional); err != nil {
			return nil, err
		}
	}
	out, err := frontend.Helper().AnalyzeStatement(sql)
	if err != nil {
		return nil, err
	}
	stmt, err := out.ResolvedStatement()
	if err != nil {
		return nil, err
	}
	query, ok := stmt.(*googlesql.ResolvedQueryStmt)
	if !ok {
		return nil, fmt.Errorf("--sql requires a query")
	}
	uses := columnUses{
		table: tableName, views: catalog.Views,
		scanned: make(map[int32]string), countOnly: make(map[int32]bool),
	}
	if err := uses.visit(query, false); err != nil {
		return nil, err
	}
	if !uses.found {
		return nil, fmt.Errorf("query does not scan table %q", tableName)
	}

	// A column can be scanned under several aliases. It takes only one value
	// use to rule out the COUNT shortcut across the entire query.
	required := make(map[string]bool)
	for id, name := range uses.scanned {
		required[name] = required[name] || !uses.countOnly[id]
	}
	cols := []string{}
	for _, c := range table.Columns {
		if value, used := required[c.Name]; used && (value || !c.NotNull) {
			cols = append(cols, c.Name)
		}
	}
	return cols, nil
}

// Resolved column IDs separate aliases, same-named columns and aggregate
// outputs. Start with the pruned scan list so that SELECT * and direct
// projections are included even when they have no ResolvedColumnRef.
type columnUses struct {
	table     string
	views     map[string]*catalogmodel.View
	found     bool
	scanned   map[int32]string
	countOnly map[int32]bool
}

func (u *columnUses) visit(n googlesql.ResolvedNode, directCount bool) error {
	children, err := n.GetChildNodes()
	if err != nil {
		return err
	}
	count := false
	switch v := n.(type) {
	case *googlesql.ResolvedGraphTableScan, *googlesql.ResolvedGraphScan:
		// A property read need not appear as a column of the base table.
		return fmt.Errorf("cannot infer STORING candidates through a property graph")
	case *googlesql.ResolvedTableScan:
		if err := u.recordScan(v); err != nil {
			return err
		}
	case *googlesql.ResolvedColumnRef:
		col, err := v.Column()
		if err != nil {
			return err
		}
		id, err := col.ColumnId()
		if err != nil {
			return err
		}
		prior, seen := u.countOnly[id]
		u.countOnly[id] = directCount && (!seen || prior)
	case *googlesql.ResolvedAggregateFunctionCall:
		count, err = plainCount(v, children)
		if err != nil {
			return err
		}
	case *googlesql.ResolvedJoinScan:
		kind, err := v.JoinType()
		if err != nil {
			return err
		}
		if kind == googlesql.ResolvedJoinScanEnums_JoinTypeLeft || kind == googlesql.ResolvedJoinScanEnums_JoinTypeFull {
			if err := u.nullExtended(v.RightScan()); err != nil {
				return err
			}
		}
		if kind == googlesql.ResolvedJoinScanEnums_JoinTypeRight || kind == googlesql.ResolvedJoinScanEnums_JoinTypeFull {
			if err := u.nullExtended(v.LeftScan()); err != nil {
				return err
			}
		}
	}
	for _, child := range children {
		if err := u.visit(child, count); err != nil {
			return err
		}
	}
	return nil
}

func (u *columnUses) recordScan(scan *googlesql.ResolvedTableScan) error {
	table, err := scan.Table()
	if err != nil {
		return err
	}
	name, err := table.FullName()
	if err != nil {
		return err
	}
	// The catalog registers a view as a table of output columns. A separate
	// direct scan cannot tell us which values the view reads from its base.
	if _, ok := u.views[name]; ok {
		return fmt.Errorf("cannot infer STORING candidates through view %q", name)
	}
	if !strings.EqualFold(name, u.table) {
		return nil
	}
	u.found = true
	columns, err := scan.ColumnList()
	if err != nil {
		return err
	}
	for _, col := range columns {
		id, err := col.ColumnId()
		if err != nil {
			return err
		}
		if u.scanned[id], err = col.Name(); err != nil {
			return err
		}
	}
	return nil
}

// Only a plain aggregate COUNT(column) qualifies. HAVING MAX and similar
// modifiers add child nodes. Analytic functions have a different node kind.
func plainCount(call *googlesql.ResolvedAggregateFunctionCall, children []googlesql.ResolvedNode) (bool, error) {
	if len(children) != 1 {
		return false, nil
	}
	if _, ok := children[0].(*googlesql.ResolvedColumnRef); !ok {
		return false, nil
	}
	distinct, err := call.Distinct()
	if err != nil || distinct {
		return false, err
	}
	fn, err := call.Function()
	if err != nil {
		return false, err
	}
	return fn.IsGoogleSQLBuiltin2(googlesql.FunctionSignatureIdFnCount)
}

// A NOT NULL declaration does not cover the missing side of an outer join.
func (u *columnUses) nullExtended(side googlesql.ResolvedScanNode, err error) error {
	if err != nil {
		return err
	}
	scan, ok := side.(interface {
		ColumnList() ([]*googlesql.ResolvedColumn, error)
	})
	if !ok {
		return fmt.Errorf("cannot inspect outer join input %T", side)
	}
	cols, err := scan.ColumnList()
	if err != nil {
		return err
	}
	for _, col := range cols {
		id, err := col.ColumnId()
		if err != nil {
			return err
		}
		u.countOnly[id] = false
	}
	return nil
}
