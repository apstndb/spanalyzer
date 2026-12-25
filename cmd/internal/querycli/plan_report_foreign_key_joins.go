package querycli

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/catalogmodel"
	"github.com/apstndb/spanalyzer/internal/sqlinspect"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

const foreignKeyJoinRule = "foreign-key-join-not-scanned"

// foreignKeyJoinWarnings reports a join on exactly the column pairs of a
// declared foreign key when the PLAN reads the child but not the parent. It
// states those two facts and does not claim why the scan is absent.
//
// It stays silent unless every scan in the PLAN resolves to a declared table,
// because an unresolved index could belong to the parent. It also requires
// one visible reference to the parent, a direct child table in the same FROM
// clause, and as many child scans as child references, so that a pruned
// branch cannot stand in for the join. paths must already carry the counts
// from annotateScanRelationships.
func foreignKeyJoinWarnings(targetID, sql string, paths []planReportAccessPath, catalog *spanalyzer.Catalog) []planReportDiagnostic {
	scans := map[string]int{}
	for _, path := range paths {
		switch path.ScanTargetKind {
		case "batch":
			continue
		case "table", "secondary_index":
		default:
			return nil
		}
		name := strings.ToLower(path.BaseTable)
		// A lookup from an index is the second scan of one reference.
		if path.PhysicalSourceIndexScan == nil {
			scans[name]++
		}
	}
	if catalog == nil || len(scans) == 0 {
		return nil
	}
	declared := map[string]bool{}
	for _, table := range catalog.Tables {
		if name := strings.ToLower(table.Name.String()); !strings.HasPrefix(name, "information_schema.") && !strings.HasPrefix(name, "spanner_sys.") {
			declared[name] = true
		}
	}
	for name := range scans {
		// A table scan keeps an undeclared target name, such as a hidden table.
		if !declared[name] {
			return nil
		}
	}
	references, _ := scanRelationshipOccurrences(sql, declared)
	joins := foreignKeyJoinCandidates(sql)
	var out []planReportDiagnostic
	// Tables is a map, so choose an order that is the same for every run.
	for _, key := range slices.Sorted(maps.Keys(catalog.Tables)) {
		child := catalog.Tables[key]
		childName := strings.ToLower(child.Name.String())
		if references[childName] == 0 || scans[childName] < references[childName] {
			continue
		}
		// Constraints on the same column pairs describe one join. A child that
		// occurs twice can also join the parent through different pairs.
		type relation struct {
			fk          catalogmodel.ForeignKey
			constraints []string
		}
		relations := map[string]*relation{}
		var order []*relation
		for _, fk := range child.ForeignKeys {
			parentName := strings.ToLower(fk.Referenced)
			if parentName == childName || references[parentName] != 1 || scans[parentName] != 0 ||
				!slices.ContainsFunc(joins, func(j equiJoin) bool { return j.matches(childName, parentName, fk) }) {
				continue
			}
			constraint := "an unnamed foreign key"
			if fk.Name != "" {
				constraint = "foreign key " + fk.Name
			}
			if !fk.Enforced {
				constraint += " (NOT ENFORCED)"
			}
			id := fmt.Sprintf("%q%q", parentName, foreignKeyPairs(fk))
			if relations[id] == nil {
				relations[id] = &relation{fk: fk}
				order = append(order, relations[id])
			}
			relations[id].constraints = append(relations[id].constraints, constraint)
		}
		for _, r := range order {
			out = append(out, planReportDiagnostic{ID: foreignKeyJoinRule, Message: fmt.Sprintf(
				"target %s: the SQL joins %s(%s) to %s(%s) on the columns of %s, but the plan has no scan of %s. "+
					"If this query checks that the rows match, its result may depend on the constraint instead of the stored %s rows. "+
					"To audit the data, read the key columns from each table separately at one timestamp and compare the pairs in the client.",
				targetID, child.Name, strings.Join(r.fk.Columns, ", "), r.fk.Referenced, strings.Join(r.fk.ReferenceColumns, ", "),
				strings.Join(r.constraints, " and "), r.fk.Referenced, r.fk.Referenced)})
		}
	}
	return out
}

// foreignKeyPairs returns the distinct (child, parent) column pairs in a
// canonical order. It returns nil if the two lists differ in length.
func foreignKeyPairs(fk catalogmodel.ForeignKey) [][2]string {
	if len(fk.Columns) != len(fk.ReferenceColumns) {
		return nil
	}
	pairs := make([][2]string, len(fk.Columns))
	for i := range fk.Columns {
		pairs[i] = [2]string{strings.ToLower(fk.Columns[i]), strings.ToLower(fk.ReferenceColumns[i])}
	}
	return canonicalPairs(pairs)
}

func canonicalPairs(pairs [][2]string) [][2]string {
	slices.SortFunc(pairs, func(a, b [2]string) int { return slices.Compare(a[:], b[:]) })
	return slices.Compact(pairs)
}

