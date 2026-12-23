package querygen

import (
	"slices"

	"github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/workload"
)

// ExpandPlanReportQueries returns one target per optional SQL shape. The
// canonical all-on shape keeps the query's original target identity.
func ExpandPlanReportQueries(queries []QueryCodegenPlanQuery) []QueryCodegenPlanQuery {
	out := []QueryCodegenPlanQuery{}
	for _, query := range queries {
		if len(query.Variants) == 0 {
			out = append(out, query)
			continue
		}
		for _, selected := range workload.Expand(query.Params, query.Variants) {
			target := query
			target.Variants = nil
			target.SQL, target.SQLSHA256 = selected.Variant.SQL, selected.Variant.SQLSHA256
			target.ReportVariant = &selected.Variant
			target.ReportVariantCanonical = selected.Canonical
			target.Params = selected.Params
			out = append(out, target)
		}
	}
	return out
}

// Zero denotes a target still in its original slice. Selection records its
// one-based position so diagnostics can report the original zero-based index.
type declarationPosition int

func (p declarationPosition) index(fallback int) int {
	if p == 0 {
		return fallback
	}
	return int(p) - 1
}

// QueryForInspection copies a query with its declaration position intact
// for use in a filtered or single-target plan.
func (c QueryCodegenConfig) QueryForInspection(i int) QueryCodegenQuery {
	q := c.Queries[i]
	if q.position == 0 {
		q.position = declarationPosition(i + 1)
	}
	return q
}

// WriteForInspection preserves the index in writes, independently of queries.
func (c QueryCodegenConfig) WriteForInspection(i int) QueryCodegenWrite {
	w := c.Writes[i]
	if w.position == 0 {
		w.position = declarationPosition(i + 1)
	}
	return w
}

// BuildQueryCodegenReportPlan resolves each configured query independently.
// Unlike generation, reporting retains an invalid target so another query or
// catalog can still be inspected. Public config-shape validation remains strict.
func BuildQueryCodegenReportPlan(config QueryCodegenConfig, baseDir string) *QueryCodegenPlan {
	plan := &QueryCodegenPlan{PlanVersion: 1}
	for i := range config.Queries {
		query := config.QueryForInspection(i)
		one := config
		one.Queries, one.Writes = []QueryCodegenQuery{query}, nil
		one.Schemas = config.SchemasForInspection(query.Catalog, query.Federated.SpannerSource)
		resolved, err := BuildQueryCodegenPlan(one, baseDir)
		if err != nil {
			plan.Queries = append(plan.Queries, QueryCodegenPlanQuery{
				Name: query.Name, Catalog: query.Catalog, Kind: queryKind(query), Result: queryResultMode(query),
				SQL: query.SQL, Params: query.Params, PlanningError: err.Error(),
			})
			continue
		}
		plan.Queries = append(plan.Queries, resolved.Queries...)
	}
	for i := range config.Writes {
		write := config.WriteForInspection(i)
		one := config
		one.Queries, one.Writes = nil, []QueryCodegenWrite{write}
		one.Schemas = config.SchemasForInspection(write.Catalog)
		target := QueryCodegenPlanQuery{Name: write.Name, Catalog: write.Catalog, Kind: "write", ReportScope: "write", Result: "row_count"}
		resolved, err := resolveQueryCodegen(one, baseDir)
		if err != nil {
			target.PlanningError = err.Error()
			plan.Queries = append(plan.Queries, target)
			continue
		}
		spec := resolved.writeSpecs[0]
		var schema QueryCodegenSchema
		for _, candidate := range one.Schemas {
			if candidate.Name == spec.Catalog {
				schema = candidate
				break
			}
		}
		model, countErr := mutationCountCatalog(schema, baseDir)
		var counts map[string]spanalyzer.MutationCountReport
		if countErr == nil && model != nil {
			counts, countErr = writeMutationCounts(model, spec)
		}
		countError := ""
		if countErr != nil {
			countError = countErr.Error()
		}
		plan.Writes = append(plan.Writes, newMutationCountPlanWrite(spec, counts, countError))
		target.ReportWriteParamColumns = map[string]string{}
		for _, column := range spec.InputColumns {
			target.ReportWriteParamColumns[column.Name] = writeParamName(spec, column)
		}
		if !slices.Contains(spec.Methods, "dml") {
			target.ReportSkipReason = "mutation-only write has no SQL PLAN target"
			plan.Queries = append(plan.Queries, target)
			continue
		}
		target.SQL = writeDMLSQL(spec)
		target.SQLSHA256 = digestString(target.SQL)
		for _, column := range spec.InputColumns {
			typeSQL, err := typeSpecSQL(column.Type)
			if err != nil {
				target.PlanningError = err.Error()
				break
			}
			target.Params = append(target.Params, QueryCodegenParam{Name: writeParamName(spec, column), Type: typeSQL})
		}
		plan.Queries = append(plan.Queries, target)
	}
	return plan
}

// SchemasForInspection keeps only the target catalogs and their dependencies. Digesting an unrelated
// missing DDL file must not turn every otherwise-valid target into an error.
func (c QueryCodegenConfig) SchemasForInspection(names ...string) []QueryCodegenSchema {
	schemas := c.Schemas
	needed := map[string]bool{}
	for _, name := range names {
		needed[name] = true
	}
	for changed := true; changed; {
		changed = false
		for _, schema := range schemas {
			if !needed[schema.Name] {
				continue
			}
			var sources []string
			for _, external := range append(slices.Clone(schema.ExternalSchemas), schema.ExternalQueryConnections...) {
				sources = append(sources, external.SpannerSource)
			}
			for _, dataset := range schema.SpannerExternalDatasets {
				sources = append(sources, dataset.SpannerSource)
			}
			for _, source := range sources {
				if source != "" && !needed[source] {
					needed[source], changed = true, true
				}
			}
		}
	}
	out := []QueryCodegenSchema{}
	for _, schema := range schemas {
		if needed[schema.Name] {
			out = append(out, schema)
		}
	}
	return out
}
