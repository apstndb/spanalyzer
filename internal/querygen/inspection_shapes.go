package querygen

import (
	"fmt"
	"strings"

	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/token"
)

// SpannerQueryShapes resolves a declaration into the same SQL shapes and
// bindings used for PLAN targets. The caller selects the named catalog and
// analyzes each shape separately. Plain SQL also works with a nil catalog,
// for example when checking syntax after a DDL failure. This step neither
// generates Go names nor checks that the variants share a result type.
func SpannerQueryShapes(source QueryCodegenSchema, catalog *Catalog, query QueryCodegenQuery) ([]QueryCodegenPlanQuery, error) {
	if !strings.EqualFold(emptyDefault(source.Dialect, "spanner"), "spanner") {
		return nil, fmt.Errorf("catalog %q must use the spanner dialect", source.Name)
	}
	if query.Catalog == "" || query.Catalog != source.Name {
		return nil, fmt.Errorf("query %s belongs to catalog %q, expected %q", query.Name, query.Catalog, source.Name)
	}
	if !query.Federated.isZero() || queryKind(query) == "external_query" {
		return nil, fmt.Errorf("query %s: external_query is not a Spanner source", query.Name)
	}
	resolved, err := prepareQuery(map[string]QueryCodegenSchema{source.Name: source}, query, func(QueryCodegenSchema) (*Catalog, error) {
		if catalog == nil {
			return nil, fmt.Errorf("generated queries require a catalog")
		}
		return catalog, nil
	})
	if err != nil {
		return nil, err
	}
	declared := queryKind(query)
	query.Kind = ""
	if declared != queryKind(query) {
		return nil, fmt.Errorf("query %s: kind %q does not match the declaration", query.Name, declared)
	}
	target := QueryCodegenPlanQuery{
		Name: resolved.Name, Catalog: source.Name, Kind: queryKind(resolved), Result: queryResultMode(resolved),
		SQL: resolved.SQL, SQLSHA256: digestString(resolved.SQL), Params: resolved.Params,
	}
	if queryHasOptionalMarkers(resolved) {
		if target.Result == "row_count" {
			return nil, fmt.Errorf("query %s: optional markers are not supported on DML row_count queries yet", resolved.Name)
		}
		variants, err := spannerQueryVariants(resolved)
		if err != nil {
			return nil, fmt.Errorf("query %s: %w", resolved.Name, err)
		}
		if len(variants) == 0 {
			return nil, fmt.Errorf("query %s: no SQL variants", resolved.Name)
		}
		target.Variants = toPlanQueryVariants(variants)
	}
	shapes := ExpandPlanReportQueries([]QueryCodegenPlanQuery{target})
	for _, shape := range shapes {
		if strings.TrimSpace(shape.SQL) == "" {
			return nil, fmt.Errorf("query %s: empty SQL shape", shape.Name)
		}
		if err := checkExpandedSQL(shape.SQL); err != nil {
			return nil, fmt.Errorf("query %s: %w", shape.Name, err)
		}
	}
	return shapes, nil
}

// An undeclared optional block would otherwise look like an ordinary SQL
// comment and silently contribute just its all-on shape. Match comments,
// including trailing comments, without rejecting marker text in literals.
func checkExpandedSQL(sql string) error {
	if !strings.Contains(sql, "/*?") {
		return nil
	}
	lex := &memefish.Lexer{File: &token.File{Buffer: sql}}
	for {
		if err := lex.NextToken(); err != nil {
			return err
		}
		for _, c := range lex.Token.Comments {
			if strings.HasPrefix(c.Raw, "/*?") {
				return fmt.Errorf("unexpanded SQL marker at byte %d", c.Pos)
			}
		}
		if lex.Token.Kind == token.TokenEOF {
			return nil
		}
	}
}
