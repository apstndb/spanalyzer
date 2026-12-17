package querycli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanalyzer/internal/sqlinspect"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/cloudspannerecosystem/memefish/token"
)

type comparisonTable struct {
	name, alias string
	hint        **ast.Hint
	// nameEnd is where a table hint starts when the table has none.
	nameEnd token.Pos
}

type indexPlanVariant struct{ label, sql string }

func indexPlanVariants(input, table string, occurrence int, targets []plancontract.ScanTarget) ([]indexPlanVariant, error) {
	stmts, rewritten, err := sqlinspect.ParseWithIntervalOperands("", input, memefish.ParseStatements)
	if err != nil {
		return nil, err
	}
	if len(stmts) != 1 {
		return nil, fmt.Errorf("index comparison requires one statement")
	}
	stmt := stmts[0]
	tables, err := comparisonOccurrences(stmt)
	if err != nil {
		return nil, err
	}
	var matches []comparisonTable
	for _, t := range tables {
		if table == "" || strings.EqualFold(table, t.alias) || strings.EqualFold(table, t.name) {
			matches = append(matches, t)
		}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no matching physical table for index comparison %q", table)
	}
	if occurrence < 0 || occurrence > len(matches) {
		return nil, fmt.Errorf("index occurrence %d is outside 1..%d", occurrence, len(matches))
	}
	if occurrence == 0 {
		if len(matches) != 1 {
			return nil, fmt.Errorf("ambiguous index comparison (%d matches): select a table with --index-table or a position with --index-occurrence", len(matches))
		}
		occurrence = 1
	}
	selected := matches[occurrence-1]
	known := false
	var names []string
	for _, target := range targets {
		if !strings.EqualFold(target.BaseTable, selected.name) {
			continue
		}
		if target.Kind == "table" {
			known = true
		}
		if target.Kind == "secondary_index" {
			names = append(names, target.Name)
		}
	}
	if !known {
		return nil, fmt.Errorf("missing schema for table %q", selected.name)
	}
	slices.Sort(names)
	var records []*ast.HintRecord
	if h := *selected.hint; h != nil {
		for _, record := range h.Records {
			if len(record.Key.Idents) == 1 && strings.EqualFold(record.Key.Idents[0].Name, "FORCE_INDEX") {
				continue
			}
			records = append(records, record)
		}
	}
	if rewritten {
		return splicedIndexPlanVariants(input, selected, records, names), nil
	}
	*selected.hint = nil
	if len(records) > 0 {
		*selected.hint = &ast.Hint{Records: records}
	}
	out := []indexPlanVariant{{"optimizer", stmt.SQL()}}
	for _, name := range append([]string{"_BASE_TABLE"}, names...) {
		force := &ast.HintRecord{Key: &ast.Path{Idents: []*ast.Ident{{Name: "FORCE_INDEX"}}}, Value: forceIndexPath(name)}
		*selected.hint = &ast.Hint{Records: append(slices.Clone(records), force)}
		out = append(out, indexPlanVariant{"force:" + name, stmt.SQL()})
	}
	return out, nil
}

// forceIndexPath is the FORCE_INDEX value naming an index, possibly
// schema-qualified. Its SQL() quotes reserved and irregular names.
func forceIndexPath(name string) *ast.Path {
	path := &ast.Path{}
	for _, part := range strings.Split(name, ".") {
		path.Idents = append(path.Idents, &ast.Ident{Name: part})
	}
	return path
}

// splicedIndexPlanVariants builds the variants for a statement whose AST
// came from rewritten INTERVAL operands. That AST must not be printed, so
// each variant replaces only the selected table hint in the original SQL and
// copies the kept hint records from their original text.
func splicedIndexPlanVariants(sql string, selected comparisonTable, records []*ast.HintRecord, names []string) []indexPlanVariant {
	start, end := int(selected.nameEnd), int(selected.nameEnd)
	if h := *selected.hint; h != nil {
		start, end = int(h.Pos()), int(h.End())
	}
	kept := make([]string, 0, len(records)+1)
	for _, record := range records {
		kept = append(kept, sql[record.Pos():record.End()])
	}
	splice := func(force *ast.Path) string {
		hint := kept
		if force != nil {
			hint = append(slices.Clone(kept), "FORCE_INDEX="+force.SQL())
		}
		text := ""
		if len(hint) > 0 {
			text = "@{" + strings.Join(hint, ", ") + "}"
		} else if start > 0 && end < len(sql) && sqlWordByte(sql[start-1]) && sqlWordByte(sql[end]) {
			// Removing T@{...}AS t must not join T and AS.
			text = " "
		}
		return sql[:start] + text + sql[end:]
	}
	out := []indexPlanVariant{{"optimizer", splice(nil)}}
	for _, name := range append([]string{"_BASE_TABLE"}, names...) {
		out = append(out, indexPlanVariant{"force:" + name, splice(forceIndexPath(name))})
	}
	return out
}

// sqlWordByte reports whether b can continue an identifier, keyword, number
// or quoted name, so that two such bytes must stay separated.
func sqlWordByte(b byte) bool {
	return b == '_' || b == '`' || b == '\'' || b == '"' || b >= 0x80 ||
		('0' <= b && b <= '9') || ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z')
}

func prepareIndexComparison(config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan, baseDir, target, table string, occurrence int) error {
	comparison, err := indexComparisonVariants(config, plan, baseDir, target, table, occurrence)
	if err != nil {
		return err
	}
	plan.Queries, plan.Writes = comparison.queries, comparison.writes
	return nil
}

