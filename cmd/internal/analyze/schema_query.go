package analyze

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/catalogmodel"
	"github.com/apstndb/spanalyzer/schema"
	googlesql "github.com/goccy/go-googlesql"
)

// One frontend per workload. Named bindings in a config are reset before
// each target. The CLI uses this object sequentially.
type workloadInspector struct {
	frontend               *spanalyzer.GoogleSQLCatalog
	tables                 map[string]*queryInspector
	only                   string
	respect, skipUnrelated bool
}

type queryInspector struct {
	design  *indexDesignReport
	table   schema.Table
	indexes []schema.Index
}

func newWorkloadInspector(s schema.Snapshot, only string, indexes map[string][]schema.Index, q inspectionQueries) (*workloadInspector, error) {
	catalog, err := catalogmodel.ForAnalysis(s)
	if err != nil {
		return nil, err
	}
	frontend, err := spanalyzer.BuildGoogleSQLCatalogFromSpannerCatalog(catalog, spanalyzer.WithPruneUnusedColumns(true))
	if err != nil {
		return nil, err
	}
	if len(q.params)+len(q.positional) > 0 {
		analyzer, err := spanalyzer.NewAnalyzerFromGoogleSQLCatalog(frontend)
		if err != nil {
			return nil, err
		}
		if err := addQueryParameters(analyzer, q.params, q.positional); err != nil {
			return nil, err
		}
	}
	a := &workloadInspector{frontend: frontend, tables: make(map[string]*queryInspector), only: only, respect: q.mode == "respect", skipUnrelated: q.skip}
	for _, name := range s.TableNames() {
		if only != "" && name != only && !q.skip {
			continue
		}
		t, ok := s.Table(name)
		if !ok {
			return nil, fmt.Errorf("unknown table %q", name)
		}
		info := &queryInspector{table: t, indexes: indexes[name]}
		if q.suggest && (only == "" || name == only) {
			info.design = &indexDesignReport{Queries: []queryDesign{}, Candidates: []indexCandidate{}}
		}
		a.tables[name] = info
	}
	return a, nil
}

// Resolve each statement once, including joins. Keep scan-specific hints and
// required columns on their own table. The effective index names of a given
// catalog are unique, so the flat indexes map retains its original meaning.
func (a *workloadInspector) analyze(sql string, ordinal int) (map[string][]string, []string, error) {
	out, err := a.frontend.Helper().AnalyzeStatement(sql)
	if err != nil {
		return nil, nil, err
	}
	stmt, err := out.ResolvedStatement()
	if err != nil {
		return nil, nil, err
	}
	query, ok := stmt.(*googlesql.ResolvedQueryStmt)
	if !ok {
		return nil, nil, fmt.Errorf("schema inspect requires a query")
	}
	uses := statementUses{inspector: a, tables: make(map[string]*columnUses), countOnly: make(map[int32]bool)}
	if a.respect {
		uses.statementIndex, err = forceIndex(query.HintList())
		if err != nil {
			return nil, nil, err
		}
		if uses.statementIndex != "" && !strings.EqualFold(uses.statementIndex, baseTableIndex) {
			return nil, nil, fmt.Errorf("statement FORCE_INDEX must be %s", baseTableIndex)
		}
	}
	if err := uses.visit(query, false); err != nil {
		return nil, nil, err
	}
	names := slices.Sorted(maps.Keys(uses.tables))
	if len(names) == 0 && a.only != "" && !a.skipUnrelated {
		return nil, nil, fmt.Errorf("query does not scan table %q", a.only)
	}
	// Resolve all designs first so an error on a later table cannot leave a
	// partial recommendation from a failed statement in the workload.
	designs := make(map[string]*designQuery)
	for _, name := range names {
		u := uses.tables[name]
		if u.inspector.design != nil {
			d, err := resolveDesign(query, u)
			if err != nil {
				return nil, nil, err
			}
			designs[name] = d
		}
	}
	candidates := make(map[string][]string)
	for _, name := range names {
		u := uses.tables[name]
		maps.Copy(candidates, u.candidates())
		if d := designs[name]; d != nil {
			u.inspector.design.add(ordinal, d, u)
		}
	}
	return candidates, names, nil
}

// Group by the index of each scan, so a forced self-join cannot attribute
// the other alias's column reads to this index. Unforced scans apply to all.
func (u *columnUses) candidates() map[string][]string {
	// A present false value means that every reference is a plain COUNT.
	required := make(map[string]map[string]bool)
	for target, columns := range u.scanned {
		values := make(map[string]bool)
		for id, name := range columns {
			values[name] = values[name] || !u.countOnly[id]
		}
		required[target] = values
	}
	candidates := make(map[string][]string)
	for _, idx := range u.inspector.indexes {
		all, forced := required[""], required[idx.Name]
		if all == nil && forced == nil {
			continue
		}
		cols := []string{}
		for _, c := range u.inspector.table.Columns {
			value, used := all[c.Name]
			forcedValue, forcedUse := forced[c.Name]
			if (used || forcedUse) && (value || forcedValue || !c.NotNull) {
				cols = append(cols, c.Name)
			}
		}
		candidates[idx.Name] = missingColumns(idx, cols)
	}
	return candidates
}

// Resolved column IDs separate aliases, same-named columns and aggregate
// outputs. Start with the pruned scan list so that SELECT * and direct
// projections are included even when they have no ResolvedColumnRef.
type columnUses struct {
	inspector *queryInspector
	scanned   map[string]map[int32]string
	countOnly map[int32]bool
}

type statementUses struct {
	inspector      *workloadInspector
	statementIndex string
	tables         map[string]*columnUses
	countOnly      map[int32]bool
}

func (u *statementUses) visit(n googlesql.ResolvedNode, directCount bool) error {
	if u.inspector.respect {
		if err := checkForceIndexScope(n); err != nil {
			return err
		}
	}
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

func (u *statementUses) recordScan(scan *googlesql.ResolvedTableScan) error {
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
	if _, ok := u.inspector.frontend.SpannerCatalog.Views[name]; ok {
		return fmt.Errorf("cannot infer STORING candidates through view %q", name)
	}
	owner := u.inspector.tables[name]
	if owner == nil {
		if u.inspector.only != "" && !u.inspector.skipUnrelated {
			return nil
		}
		return fmt.Errorf("cannot inspect scan outside the declared tables: %q", name)
	}
	target := ""
	if u.inspector.respect {
		hint, err := forceIndex(scan.HintList())
		if err != nil {
			return err
		}
		if hint == "" {
			hint = u.statementIndex
		}
		target, err = owner.indexName(hint)
		if err != nil {
			return err
		}
	}
	// A skipped statement must still be a valid read, including hints.
	if u.inspector.only != "" && u.inspector.only != name {
		return nil
	}
	cols := u.tables[name]
	if cols == nil {
		cols = &columnUses{inspector: owner, scanned: make(map[string]map[int32]string), countOnly: u.countOnly}
		u.tables[name] = cols
	}
	// Register even a column-free scan, for example COUNT(*).
	if cols.scanned[target] == nil {
		cols.scanned[target] = make(map[int32]string)
	}
	columns, err := scan.ColumnList()
	if err != nil {
		return err
	}
	for _, col := range columns {
		id, err := col.ColumnId()
		if err != nil {
			return err
		}
		if cols.scanned[target][id], err = col.Name(); err != nil {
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
func (u *statementUses) nullExtended(side googlesql.ResolvedScanNode, err error) error {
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