// equiJoin is a join whose ON clause contains only equalities between one
// column of a left table and one of a right table.
type equiJoin struct {
	op          ast.JoinOp
	left, right string
	pairs       [][2]string // left column, right column
}

// matches compares sets of column pairs, so the order of the ON terms, of the
// declared foreign key columns and of any index is irrelevant.
func (j equiJoin) matches(child, parent string, fk catalogmodel.ForeignKey) bool {
	swapped := false
	switch {
	case j.left == child && j.right == parent && (j.op == ast.InnerJoin || j.op == ast.LeftOuterJoin):
	case j.left == parent && j.right == child && (j.op == ast.InnerJoin || j.op == ast.RightOuterJoin):
		swapped = true
	default:
		return false
	}
	got := slices.Clone(j.pairs)
	if swapped {
		for i, pair := range got {
			got[i] = [2]string{pair[1], pair[0]}
		}
	}
	want := foreignKeyPairs(fk)
	return len(want) > 0 && slices.Equal(canonicalPairs(got), want)
}

// foreignKeyJoinCandidates finds qualified equi-joins between tables of one
// FROM clause. The caller resolves which names are declared tables; a
// statement that reuses a CTE name for a table yields none.
func foreignKeyJoinCandidates(sql string) []equiJoin {
	statements, _, err := sqlinspect.ParseWithIntervalOperands("", sql, memefish.ParseStatements)
	if err != nil || len(statements) != 1 {
		return nil
	}
	if _, ok := statements[0].(*ast.QueryStatement); !ok {
		return nil
	}
	ctes := map[string]bool{}
	var out []equiJoin
	ast.Inspect(statements[0], func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.CTE:
			ctes[strings.ToLower(n.Name.Name)] = true
		case *ast.Join:
			on, ok := n.Cond.(*ast.On)
			if !ok {
				break
			}
			left, leftOK := joinTableNames(n.Left)
			right, rightOK := joinTableNames(n.Right)
			if !leftOK || !rightOK {
				break
			}
			if j, ok := qualifiedEquiJoin(on.Expr, left, right); ok {
				j.op = n.Op
				out = append(out, j)
			}
		}
		return true
	})
	return slices.DeleteFunc(out, func(j equiJoin) bool { return ctes[j.left] || ctes[j.right] })
}

// joinTableNames maps range variables to lowercase table names. It rejects
// repeated range variables and FROM items other than tables.
func joinTableNames(expr ast.TableExpr) (map[string]string, bool) {
	tables, ok := directFromTables(expr)
	if !ok {
		return nil, false
	}
	names := map[string]string{}
	for _, node := range tables {
		var table, variable string
		var as *ast.AsAlias
		switch t := node.(type) {
		case *ast.TableName:
			table, variable, as = t.Table.Name, t.Table.Name, t.As
		case *ast.PathTableExpr:
			table, variable, as = pathTableName(t.Path), t.Path.Idents[1].Name, t.As
		}
		if as != nil {
			variable = as.Alias.Name
		}
		variable = strings.ToLower(variable)
		if names[variable] != "" {
			return nil, false
		}
		names[variable] = strings.ToLower(table)
	}
	return names, true
}

func qualifiedEquiJoin(expr ast.Expr, left, right map[string]string) (equiJoin, bool) {
	var j equiJoin
	var leftVariable, rightVariable string
	var visit func(ast.Expr) bool
	visit = func(expr ast.Expr) bool {
		if p, ok := expr.(*ast.ParenExpr); ok {
			return visit(p.Expr)
		}
		b, ok := expr.(*ast.BinaryExpr)
		if !ok {
			return false
		}
		if b.Op == ast.OpAnd {
			return visit(b.Left) && visit(b.Right)
		}
		if b.Op != ast.OpEqual {
			return false
		}
		x, xOK := b.Left.(*ast.Path)
		y, yOK := b.Right.(*ast.Path)
		if !xOK || !yOK || len(x.Idents) != 2 || len(y.Idents) != 2 {
			return false
		}
		if left[strings.ToLower(x.Idents[0].Name)] == "" {
			x, y = y, x
		}
		l, r := strings.ToLower(x.Idents[0].Name), strings.ToLower(y.Idents[0].Name)
		if left[l] == "" || right[r] == "" || left[r] != "" || right[l] != "" ||
			leftVariable != "" && (l != leftVariable || r != rightVariable) {
			return false
		}
		leftVariable, rightVariable = l, r
		j.left, j.right = left[l], right[r]
		j.pairs = append(j.pairs, [2]string{strings.ToLower(x.Idents[1].Name), strings.ToLower(y.Idents[1].Name)})
		return true
	}
	// visit fills j, so finish it before reading j for the return values.
	ok := visit(expr)
	return j, ok
}