// indexComparison holds the PLAN targets for one selected query or write.
type indexComparison struct {
	sourceTargetID string
	queries        []querygen.QueryCodegenPlanQuery
	writes         []querygen.QueryCodegenPlanWrite
	variantIDs     []string
}

// indexComparisonVariants builds one target's index variants from plan
// without changing it, so several targets can be resolved against the same
// registered plan.
func indexComparisonVariants(config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan, baseDir, target, table string, occurrence int) (indexComparison, error) {
	var out indexComparison
	selected, sourceTargetID, err := selectComparisonQuery(config, plan, target, true)
	if err != nil {
		return out, err
	}
	out.sourceTargetID = sourceTargetID
	schema := queryCodegenSchemasByName(config.Schemas)[selected.Catalog]
	targets, err := planReportSchemaScanTargets(schema, baseDir)
	if err != nil {
		return out, err
	}
	variants, err := indexPlanVariants(selected.SQL, table, occurrence, targets)
	if err != nil {
		return out, err
	}
	configQueries := queryCodegenQueriesByName(config.Queries)
	for _, v := range variants {
		q := *selected
		variant := querygen.QueryCodegenPlanQueryVariant{}
		if q.ReportVariant != nil {
			variant = *q.ReportVariant
		}
		variant.Label += " / index=" + v.label
		variant.Label = strings.TrimPrefix(variant.Label, " / ")
		variant.SQL, variant.SQLSHA256 = v.sql, planReportDigest(v.sql)
		q.ReportVariant, q.ReportVariantCanonical = &variant, false
		q.SQL, q.SQLSHA256 = variant.SQL, variant.SQLSHA256
		out.queries = append(out.queries, q)
		reportQuery, _ := initialReportQuery(q, planReportConfigQuery(configQueries, q))
		out.variantIDs = append(out.variantIDs, reportQuery.TargetID)
	}
	// FORCE_INDEX does not change a write's mutations. Keep the selected
	// write's static mutation information for its variants; nothing here
	// executes DML or measures commits.
	if selected.ReportScope == "write" {
		for _, write := range plan.Writes {
			if write.Name == selected.Name {
				out.writes = append(out.writes, write)
			}
		}
	}
	return out, nil
}

func writeIndexComparisonMarkdown(b *strings.Builder, queries []planReportQuery) {
	writeIndexComparisonTable(b, "## Index comparison", queries)
}

// writeIndexComparisonTable writes one target's variant tables under heading.
func writeIndexComparisonTable(b *strings.Builder, heading string, queries []planReportQuery) {
	fmt.Fprintln(b, heading+"\n\n| Variant | PLAN status | Scans |\n| --- | --- | --- |")
	for _, q := range queries {
		if q.Variant == nil {
			continue
		}
		var scans []string
		for _, p := range q.AccessPaths {
			scans = append(scans, p.ScanTarget)
		}
		fmt.Fprintf(b, "| %s | %s | %s |\n", seekComparisonCell([]string{q.Variant.Label}), q.Status, seekComparisonCell(scans))
	}
	fmt.Fprintln(b, "\n| Variant | Scan node | Scan | Equality prefix | Declared key (0-based) | Seek | Residual |\n| --- | --- | --- | --- | --- | --- | --- |")
	for _, q := range queries {
		if q.Variant != nil {
			for _, path := range q.AccessPaths {
				writeIndexKeyRows(b, q.Variant.Label, path)
			}
		}
	}
	fmt.Fprintln(b)
}

func writeIndexKeyRows(b *strings.Builder, variant string, p planReportAccessPath) {
	prefix := "unknown"
	if p.LeadingEqualityPrefix != nil {
		prefix = fmt.Sprint(*p.LeadingEqualityPrefix)
	}
	row := func(key string, seek, residual []string) {
		fmt.Fprintf(b, "| %s | %d | %s | %s | %s | %s | %s |\n", seekComparisonCell([]string{variant}), p.ScanIndex, seekComparisonCell([]string{p.ScanTarget}), prefix, seekComparisonCell([]string{key}), seekComparisonCell(seek), seekComparisonCell(residual))
	}
	for position, key := range p.KeyColumns {
		var seek, residual []string
		for _, pred := range p.SeekKeyPredicates {
			if pred.KeyPosition != nil && *pred.KeyPosition == int64(position) {
				seek = append(seek, pred.Kind+" "+pred.Expression)
			}
		}
		for _, cond := range p.ResidualConditions {
			if slices.ContainsFunc(cond.Columns, func(col string) bool { return strings.EqualFold(key, col) }) {
				residual = append(residual, cond.Expression)
			}
		}
		row(fmt.Sprintf("%d %s", position, key), seek, residual)
	}
	var unassignedSeek, unassignedResidual []string
	for _, pred := range p.SeekKeyPredicates {
		if pred.KeyPosition == nil {
			unassignedSeek = append(unassignedSeek, pred.Kind+" "+pred.Expression)
		}
	}
	for _, cond := range p.ResidualConditions {
		hasKey := slices.ContainsFunc(cond.Columns, func(col string) bool {
			return slices.ContainsFunc(p.KeyColumns, func(key string) bool { return strings.EqualFold(key, col) })
		})
		if !hasKey {
			unassignedResidual = append(unassignedResidual, cond.Expression)
		}
	}
	if len(unassignedSeek)+len(unassignedResidual) > 0 {
		row("Unassigned to a declared key", unassignedSeek, unassignedResidual)
	}
}
