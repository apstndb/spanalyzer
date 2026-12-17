package querycli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanalyzer/internal/sqlinspect"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/cloudspannerecosystem/memefish/token"
)

type planReportSeekComparison struct {
	SourceTargetID string `json:"source_target_id" yaml:"source_target_id"`
	ForceIndex     string `json:"force_index" yaml:"force_index"`
	RequestedSize  *int   `json:"requested_size" yaml:"requested_size"`
	ErrorCode      string `json:"error_code,omitempty" yaml:"error_code,omitempty"`
}

type seekComparisonOptions struct {
	sourceTargetID string
	forceIndex     string
	sizesByLabel   map[string]*int
}

func parseSeekableKeySizes(raw string) ([]int, error) {
	if raw == "" {
		return []int{0, 1, 2, 3, 4}, nil
	}
	var sizes []int
	for _, part := range strings.Split(raw, ",") {
		size, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || size < 0 || size > 16 {
			return nil, fmt.Errorf("invalid --seekable-key-sizes value %q: select integers from 0 to 16", part)
		}
		if slices.Contains(sizes, size) {
			return nil, fmt.Errorf("duplicate --seekable-key-sizes value %d", size)
		}
		sizes = append(sizes, size)
	}
	return sizes, nil
}

// prepareSeekComparison expands one concrete registered shape. The ordinary
// collector acquires all its plans in the same catalog with identical bindings.
func prepareSeekComparison(config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan, target string, sizes []int) (*seekComparisonOptions, error) {
	selected, sourceTargetID, err := selectComparisonQuery(config, plan, target, false)
	if err != nil {
		return nil, err
	}
	if selected.Result == "row_count" || selected.Result == "row_set" {
		return nil, fmt.Errorf("comparison target %q must be a direct Spanner GoogleSQL SELECT", target)
	}
	sql, err := parseSeekComparisonSQL(selected.SQL)
	if err != nil {
		return nil, fmt.Errorf("seek comparison target %q: %w", target, err)
	}
	out := &seekComparisonOptions{sourceTargetID: sourceTargetID, forceIndex: sql.forceIndex, sizesByLabel: make(map[string]*int, len(sizes)+1)}
	queries := make([]querygen.QueryCodegenPlanQuery, 0, len(sizes)+1)
	add := func(label, text string, size *int) {
		query := *selected
		query.SQL, query.SQLSHA256 = text, planReportDigest(text)
		variant := querygen.QueryCodegenPlanQueryVariant{Label: label}
		if source := selected.ReportVariant; source != nil {
			variant = *source
			if size != nil {
				variant.Label += " / " + label
			}
		}
		variant.SQL, variant.SQLSHA256 = text, query.SQLSHA256
		query.ReportVariant = &variant
		// The omitted-size row keeps the registered shape's target ID so
		// contracts on that ID still evaluate against the selected shape.
		query.ReportVariantCanonical = size == nil && (selected.ReportVariant == nil || selected.ReportVariantCanonical)
		out.sizesByLabel[variant.Label] = size
		queries = append(queries, query)
	}
	add("seek-size=omitted", sql.baseline, nil)
	for _, size := range sizes {
		value := strconv.Itoa(size)
		add("seek-size="+value, sql.beforeSize+value+sql.afterSize, &size)
	}
	plan.Queries = queries
	plan.Writes = nil
	return out, nil
}

type seekComparisonSQL struct {
	forceIndex string
	baseline   string
	beforeSize string
	afterSize  string
}

