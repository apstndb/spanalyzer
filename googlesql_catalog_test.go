package spanalyzer

import (
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

func TestGraphTableIdentity(t *testing.T) {
	const ddl = `CREATE SCHEMA app;
CREATE TABLE T (id INT64 NOT NULL, V STRING(MAX)) PRIMARY KEY(id);
CREATE TABLE app.T (tenant INT64 NOT NULL, id INT64 NOT NULL) PRIMARY KEY(tenant);
CREATE PROPERTY GRAPH MyGraph NODE TABLES (T LABEL LocalNode PROPERTIES (V));`
	// Table registration normally iterates over a map. Exercise both orders
	// deterministically, including the intermediate state with only app.T.
	for _, order := range [][2]string{{"T", "app.T"}, {"app.T", "T"}} {
		t.Run(order[0]+" first", func(t *testing.T) {
			c, err := BuildGoogleSQLCatalogFromDDL("empty.sql", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			schema, err := BuildSchemaCatalog("graph.sql", ddl)
			if err != nil {
				t.Fatal(err)
			}
			c.SpannerCatalog = schema
			for i, key := range order {
				if err := c.addTable(schema.Tables[key]); err != nil {
					t.Fatal(err)
				}
				if i == 0 && key == "app.T" && c.tables["T"] != nil {
					t.Error("app.T registered as T")
				}
			}
			state := propertyGraphBuildState{catalog: c}
			for _, key := range order {
				input, table, err := state.inputTable(&GraphElement{Name: key})
				if err != nil {
					t.Fatal(err)
				}
				full, err := input.FullName()
				if err != nil {
					t.Fatal(err)
				}
				if full != key || table != schema.Tables[key] {
					t.Errorf("graph element %s resolved to GoogleSQL table %s and base %s", key, full, table.Name)
				}
			}
			if err := c.addPropertyGraphs(); err != nil {
				t.Fatal(err)
			}
			analyzer, err := NewAnalyzerFromGoogleSQLCatalog(c)
			if err != nil {
				t.Fatal(err)
			}
			row, err := analyzer.RowTypeForStatement("GRAPH MyGraph MATCH (n:LocalNode) RETURN n.V AS V")
			if err != nil {
				t.Fatal(err)
			}
			if len(row.Fields) != 1 {
				t.Fatalf("graph result = %v", row)
			}
			assertField(t, row.Fields[0], "V", spannerpb.TypeCode_STRING)
		})
	}
}
