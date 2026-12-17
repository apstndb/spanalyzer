package querycli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpannerReadResultNames(t *testing.T) {
	const schema = "CREATE TABLE T (Id INT64 NOT NULL, S STRING(MAX)) PRIMARY KEY (Id);"
	for _, tc := range []struct{ name, kind, mode, sql, missing string }{
		{"expression", "spanner", "many", "SELECT Id + 1, S FROM T", "#1"},
		{"named", "spanner", "many", "SELECT Id + 1 AS next, S FROM T", ""},
		{"nested", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT Id + 1, S FROM T) AS kids", "kids[].#1"},
		{"nested named", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT Id + 1 AS next, S FROM T) AS kids", ""},
		{"set operation", "spanner", "maybe_one", "SELECT 1 UNION ALL SELECT 2 AS x", "#1"},
		{"set operation named", "spanner", "maybe_one", "SELECT 1 AS x UNION ALL SELECT 2", ""},
		{"quoted dollar prefix", "spanner", "many", "SELECT 1 AS `$custom`", "#1"},
		{"overlapping internal names", "spanner", "one", "SELECT 1, 2 AS `$col1`", "#1"},
		{"embedded dollar", "spanner", "many", "SELECT 1 AS `pre$mid`", ""},
		{"declared struct field", "spanner", "many", "SELECT ARRAY(SELECT AS VALUE CAST(STRUCT(1 AS a) AS STRUCT<`$custom` INT64>)) AS kids", ""},
		{"two unnamed elements", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT 1, 2) AS kids", "kids[].#1"},
		{"deeper nesting", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT ARRAY(SELECT AS STRUCT 1 AS a, 2) AS sub) AS kids", "kids[].sub[].#2"},
		{"aggregate", "spanner", "many", "SELECT COUNT(*) FROM T", "#1"},
		{"star", "spanner", "many", "SELECT * FROM T", ""},
		{"iterator DML", "spanner", "row_set", "UPDATE T SET S='x' WHERE TRUE THEN RETURN Id + 1", ""},
		{"BigQuery", "bigquery", "many", "SELECT 1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			config := filepath.Join(dir, "queries.yaml")
			ddl := ""
			if tc.kind == "spanner" {
				writeTestFile(t, filepath.Join(dir, "schema.sql"), schema)
				ddl = "  ddl: schema.sql\n"
			}
			writeTestFile(t, config, fmt.Sprintf(`version: v1alpha
go:
  package: example
  out: out.go
catalogs:
- name: app
  kind: %s
%squeries:
- name: Q
  kind: sql
  catalog: app
  sql: %s
  result:
    struct: R
    cardinality: %s
rules:
  suppressions:
  - scope: query/Q
    rule: unnamed-spanner-result-field
    reason: Regression control for decoder errors.
`, tc.kind, ddl, tc.sql, tc.mode))
			var out bytes.Buffer
			err := run([]string{"vet", "--config", config, "--output", "json"}, &out, &bytes.Buffer{})
			var report vetReport
			if e := json.Unmarshal(out.Bytes(), &report); e != nil {
				t.Fatal(e)
			}
			if tc.missing == "" {
				if err != nil {
					t.Fatalf("vet: %v: %s", err, out.String())
				}
			} else {
				if err == nil || len(report.Diagnostics) != 1 {
					t.Fatalf("vet: %v: %s", err, out.String())
				}
				d := report.Diagnostics[0]
				if d.Rule != "unnamed-spanner-result-field" || d.Suppressible || d.Suppressed || d.Severity != "error" || d.Stage != "result_decoding" || d.Name != "Q" || !strings.Contains(d.Message, tc.missing) || !strings.Contains(d.Message, "AS alias") {
					t.Fatalf("unexpected diagnostic: %+v", d)
				}
			}
			path := filepath.Join(dir, "out.go")
			writeTestFile(t, path, "original")
			err = run([]string{"generate", "--config", config}, &bytes.Buffer{}, &bytes.Buffer{})
			if tc.missing == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				data, e := os.ReadFile(path)
				if err == nil || !strings.Contains(err.Error(), tc.missing) || !strings.Contains(err.Error(), "AS alias") || e != nil || string(data) != "original" {
					t.Fatalf("generate: %v, output preserved: %v", err, string(data) == "original")
				}
			}
		})
	}
}

func TestSharedResultStructReportsUnnamedFieldConflict(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "queries.yaml")
	writeTestFile(t, config, `version: v1alpha
go:
  package: example
catalogs:
- name: app
  kind: spanner
queries:
- name: Integer
  kind: sql
  catalog: app
  sql: SELECT 1
  result: {struct: Shared}
- name: Text
  kind: sql
  catalog: app
  sql: SELECT 'text'
  result: {struct: Shared}
`)
	err := run([]string{"generate", "--config", config}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "AS alias") || !strings.Contains(err.Error(), "conflicting types") {
		t.Fatalf("expected alias and shared type conflict diagnostics, got %v", err)
	}
}