func parseSeekComparisonSQL(sql string) (seekComparisonSQL, error) {
	// Parse the statement list to accept an optional SQL terminator while
	// retaining source offsets for the hint-only edits below. Rewritten
	// INTERVAL operands keep those offsets, and the edits use the original SQL.
	statements, _, err := sqlinspect.ParseWithIntervalOperands("", sql, memefish.ParseStatements)
	if err != nil {
		return seekComparisonSQL{}, err
	}
	if len(statements) != 1 {
		return seekComparisonSQL{}, fmt.Errorf("seek comparison requires one SELECT statement")
	}
	stmt, ok := statements[0].(*ast.QueryStatement)
	if !ok {
		return seekComparisonSQL{}, fmt.Errorf("seek comparison requires one SELECT statement")
	}
	query := stmt.Query
	if outer, ok := query.(*ast.Query); ok {
		if outer.With != nil || outer.ForUpdate != nil || len(outer.PipeOperators) != 0 {
			return seekComparisonSQL{}, fmt.Errorf("seek comparison does not support WITH, FOR UPDATE, or pipe operators")
		}
		query = outer.Query
	}
	selectQuery, ok := query.(*ast.Select)
	if !ok || selectQuery.From == nil {
		return seekComparisonSQL{}, fmt.Errorf("seek comparison requires a SELECT from one direct table")
	}
	var hint *ast.Hint
	switch table := selectQuery.From.Source.(type) {
	case *ast.TableName:
		hint = table.Hint
	case *ast.PathTableExpr:
		if len(table.Path.Idents) != 2 || table.WithOffset != nil {
			return seekComparisonSQL{}, fmt.Errorf("seek comparison requires a SELECT from one direct table")
		}
		hint = table.Hint
	default:
		return seekComparisonSQL{}, fmt.Errorf("seek comparison requires a SELECT from one direct table")
	}
	fromCount := 0
	ast.Inspect(stmt, func(node ast.Node) bool {
		if _, ok := node.(*ast.From); ok {
			fromCount++
		}
		return fromCount < 2
	})
	if fromCount != 1 {
		return seekComparisonSQL{}, fmt.Errorf("seek comparison requires one FROM clause")
	}
	if hint == nil {
		return seekComparisonSQL{}, fmt.Errorf("seek comparison requires an explicit table FORCE_INDEX hint")
	}
	result := seekComparisonSQL{baseline: sql}
	sizeIndex := -1
	for i, record := range hint.Records {
		if len(record.Key.Idents) != 1 {
			continue
		}
		switch strings.ToUpper(record.Key.Idents[0].Name) {
		case "FORCE_INDEX":
			if result.forceIndex != "" {
				return seekComparisonSQL{}, fmt.Errorf("duplicate FORCE_INDEX hint")
			}
			switch record.Value.(type) {
			case *ast.Ident, *ast.Path:
				result.forceIndex = sql[record.Value.Pos():record.Value.End()]
			default:
				return seekComparisonSQL{}, fmt.Errorf("FORCE_INDEX must name an index or _BASE_TABLE")
			}
		case "SEEKABLE_KEY_SIZE":
			if sizeIndex >= 0 {
				return seekComparisonSQL{}, fmt.Errorf("duplicate SEEKABLE_KEY_SIZE hint")
			}
			sizeIndex = i
		}
	}
	if result.forceIndex == "" {
		return seekComparisonSQL{}, fmt.Errorf("seek comparison requires an explicit table FORCE_INDEX hint")
	}
	if sizeIndex < 0 {
		end := hint.Records[len(hint.Records)-1].End()
		result.beforeSize, result.afterSize = sql[:end]+", SEEKABLE_KEY_SIZE=", sql[end:]
		return result, nil
	}

	// Remove only the size record and one separator from the baseline. The
	// lexer locates the comma without consuming commas in adjacent comments.
	size := hint.Records[sizeIndex]
	var gapStart, gapEnd token.Pos
	if sizeIndex == 0 {
		gapStart, gapEnd = size.End(), hint.Records[1].Pos()
	} else {
		gapStart, gapEnd = hint.Records[sizeIndex-1].End(), size.Pos()
	}
	lexer := memefish.Lexer{File: &token.File{Buffer: sql[gapStart:gapEnd]}}
	if err := lexer.NextToken(); err != nil || lexer.Token.Kind != "," {
		return seekComparisonSQL{}, fmt.Errorf("could not locate the separator for SEEKABLE_KEY_SIZE")
	}
	comma := gapStart + lexer.Token.Pos
	if sizeIndex == 0 {
		result.baseline = sql[:size.Pos()] + sql[size.End():comma] + sql[comma+1:]
	} else {
		result.baseline = sql[:comma] + sql[comma+1:size.Pos()] + sql[size.End():]
	}
	result.beforeSize, result.afterSize = sql[:size.Value.Pos()], sql[size.Value.End():]
	return result, nil
}

