package querycli

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/cloudspannerecosystem/memefish/token"
)

// comparisonOccurrences keeps a pointer to the hint on each physical table
// occurrence. CTE references and correlated array paths have no physical hint
// to rewrite. An ordinal always follows the position in the original SQL.
func comparisonOccurrences(statement ast.Statement) ([]comparisonTable, error) {
	type located struct {
		table comparisonTable
		pos   token.Pos
	}
	var found []located
	add := func(pos, nameEnd token.Pos, name, implicit string, alias *ast.AsAlias, hint **ast.Hint) {
		if alias != nil {
			implicit = alias.Alias.Name
		}
		found = append(found, located{comparisonTable{name, implicit, hint, nameEnd}, pos})
	}

	ctes := map[string]bool{}
	ranges := map[string]bool{}
	switch s := statement.(type) {
	case *ast.QueryStatement:
	case *ast.Update:
		n := s.TableName.Idents
		add(s.TableName.Pos(), s.TableName.End(), pathTableName(s.TableName), n[len(n)-1].Name, s.As, &s.TableHint)
	case *ast.Delete:
		n := s.TableName.Idents
		add(s.TableName.Pos(), s.TableName.End(), pathTableName(s.TableName), n[len(n)-1].Name, s.As, &s.TableHint)
	default:
		return nil, fmt.Errorf("index comparison supports SELECT, UPDATE and DELETE")
	}
	if len(found) != 0 {
		ranges[strings.ToLower(found[0].table.alias)] = true
	}
	var scopeErr error
	var walk func(ast.Node, map[string]bool, map[string]bool)
	// FROM subqueries can reference enclosing query blocks, but only array
	// paths and expressions can also reference earlier inputs of this JOIN.
	var walkFrom func(ast.TableExpr, map[string]bool, map[string]bool, map[string]bool)
	walkFrom = func(expr ast.TableExpr, ctes, outer, preceding map[string]bool) {
		switch n := expr.(type) {
		case *ast.Join:
			walkFrom(n.Left, ctes, outer, preceding)
			local := maps.Clone(preceding)
			collectRangeNames(n.Left, local)
			walkFrom(n.Right, ctes, outer, local)
			if n.Cond != nil {
				collectRangeNames(n.Right, local)
				walk(n.Cond, ctes, local)
			}
		case *ast.ParenTableExpr:
			walkFrom(n.Source, ctes, outer, preceding)
		case *ast.SubQueryTableExpr:
			walk(n.Query, ctes, outer)
		default:
			walk(expr, ctes, preceding)
		}
	}
	walk = func(root ast.Node, ctes, ranges map[string]bool) {
		ast.Inspect(root, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.Query:
				if len(n.PipeOperators) > 0 || n.ForUpdate != nil {
					scopeErr = fmt.Errorf("index comparison does not support pipe operators or FOR UPDATE")
					return false
				}
				visible := ctes
				if n.With != nil {
					visible = maps.Clone(ctes)
					for _, cte := range n.With.CTEs {
						walk(cte.QueryExpr, visible, ranges)
						visible[strings.ToLower(cte.Name.Name)] = true
					}
				}
				walk(n.Query, visible, ranges)
				if n.OrderBy != nil || n.Limit != nil {
					local := maps.Clone(ranges)
					if sel, ok := n.Query.(*ast.Select); ok && sel.From != nil {
						collectRangeNames(sel.From.Source, local)
					}
					if n.OrderBy != nil {
						walk(n.OrderBy, visible, local)
					}
					if n.Limit != nil {
						walk(n.Limit, visible, local)
					}
				}
				return false
			case *ast.Select:
				if n.From != nil {
					walkFrom(n.From.Source, ctes, ranges, ranges)
					local := maps.Clone(ranges)
					collectRangeNames(n.From.Source, local)
					body := *n
					body.From = nil
					walk(&body, ctes, local)
					return false
				}
			case *ast.TableName:
				if !ctes[strings.ToLower(n.Table.Name)] {
					add(n.Pos(), n.Table.End(), n.Table.Name, n.Table.Name, n.As, &n.Hint)
				}
			case *ast.PathTableExpr:
				ids := n.Path.Idents
				if len(ids) == 2 && n.WithOffset == nil && !ranges[strings.ToLower(ids[0].Name)] {
					add(n.Pos(), n.Path.End(), pathTableName(n.Path), ids[1].Name, n.As, &n.Hint)
				}
			case *ast.UpdateItemDML:
				scopeErr = fmt.Errorf("index comparison does not support nested DML")
				return false
			}
			return true
		})
	}
	walk(statement, ctes, ranges)
	if scopeErr != nil {
		return nil, scopeErr
	}
	slices.SortFunc(found, func(a, b located) int { return int(a.pos - b.pos) })
	out := make([]comparisonTable, 0, len(found))
	for _, f := range found {
		out = append(out, f.table)
	}
	return out, nil
}

func pathTableName(p *ast.Path) string {
	parts := make([]string, len(p.Idents))
	for i, id := range p.Idents {
		parts[i] = id.Name
	}
	return strings.Join(parts, ".")
}

func collectRangeNames(expr ast.TableExpr, names map[string]bool) {
	var implicit string
	var alias *ast.AsAlias
	switch t := expr.(type) {
	case *ast.Join:
		collectRangeNames(t.Left, names)
		collectRangeNames(t.Right, names)
	case *ast.ParenTableExpr:
		collectRangeNames(t.Source, names)
	case *ast.TableName:
		implicit, alias = t.Table.Name, t.As
	case *ast.PathTableExpr:
		implicit, alias = t.Path.Idents[len(t.Path.Idents)-1].Name, t.As
	case *ast.SubQueryTableExpr:
		alias = t.As
	case *ast.Unnest:
		alias = t.As
	}
	if alias != nil {
		implicit = alias.Alias.Name
	}
	if implicit != "" {
		names[strings.ToLower(implicit)] = true
	}
}
