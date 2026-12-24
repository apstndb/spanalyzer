package querycli

import (
	"slices"

	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

const orderByOrdinalRule = "order-by-ordinal"

// Inspect the concrete variants once per source query. The canonical SQL can
// use a named column even when another choice sorts by a position.
func ordinalDiagnostics(config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan) []vetDiagnostic {
	if plan == nil {
		return nil
	}
	schemas := queryCodegenSchemasByName(config.Schemas)
	var out []vetDiagnostic
	emitted := make(map[string]bool)
	for _, q := range plan.Queries {
		// Comparison modes split one query into several targets. Mark a
		// source only after its first positional sort, not on first sight.
		if emitted[q.Name] || q.Kind != "sql" || q.PlanningError != "" || q.ReportSkipReason != "" || q.ReportScope == "write" || schemas[q.Catalog].Dialect != "spanner" {
			continue
		}
		if len(q.Variants) == 0 {
			if !hasOrderByOrdinal(q.SQL) {
				continue
			}
		} else if !slices.ContainsFunc(q.Variants, func(v querygen.QueryCodegenPlanQueryVariant) bool { return hasOrderByOrdinal(v.SQL) }) {
			continue
		}
		emitted[q.Name] = true
		w := querygen.QueryCodegenPlanWarning{
			Rule: orderByOrdinalRule, Severity: "warning",
			Message:     "ORDER BY uses a column position. Reordering the SELECT list can change the sort key.",
			Remediation: "Name the sort key explicitly or use orderby_choice for a finite set of sort orders.",
		}
		suppression, suppressed := warningSuppression(w.Rule, q.VetSuppressions)
		d := vetDiagnosticFromWarning("query", q.Name, w, suppressed)
		d.Suppression = vetSuppressionPtr("query", q.Name, suppression, suppressed)
		out = append(out, d)
	}
	return out
}

func hasOrderByOrdinal(sql string) bool {
	stmt, err := memefish.ParseQuery("", sql)
	if err != nil {
		return false
	}
	found := false
	ast.Inspect(stmt, func(n ast.Node) bool {
		// Only query-level ORDER BY uses SELECT-list positions. An aggregate
		// argument or window can contain an identically spelled ORDER BY.
		q, ok := n.(*ast.Query)
		if ok && q.OrderBy != nil {
			for _, item := range q.OrderBy.Items {
				if x, ok := item.Expr.(*ast.IntLiteral); ok && len(x.Value) > 0 && x.Value[0] >= '0' && x.Value[0] <= '9' {
					found = true
					return false
				}
			}
		}
		return !found
	})
	return found
}
