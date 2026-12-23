package querygen

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// SQL inspection should agree with the generator even with no DDL file to
// reread and no result struct to build.
func TestSpannerQueryShapes(t *testing.T) {
	dir := t.TempDir()
	const ddl = "CREATE TABLE T (Id INT64 NOT NULL, Val STRING(50)) PRIMARY KEY(Id); CREATE INDEX ByVal ON T(Val);"
	src := QueryCodegenSchema{Name: "app", Dialect: "spanner", DDL: "schema.sql"}
	writeTestFile(t, filepath.Join(dir, src.DDL), ddl)
	catalog, err := BuildSchemaCatalog("saved.sql", ddl)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []QueryCodegenQuery{
		{Name: "Plain", SQL: "SELECT Id FROM T WHERE Id=@id", Params: []QueryCodegenParam{{Name: "id", Type: "INT64"}}},
		{Name: "Optional", SQL: "SELECT Id FROM T WHERE TRUE /*?optional:id*/ AND Id=@id /*?end*/", Params: []QueryCodegenParam{{Name: "id", Type: "INT64", Optional: "omit_when_null"}}},
		{Name: "FromTable", Table: "T", KeyPrefix: []string{"Id"}},
		{Name: "FromIndex", Index: "ByVal"},
		{Name: "Choose", SQL: "SELECT Id FROM T /*?orderby:sort*/ ORDER BY Id /*?end*/", Params: []QueryCodegenParam{{Name: "sort", Optional: "orderby_choice", Default: "up", Choices: map[string]string{"up": "ORDER BY Id", "down": "ORDER BY Id DESC"}}}},
	} {
		t.Run(q.Name, func(t *testing.T) {
			q.Catalog = src.Name
			q.ResultStruct = q.Name + "Row"
			plan, err := BuildQueryCodegenPlan(QueryCodegenConfig{Package: "db", Schemas: []QueryCodegenSchema{src}, Queries: []QueryCodegenQuery{q}}, dir)
			if err != nil {
				t.Fatal(err)
			}
			want := ExpandPlanReportQueries(plan.Queries)
			offline := src
			offline.DDL = "absent.sql"
			q.ResultStruct = ""
			got, err := SpannerQueryShapes(offline, catalog, q)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(want) {
				t.Fatalf("%d shapes, want %d", len(got), len(want))
			}
			for i, x := range got {
				y := want[i]
				if x.SQL != y.SQL || x.SQLSHA256 != y.SQLSHA256 || x.Name != y.Name || x.Catalog != y.Catalog || x.Kind != y.Kind || x.Result != y.Result ||
					!reflect.DeepEqual(x.Params, y.Params) || !reflect.DeepEqual(x.ReportVariant, y.ReportVariant) ||
					x.ReportVariantCanonical != y.ReportVariantCanonical {
					t.Fatalf("shape %d differs: %+v, want %+v", i, x, y)
				}
			}
		})
	}
}

func TestSpannerQueryShapesBoundaries(t *testing.T) {
	src := QueryCodegenSchema{Name: "app"}
	q := QueryCodegenQuery{Catalog: "app", Name: "Q", SQL: "SELECT Unknown FROM Missing"}
	if got, err := SpannerQueryShapes(src, nil, q); err != nil || len(got) != 1 || got[0].SQL != q.SQL {
		t.Fatalf("unresolved SQL: %v %v", got, err)
	}
	for _, tc := range []struct {
		query QueryCodegenQuery
		want  string
	}{
		{QueryCodegenQuery{Name: "Implicit", SQL: "SELECT 1"}, "catalog"},
		{QueryCodegenQuery{Name: "Empty", Catalog: "app", Kind: "sql", SQL: " "}, "exactly one"},
		{QueryCodegenQuery{Name: "Mixed", Catalog: "app", SQL: "SELECT 1", Table: "T"}, "exactly one"},
		{QueryCodegenQuery{Name: "Mixed", Catalog: "app", Kind: "index", SQL: "SELECT 1"}, "kind"},
		{QueryCodegenQuery{Name: "Foreign", Catalog: "app", Kind: "external_query", Federated: QueryCodegenFederatedQuery{InnerSQL: "SELECT 1"}}, "external_query"},
		{QueryCodegenQuery{Name: "Unhandled", Catalog: "app", Kind: "external_query", SQL: "SELECT 1"}, "external_query"},
		{QueryCodegenQuery{Name: "Orphan", Catalog: "app", SQL: "SELECT 1 /*?optional:p*/ WHERE @p /*?end*/", Params: []QueryCodegenParam{{Name: "p", Type: "BOOL"}}}, "marker"},
		{QueryCodegenQuery{Name: "Typo", Catalog: "app", SQL: "SELECT 1 /*?option:p*/ WHERE TRUE /*?end*/"}, "marker"},
		{QueryCodegenQuery{Name: "Trailing", Catalog: "app", SQL: "SELECT 1 /*?end*/"}, "marker"},
		{QueryCodegenQuery{Name: "Dml", Catalog: "app", Result: "row_count", SQL: "DELETE FROM T WHERE TRUE /*?optional:p*/ AND @p /*?end*/", Params: []QueryCodegenParam{{Name: "p", Type: "BOOL", Optional: "omit_when_null"}}}, "row_count"},
		{QueryCodegenQuery{Name: "Bad", Catalog: "other", SQL: "SELECT 1"}, "other"},
		{QueryCodegenQuery{Catalog: "app", Name: "Bad", Table: "T"}, "catalog"},
		{QueryCodegenQuery{Catalog: "app", Name: "Bad", SQL: "SELECT 1", Params: []QueryCodegenParam{{Name: "p", Type: "INT64"}, {Name: "P", Type: "STRING"}}}, "duplicate param"},
		{QueryCodegenQuery{Catalog: "app", Name: "Bad", SQL: "SELECT 1", Params: []QueryCodegenParam{{Name: "p", Type: "INT64", Optional: "omit_when_null"}}}, "p"},
	} {
		got, err := SpannerQueryShapes(src, nil, tc.query)
		if err == nil || !strings.Contains(err.Error(), tc.want) || len(got) != 0 {
			t.Errorf("%s: %v %v", tc.want, got, err)
		}
	}
	q.SQL = "SELECT '/*?optional:p*/ value /*?end*/' AS Text"
	if got, err := SpannerQueryShapes(src, nil, q); err != nil || len(got) != 1 || got[0].SQL != q.SQL {
		t.Fatalf("marker in a string %v: %v", got, err)
	}
	src.Dialect = "bigquery"
	if _, err := SpannerQueryShapes(src, nil, q); err == nil {
		t.Error("accepted BigQuery")
	}
}

func TestSchemasForInspection(t *testing.T) {
	cfg := QueryCodegenConfig{Schemas: []QueryCodegenSchema{
		{Name: "unrelated"},
		{Name: "app"},
		{Name: "warehouse", ExternalQueryConnections: []QueryCodegenExternalSchema{{SpannerSource: "app"}},
			SpannerExternalDatasets: []QueryCodegenSpannerExternalDataset{{SpannerSource: "backup"}}},
		{Name: "backup"},
	}}
	got := cfg.SchemasForInspection("warehouse", "app")
	if !reflect.DeepEqual(got, cfg.Schemas[1:]) {
		t.Errorf("catalogs: %+v", got)
	}
}
