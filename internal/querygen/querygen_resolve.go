package querygen

import (
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/apstndb/spanalyzer/internal/gorow"
)

// resolvedCodegen is the common input to Go emission and plan projection.
// Query fields and write-only fields stay separate: only query results require
// query decoder helpers, even when a write shares a result DTO.
type resolvedCodegen struct {
	options           GoStructOptions
	schemas           map[string]QueryCodegenSchema
	queries           []resolvedCodegenQuery
	querySpecs        []resolvedQuerySpec
	structs           map[string][]goResultField
	writeSpecs        []resolvedWriteSpec
	writeStructFields map[string][]goResultField
}

type resolvedCodegenQuery struct {
	query    QueryCodegenQuery
	fields   []goResultField
	variants []QueryCodegenPlanQueryVariant
	spec     resolvedQuerySpec
	// valueTable reports a top-level Spanner value table, taken from the
	// resolved statement rather than from its internal column name.
	valueTable bool
}

// spannerDecoderIssue reports a generated typed Spanner reader that cannot
// work. Unsupported result shapes come first, because no alias fixes them.
// Spanner omits dollar-prefixed output names from result metadata, even
// when they come from a quoted SQL alias. The Go client's ToStruct also
// matches fields by name inside ARRAY<STRUCT>.
func (q resolvedCodegenQuery) spannerDecoderIssue() *QueryCodegenPlanWarning {
	if !q.spec.isSpannerStructRead() {
		return nil
	}
	if issue := q.spannerResultShapeIssue(); issue != nil {
		return issue
	}
	path := unnamedResultField(q.fields, "")
	if path == "" {
		return nil
	}
	return &QueryCodegenPlanWarning{
		Rule: "unnamed-spanner-result-field", Severity: "error",
		Message: fmt.Sprintf("Spanner result field %s has no decodable name; add an AS alias that does not start with $", path),
	}
}

// spannerResultShapeIssue reports top-level result shapes that Spanner
// rejects at query time: value tables (SELECT AS VALUE or SELECT AS STRUCT as
// the final result), STRUCT-typed columns, and bare STRUCT fields of ARRAY<STRUCT>
// elements. ARRAY<STRUCT> columns, nested ARRAY<STRUCT> fields and
// value tables nested in a subquery remain allowed.
func (q resolvedCodegenQuery) spannerResultShapeIssue() *QueryCodegenPlanWarning {
	if q.valueTable {
		// A value table has one column. Renaming a STRUCT value still returns
		// a STRUCT column, so STRUCT values need their fields flattened.
		advice := "remove AS VALUE and select the value as a named column, for example SELECT expr AS name"
		if len(q.fields) == 1 && q.fields[0].Kind == "STRUCT" && !q.fields[0].Repeated {
			advice = "flatten the STRUCT fields into named columns, for example SELECT v.a AS a, v.b AS b FROM (SELECT AS STRUCT ...) AS v"
		}
		return &QueryCodegenPlanWarning{
			Rule: "unsupported-spanner-result-shape", Severity: "error",
			Message: "Spanner does not return a top-level value table (SELECT AS VALUE or SELECT AS STRUCT); " + advice,
		}
	}
	for i, f := range q.fields {
		if f.Kind != "STRUCT" {
			continue
		}
		column := resultShapeFieldName(f.Name, i, true)
		if !f.Repeated {
			return &QueryCodegenPlanWarning{
				Rule: "unsupported-spanner-result-shape", Severity: "error",
				Message: fmt.Sprintf("Spanner cannot return STRUCT result column %s; select its fields as separate named columns, or return ARRAY(SELECT AS STRUCT ...)", column),
			}
		}
		if path := bareStructInArrayElement(f.Fields, column+"[]."); path != "" {
			return &QueryCodegenPlanWarning{
				Rule: "unsupported-spanner-result-shape", Severity: "error",
				Message: fmt.Sprintf("Spanner cannot return STRUCT field %s directly inside an ARRAY<STRUCT> element; select its fields as separate named element fields, or make it ARRAY(SELECT AS STRUCT ...)", path),
			}
		}
	}
	return nil
}

// bareStructInArrayElement returns the first field of an ARRAY<STRUCT>
// element that is itself a non-repeated STRUCT. A nested ARRAY<STRUCT> field
// is allowed, so its element fields are checked in turn.
func bareStructInArrayElement(fields []goResultField, prefix string) string {
	for i, f := range fields {
		if f.Kind != "STRUCT" {
			continue
		}
		path := prefix + resultShapeFieldName(f.Name, i, false)
		if !f.Repeated {
			return path
		}
		if nested := bareStructInArrayElement(f.Fields, path+"[]."); nested != "" {
			return nested
		}
	}
	return ""
}

