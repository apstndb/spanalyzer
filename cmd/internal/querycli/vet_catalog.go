package querycli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/catalogmodel"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanalyzer/internal/workload"
)

// A failed DDL parse invalidates all dependent targets. Key the diagnostic by
// catalog, even when two names point to the same file. Check only input syntax
// here: the codegen catalog rejects some valid read schemas (expression keys).
func inspectPlanOnly(config querygen.QueryCodegenConfig, baseDir string) inspectionPlan {
	var roots []string
	for _, q := range config.Queries {
		roots = append(roots, q.Catalog, q.Federated.SpannerSource)
	}
	for _, w := range config.Writes {
		roots = append(roots, w.Catalog)
	}
	var result inspectionPlan
	var causes []error
	addError := func(scope, name string, err error) {
		d := vetDiagnosticFromError(err)
		d.Scope, d.Name = scope, name
		result.Errors = append(result.Errors, d)
		causes = append(causes, err)
	}
	// v1alpha normalizes the dialect. Match the query planner's default
	// when this helper is called with a directly constructed config.
	spannerDDL := func(src querygen.QueryCodegenSchema) bool {
		return src.Dialect == "" || strings.EqualFold(src.Dialect, "spanner")
	}
	failed := map[string]int{}
	for _, src := range config.SchemasForInspection(roots...) {
		if !spannerDDL(src) || src.DDL == "" {
			continue
		}
		path := src.DDL
		if !filepath.IsAbs(path) {
			path = filepath.Join(baseDir, path)
		}
		data, err := os.ReadFile(path)
		if err == nil {
			_, err = catalogmodel.ParseScript(path, string(data))
		}
		if err != nil {
			failed[src.Name] = len(result.Errors)
			addError("catalog", src.Name, err)
		}
	}
	if len(failed) == 0 {
		return buildInspectionPlan(config, baseDir)
	}

	// Use the report planner's dependency closure so a failing Spanner
	// source cannot cause secondary errors on a BigQuery binding. Preserve
	// declaration positions for conflicts among the remaining targets.
	affected := map[string][]int{}
	sources := map[string]querygen.QueryCodegenSchema{}
	rest := config
	rest.Schemas, rest.Queries, rest.Writes = nil, nil, nil
	for _, src := range config.Schemas {
		sources[src.Name] = src
		for _, dep := range config.SchemasForInspection(src.Name) {
			if n, ok := failed[dep.Name]; ok {
				affected[src.Name] = append(affected[src.Name], n)
			}
		}
		if len(affected[src.Name]) == 0 {
			rest.Schemas = append(rest.Schemas, src)
		}
	}
	skip := func(id string, catalogs ...string) bool {
		// A federated source can reach the same error via both the
		// warehouse connection and the resolved inner query.
		seen := make(map[int]bool)
		for _, catalog := range catalogs {
			for _, n := range affected[catalog] {
				if seen[n] {
					continue
				}
				seen[n] = true
				d := &result.Errors[n]
				d.NotEvaluated = append(d.NotEvaluated, id)
			}
		}
		return len(seen) > 0
	}
	var parser blockedParser
	for i, q := range config.Queries {
		if !skip(workload.TargetID(q.Name, "", nil, false), q.Catalog, q.Federated.SpannerSource) {
			rest.Queries = append(rest.Queries, config.QueryForInspection(i))
		} else if src := sources[q.Catalog]; spannerDDL(src) && q.SQL != "" {
			if err := parser.check(src, q); err != nil {
				addError("query", q.Name, err)
			}
		}
	}
	for i, w := range config.Writes {
		if !skip(workload.TargetID(w.Name, "write", nil, false), w.Catalog) {
			rest.Writes = append(rest.Writes, config.WriteForInspection(i))
		}
	}
	if len(rest.Queries)+len(rest.Writes) > 0 {
		healthy := buildInspectionPlan(rest, baseDir)
		result.Plan = healthy.Plan
		result.Errors = append(result.Errors, healthy.Errors...)
		causes = append(causes, healthy.cause)
	}
	result.cause = errors.Join(causes...)
	return result
}

// Keep independent syntax, binding and optional-template diagnostics without
// constructing a reader or resolving names against an incomplete schema.
type blockedParser struct {
	helper *spanalyzer.GoogleSQLHelper
}

func (p *blockedParser) check(src querygen.QueryCodegenSchema, q querygen.QueryCodegenQuery) error {
	shapes, err := querygen.SpannerQueryShapes(src, nil, q)
	if err != nil {
		return err
	}
	if p.helper == nil {
		empty, err := spanalyzer.BuildGoogleSQLCatalogFromDDL("empty.sql", "", nil)
		if err != nil {
			return err
		}
		p.helper = empty.Helper()
	}
	for _, shape := range shapes {
		for _, param := range shape.Params {
			switch strings.ToLower(strings.TrimSpace(param.Optional)) {
			case "orderby_choice", "sql_choice":
				continue
			}
			if _, err := spanalyzer.ParseTypeSpec("param", param.Type); err != nil {
				return fmt.Errorf("parameter %s: %w", param.Name, err)
			}
		}
		if _, err := p.helper.Parse("query", shape.SQL); err != nil {
			if shape.ReportVariant != nil {
				return fmt.Errorf("variant %s: %w", shape.ReportVariant.Label, err)
			}
			return err
		}
	}
	return nil
}

func unevaluatedSummary(ids []string) string {
	const maxNames = 3
	preview := strings.Join(ids[:min(maxNames, len(ids))], ", ")
	if len(ids) > maxNames {
		preview += ", ..."
	}
	return fmt.Sprintf("  not evaluated (%d): %s\n", len(ids), preview)
}