func writeSeekComparisonMarkdown(b *strings.Builder, queries []planReportQuery) {
	if len(queries) == 0 || queries[0].SeekComparison == nil {
		return
	}
	fmt.Fprintln(b, "## SEEKABLE_KEY_SIZE comparison")
	fmt.Fprintln(b)
	fmt.Fprintln(b, "| Requested size | PLAN status | Observed size by scan | Seek columns by scan | Residual columns by scan | Split Range owners |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- |")
	for _, query := range queries {
		comparison := query.SeekComparison
		if comparison == nil {
			continue
		}
		label := "omitted"
		if comparison.RequestedSize != nil {
			label = strconv.Itoa(*comparison.RequestedSize)
		}
		status := query.Status
		if comparison.ErrorCode != "" {
			status += " (" + comparison.ErrorCode + ")"
		}
		var observed, seek, residual, split []string
		for _, path := range query.AccessPaths {
			size := path.SeekableKeySize
			if size == "" {
				size = "absent"
			}
			observed = append(observed, fmt.Sprintf("#%d: %s", path.ScanIndex, size))
			if path.HasSeekCondition {
				seek = append(seek, seekComparisonColumns(path.ScanIndex, path.SeekColumns))
			}
			if path.HasResidualCondition {
				residual = append(residual, seekComparisonColumns(path.ScanIndex, path.ResidualColumns))
			}
		}
		for _, edge := range query.OperatorEdges {
			if edge.Type == "Split Range" {
				split = append(split, fmt.Sprintf("#%d", edge.ParentIndex))
			}
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s |\n", label, status,
			seekComparisonCell(observed), seekComparisonCell(seek), seekComparisonCell(residual), seekComparisonCell(split))
	}
	fmt.Fprintln(b)
}

func seekComparisonColumns(index int32, columns []string) string {
	if len(columns) == 0 {
		return fmt.Sprintf("#%d: condition present", index)
	}
	return fmt.Sprintf("#%d: %s", index, strings.Join(columns, ", "))
}

func seekComparisonCell(values []string) string {
	if len(values) == 0 {
		return "-"
	}
	return strings.NewReplacer("|", "\\|", "\n", " ", "\r", " ").Replace(strings.Join(values, ", "))
}

// selectComparisonQuery selects one registered query target. Writes are
// selected only by their explicit write/<Name> target ID and only when
// allowWrites is set; index comparison accepts UPDATE and DELETE writes with a
// DML PLAN target.
func selectComparisonQuery(config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan, target string, allowWrites bool) (*querygen.QueryCodegenPlanQuery, string, error) {
	var selected *querygen.QueryCodegenPlanQuery
	var sourceTargetID string
	for _, query := range querygen.ExpandPlanReportQueries(plan.Queries) {
		scope := query.ReportScope
		if scope == "" {
			scope = "query"
		}
		if scope != "query" && scope != "write" {
			continue
		}
		id := planReportVariantTargetID(query.Name, scope, query.ReportVariant, query.ReportVariantCanonical)
		canonical := query.ReportVariant == nil || query.ReportVariantCanonical
		if target != id && (scope != "query" || target != query.Name || !canonical) {
			continue
		}
		if selected != nil {
			return nil, "", fmt.Errorf("comparison target %q is ambiguous", target)
		}
		selected, sourceTargetID = &query, id
	}
	if selected == nil {
		return nil, "", fmt.Errorf("comparison target %q was not found", target)
	}
	if selected.ReportScope == "write" {
		if !allowWrites {
			return nil, "", fmt.Errorf("comparison target %q is a write; seek comparison supports registered SELECT queries", target)
		}
		if selected.PlanningError == "" && selected.ReportSkipReason != "" {
			return nil, "", fmt.Errorf("comparison target %q: %s", target, selected.ReportSkipReason)
		}
		var operation string
		for _, write := range plan.Writes {
			if write.Name == selected.Name {
				operation = write.Operation
			}
		}
		if selected.PlanningError == "" && operation != "update" && operation != "delete" {
			if operation == "insert_or_update" {
				// Report the public v1alpha spelling of the normalized operation.
				operation = "upsert"
			}
			return nil, "", fmt.Errorf("comparison target %q: index comparison supports UPDATE and DELETE writes, not %q", target, operation)
		}
	}
	if selected.PlanningError != "" {
		return nil, "", fmt.Errorf("comparison target %q: %s", target, selected.PlanningError)
	}
	configQuery := planReportConfigQuery(queryCodegenQueriesByName(config.Queries), *selected)
	schema := queryCodegenSchemasByName(config.Schemas)[selected.Catalog]
	if schema.Dialect != "spanner" || !planReportFederatedQueryIsZero(configQuery.Federated) {
		return nil, "", fmt.Errorf("comparison target %q must use a Spanner GoogleSQL catalog", target)
	}
	return selected, sourceTargetID, nil
}