// resultShapeFieldName names a field in a shape diagnostic, using its
// 1-based ordinal when Spanner would return it without a name. A name that
// contains path punctuation is quoted, so a field literally named
// "child.with.dot" or "#1" cannot be read as a path or as an ordinal.
func resultShapeFieldName(name string, index int, topLevel bool) string {
	if unnamedSpannerResultName(name, topLevel) {
		return fmt.Sprintf("#%d", index+1)
	}
	if strings.ContainsAny(name, ".[]#`") {
		return quoteGoogleSQLIdent(name)
	}
	return name
}

func unnamedResultField(fields []goResultField, prefix string) string {
	for i, f := range fields {
		// Top-level aliases beginning with $ are internal output names. Nested
		// fields already use the resolved STRUCT type, where a declared field
		// (for example in a CAST) can really be named "$custom".
		if unnamedSpannerResultName(f.Name, prefix == "") {
			return fmt.Sprintf("%s#%d", prefix, i+1)
		}
		if len(f.Fields) > 0 {
			path := prefix + f.Name
			if f.Repeated {
				path += "[]"
			}
			if missing := unnamedResultField(f.Fields, path+"."); missing != "" {
				return missing
			}
		}
	}
	return ""
}

func unnamedSpannerResultName(name string, topLevel bool) bool {
	return name == "" || (topLevel && strings.HasPrefix(name, "$"))
}

type resolutionMode int

const (
	resolveStrict resolutionMode = iota
	collectGenerationErrors
	collectPlanningErrors
)

// resolveQueryCodegen owns input validation, SQL analysis, DTO merging, write
// planning and package namespace validation for both public entry points.
// Audit-only catalog metadata and warnings remain in the plan projection.
func resolveQueryCodegen(config QueryCodegenConfig, baseDir string) (*resolvedCodegen, error) {
	return resolveGeneration(config, baseDir, resolveStrict)
}

func resolveGeneration(config QueryCodegenConfig, baseDir string, mode resolutionMode) (*resolvedCodegen, error) {
	keepGoing := mode != resolveStrict
	if len(config.Queries) == 0 && len(config.Writes) == 0 {
		return nil, fmt.Errorf("no queries or writes configured")
	}
	options := GoStructOptions{
		PackageName: config.Package,
		StructName:  "QueryRow",
		Target:      GoStructTarget(strings.ToLower(string(config.Client))),
	}
	if options.Target == "" {
		options.Target = GoStructTargetBoth
	}
	if err := gorow.ValidateOptions(options); err != nil {
		return nil, err
	}
	schemas, err := queryCodegenSchemas(config)
	if err != nil {
		return nil, err
	}
	r := &resolvedCodegen{options: options, schemas: schemas, structs: map[string][]goResultField{}, writeStructFields: map[string][]goResultField{}}
	var failures []error
	// A shared DDL read or parse failure belongs to the catalog. Report it
	// once and continue checking targets in the remaining catalogs.
	catalogOK := map[string]bool{}
	checkCatalog := func(name string) bool {
		if ok, seen := catalogOK[name]; seen {
			return ok
		}
		schema, found := schemas[name]
		if found && strings.EqualFold(emptyDefault(schema.Dialect, "spanner"), "spanner") && schema.DDL != "" {
			if _, err := codegenSpannerCatalog(schema, baseDir); err != nil {
				failures = append(failures, fmt.Errorf("catalog %s: %w", name, err))
				catalogOK[name] = false
				return false
			}
		}
		catalogOK[name] = true
		return true
	}
	for i, query := range config.Queries {
		if keepGoing {
			if name, err := querySourceName(schemas, query); err == nil && !checkCatalog(name) {
				continue
			}
		}
		item, err := resolveGenerationQuery(schemas, baseDir, query, query.position.index(i))
		if err == nil {
			err = r.acceptQuery(item, mode)
		}
		if err != nil {
			if !keepGoing {
				return nil, err
			}
			failures = append(failures, err)
		}
	}
	for i, write := range config.Writes {
		if keepGoing && !checkCatalog(writeSourceName(schemas, write)) {
			continue
		}
		spec, err := resolveWriteSpec(schemas, write, baseDir)
		if err == nil {
			spec.Index = write.position.index(i)
			err = r.acceptWrite(spec, keepGoing)
		}
		if err != nil {
			if !keepGoing {
				return nil, err
			}
			failures = append(failures, err)
		}
	}
	if len(failures) > 0 {
		return nil, errors.Join(failures...)
	}
	r.writeSpecs, err = attachWriteSpecNames(r.writeSpecs, r.writeStructFields, r.structs, options.Target)
	if err != nil {
		return nil, err
	}
	if err := r.validateNamespace(); err != nil {
		return nil, err
	}
	return r, nil
}

type catalogLoader func(QueryCodegenSchema) (*Catalog, error)

func prepareQuery(schemas map[string]QueryCodegenSchema, query QueryCodegenQuery, load catalogLoader) (QueryCodegenQuery, error) {
	if query.Name == "" {
		return QueryCodegenQuery{}, fmt.Errorf("query name is required")
	}
	if err := validateQueryCodegenQuery(query); err != nil {
		return QueryCodegenQuery{}, err
	}
	query, err := resolveCodegenQuerySQL(schemas, query, load)
	if err != nil {
		return QueryCodegenQuery{}, err
	}
	if err := validateQueryCodegenParams(query); err != nil {
		return QueryCodegenQuery{}, err
	}
	return query, nil
}

func resolveGenerationQuery(schemas map[string]QueryCodegenSchema, baseDir string, query QueryCodegenQuery, index int) (resolvedCodegenQuery, error) {
	query, err := prepareQuery(schemas, query, func(s QueryCodegenSchema) (*Catalog, error) {
		return codegenSpannerCatalog(s, baseDir)
	})
	if err != nil {
		return resolvedCodegenQuery{}, err
	}
	fields, variants, valueTable, err := analyzeCodegenQuery(schemas, query, baseDir)
	if err != nil {
		return resolvedCodegenQuery{}, err
	}
	fields, err = applyRequiredFields(fields, query.Required, query.RequiredPolicy)
	if err != nil {
		return resolvedCodegenQuery{}, fmt.Errorf("query %s: %w", query.Name, err)
	}
	structName := queryResultStructName(query)
	spec, err := newResolvedQuerySpec(schemas, query, structName, index)
	if err != nil {
		return resolvedCodegenQuery{}, err
	}
	if err := validateUniqueQueryResultFieldNamesAtPath(fields, "", spec.isSpannerStructRead()); err != nil {
		return resolvedCodegenQuery{}, fmt.Errorf("query %s: %w", query.Name, err)
	}
	return resolvedCodegenQuery{query: query, fields: fields, variants: variants, spec: spec, valueTable: valueTable}, nil
}

func (r *resolvedCodegen) validateNamespace() error {
	return validateGeneratedPackageNamespace(r.querySpecs, r.writeSpecs, r.structs, r.writeStructFields, r.options.Target)
}

// When collecting errors, a rejected target must not claim DTO fields or
// generated identifiers that would mask errors in later targets.
func (r *resolvedCodegen) acceptQuery(item resolvedCodegenQuery, mode resolutionMode) error {
	candidate := *r
	if mode == collectGenerationErrors {
		if issue := item.spannerDecoderIssue(); issue != nil {
			return fmt.Errorf("query %s: %s", item.query.Name, issue.Message)
		}
		if item.spec.BuilderFunc != "" {
			if _, _, err := emitQueryGoBuilder(item.query, item.spec.BuilderFunc, item.spec.ParamsType); err != nil {
				return fmt.Errorf("query %s: %w", item.query.Name, err)
			}
		}
	}
	if mode != resolveStrict {
		candidate.structs = maps.Clone(r.structs)
	}
	name := item.spec.ResultStruct
	merged, err := mergeGoResultFields(candidate.structs[name], item.fields)
	if err != nil {
		if issue := item.spannerDecoderIssue(); issue != nil {
			return fmt.Errorf("query %s result_struct %s: %s (%w)", item.query.Name, name, issue.Message, err)
		}
		return fmt.Errorf("query %s result_struct %s: %w", item.query.Name, name, err)
	}
	candidate.structs[name] = merged
	candidate.queries = append(candidate.queries, item)
	candidate.querySpecs = append(candidate.querySpecs, item.spec)
	if mode != resolveStrict {
		if err := candidate.validateNamespace(); err != nil {
			return err
		}
	}
	*r = candidate
	return nil
}

func (r *resolvedCodegen) acceptWrite(spec resolvedWriteSpec, keepGoing bool) error {
	candidate := *r
	if keepGoing {
		candidate.structs = maps.Clone(r.structs)
		candidate.writeStructFields = maps.Clone(r.writeStructFields)
	}
	if err := candidate.addWrite(spec); err != nil {
		return err
	}
	if keepGoing {
		if _, err := attachWriteSpecNames(candidate.writeSpecs, candidate.writeStructFields, candidate.structs, candidate.options.Target); err != nil {
			return err
		}
		if err := candidate.validateNamespace(); err != nil {
			return err
		}
	}
	*r = candidate
	return nil
}
