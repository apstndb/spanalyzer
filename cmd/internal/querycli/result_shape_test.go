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

// Spanner rejects top-level value tables and STRUCT-typed columns at query
// time, so generated typed readers report the shape before any alias advice.
func TestSpannerReadResultShapes(t *testing.T) {
	const schema = "CREATE TABLE T (Id INT64 NOT NULL, S STRING(MAX)) PRIMARY KEY (Id);"
	const (
		shape   = "unsupported-spanner-result-shape"
		unnamed = "unnamed-spanner-result-field"
	)
	for _, tc := range []struct {
		name, kind, mode, sql string
		rule, want            string
	}{
		// Top-level STRUCT columns: no alias can make them executable.
		{"named struct", "spanner", "many", "SELECT STRUCT(1 AS x) AS s", shape, "STRUCT result column s"},
		{"struct with unnamed fields", "spanner", "one", "SELECT STRUCT(1, 'a') AS s", shape, "STRUCT result column s"},
		{"unaliased tuple", "spanner", "many", "SELECT (1, 'a')", shape, "STRUCT result column #1"},
		{"struct second column", "spanner", "many", "SELECT Id, STRUCT(S AS v) AS s FROM T", shape, "STRUCT result column s"},
		{"aggregate struct", "spanner", "maybe_one", "SELECT ANY_VALUE(STRUCT(Id AS k)) AS v FROM T", shape, "STRUCT result column v"},
		{"struct from nested value table", "spanner", "many", "SELECT v FROM (SELECT AS VALUE STRUCT(1 AS a) AS v) AS v", shape, "STRUCT result column v"},
		// A bare STRUCT field directly inside an ARRAY<STRUCT> element.
		{"bare struct in array element", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT STRUCT(1 AS a) AS s) AS kids", shape, "STRUCT field kids[].s directly inside"},
		{"unnamed bare struct in array element", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT 1 AS x, STRUCT(2 AS y)) AS kids", shape, "STRUCT field kids[].#2 directly inside"},
		{"bare struct before unnamed element field", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT STRUCT(1 AS a, 2) AS s) AS kids", shape, "STRUCT field kids[].s directly inside"},
		{"bare struct in nested array element", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT ARRAY(SELECT AS STRUCT STRUCT(1 AS a) AS s) AS sub) AS kids", shape, "STRUCT field kids[].sub[].s directly inside"},
		{"bare struct in unnamed array column", "spanner", "many", "SELECT ARRAY(SELECT AS STRUCT STRUCT(1 AS a) AS s)", shape, "STRUCT field #1[].s directly inside"},
		{"typed NULL struct in array element", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT CAST(NULL AS STRUCT<id INT64>) AS child) AS xs", shape, "STRUCT field xs[].child directly inside"},
		{"dotted field name in array element", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT STRUCT(1 AS id) AS `child.with.dot`) AS xs", shape, "STRUCT field xs[].`child.with.dot` directly inside"},
		{"literal ordinal-like field name", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT STRUCT(1 AS id) AS `#1`) AS xs", shape, "STRUCT field xs[].`#1` directly inside"},
		{"anonymous ordinal field", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT STRUCT(1 AS id)) AS xs", shape, "STRUCT field xs[].#1 directly inside"},
		{"first invalid array column", "spanner", "many", "SELECT ARRAY(SELECT AS STRUCT 1 AS x) AS ok, ARRAY(SELECT AS STRUCT STRUCT(1 AS a) AS s) AS bad", shape, "STRUCT field bad[].s directly inside"},
		// Top-level value tables, decided from the final resolved result.
		{"value scalar", "spanner", "many", "SELECT AS VALUE Id FROM T", shape, "SELECT expr AS name"},
		{"value struct", "spanner", "many", "SELECT AS VALUE STRUCT(Id AS k, S AS v) FROM T", shape, "flatten the STRUCT fields"},
		{"as struct", "spanner", "many", "SELECT AS STRUCT Id + 1, S FROM T", shape, "flatten the STRUCT fields"},
		{"parenthesized value", "spanner", "one", "(SELECT AS VALUE Id FROM T)", shape, "top-level value table"},
		{"with value", "spanner", "many", "WITH x AS (SELECT Id FROM T) SELECT AS VALUE Id FROM x", shape, "top-level value table"},
		{"value first set operation", "spanner", "many", "SELECT AS VALUE Id FROM T UNION ALL SELECT Id FROM T", shape, "top-level value table"},
		{"pipe ends in value", "spanner", "many", "SELECT 1 AS n |> SELECT AS VALUE n", shape, "SELECT expr AS name"},
		// Accepted shapes and controls.
		{"value second set operation", "spanner", "many", "SELECT Id FROM T UNION ALL SELECT AS VALUE Id FROM T", "", ""},
		{"pipe starts with value", "spanner", "many", "SELECT AS VALUE 1 |> SELECT 2 AS n", "", ""},
		{"nested value table projection", "spanner", "many", "SELECT v.a FROM (SELECT AS VALUE STRUCT(1 AS a)) AS v", "", ""},
		{"star from as struct", "spanner", "many", "SELECT * FROM (SELECT AS STRUCT 1 AS a, 2 AS b)", "", ""},
		{"array of struct", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT 1 AS x) AS a", "", ""},
		{"nested arrays separated by struct fields", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT 1 AS x, ARRAY(SELECT AS STRUCT 2 AS y) AS sub) AS kids", "", ""},
		{"array element with scalar array", "spanner", "one", "SELECT ARRAY(SELECT AS STRUCT [1, 2] AS xs) AS kids", "", ""},
		// Ordinary unnamed scalars keep the alias diagnostic.
		{"explicit value column alias", "spanner", "many", "SELECT 1 AS `$value_column`", unnamed, "#1"},
		{"unnamed scalar beside struct", "spanner", "many", "SELECT 1, STRUCT(2 AS y) AS s", shape, "STRUCT result column s"},
		// Only generated typed Spanner readers are checked.
		{"BigQuery struct", "bigquery", "many", "SELECT STRUCT(1 AS x) AS s", "", ""},
		{"BigQuery value table", "bigquery", "many", "SELECT AS VALUE 1", "", ""},
		{"BigQuery bare struct in array", "bigquery", "many", "SELECT [STRUCT(STRUCT(1 AS a) AS s)] AS kids", "", ""},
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
  sql: %q
  result:
    struct: R
    cardinality: %s
rules:
  suppressions:
  - scope: query/Q
    rule: %s
    reason: Regression control for decoder errors.
`, tc.kind, ddl, tc.sql, tc.mode, shape))
			var out bytes.Buffer
			err := run([]string{"vet", "--config", config, "--output", "json"}, &out, &bytes.Buffer{})
			var report vetReport
			if e := json.Unmarshal(out.Bytes(), &report); e != nil {
				t.Fatalf("vet output %q: %v (vet error %v)", out.String(), e, err)
			}
			if tc.rule == "" {
				if err != nil {
					t.Fatalf("vet: %v: %s", err, out.String())
				}
			} else {
				if err == nil || len(report.Diagnostics) != 1 {
					t.Fatalf("vet: %v: %s", err, out.String())
				}
				d := report.Diagnostics[0]
				if d.Rule != tc.rule || d.Suppressible || d.Suppressed || d.Severity != "error" || d.Stage != "result_decoding" || d.Name != "Q" || !strings.Contains(d.Message, tc.want) {
					t.Fatalf("unexpected diagnostic: %+v", d)
				}
				if tc.rule == shape && strings.Contains(d.Message, "AS alias") {
					t.Fatalf("shape diagnostic suggests an alias: %s", d.Message)
				}
				// Renaming a STRUCT value still returns a STRUCT column.
				if strings.Contains(d.Message, "flatten") == strings.Contains(d.Message, "SELECT expr AS name") {
					if strings.Contains(d.Message, "value table") {
						t.Fatalf("value-table advice must be exactly one of flatten or rename: %s", d.Message)
					}
				}
			}
			path := filepath.Join(dir, "out.go")
			writeTestFile(t, path, "original")
			err = run([]string{"generate", "--config", config}, &bytes.Buffer{}, &bytes.Buffer{})
			if tc.rule == "" {
				if err != nil {
					t.Fatal(err)
				}
				// The generated file for an accepted shape must stay current.
				if err := run([]string{"check", "--config", config}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
					t.Fatalf("check: %v", err)
				}
				return
			}
			data, e := os.ReadFile(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) || e != nil || string(data) != "original" {
				t.Fatalf("generate: %v, output preserved: %v", err, string(data) == "original")
			}
		})
	}
}

// Iterator-only DML reads keep their raw row iterator; the shape check
// applies only to generated typed readers. The STRUCT column would be
// rejected for a typed reader, so this fails if that guard is removed.
func TestSpannerResultShapeSkipsIteratorReads(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "schema.sql"), "CREATE TABLE T (Id INT64 NOT NULL, S STRING(MAX)) PRIMARY KEY (Id);")
	config := filepath.Join(dir, "queries.yaml")
	writeTestFile(t, config, `version: v1alpha
go:
  package: example
  out: out.go
catalogs:
- name: app
  kind: spanner
  ddl: schema.sql
queries:
- name: Q
  kind: sql
  catalog: app
  sql: "UPDATE T SET S = 'x' WHERE TRUE THEN RETURN STRUCT(Id AS id) AS s"
  result:
    struct: R
    cardinality: row_set
`)
	var out bytes.Buffer
	if err := run([]string{"vet", "--config", config, "--output", "json"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatalf("vet: %v: %s", err, out.String())
	}
	if strings.Contains(out.String(), "unsupported-spanner-result-shape") {
		t.Fatalf("vet reported a shape diagnostic for an iterator read: %s", out.String())
	}
	if err := run([]string{"generate", "--config", config}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
}

// Optional-parameter variants share one row type, but only some may be value
// tables. Inspecting only the first variant would give the alias diagnostic.
func TestSpannerResultShapeChecksEveryVariant(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "queries.yaml")
	writeTestFile(t, config, `version: v1alpha
go:
  package: example
  out: out.go
catalogs:
- name: app
  kind: spanner
queries:
- name: Q
  kind: sql
  catalog: app
  sql: "/*?choice:form*/ SELECT 1 AS `+"`$value_column`"+` /*?end*/"
  params:
  - name: form
    type: STRING
    optional: sql_choice
    default: a_regular
    choices:
      a_regular: "SELECT 1 AS `+"`$value_column`"+`"
      z_value: "SELECT AS VALUE 1"
  result:
    struct: R
`)
	var out bytes.Buffer
	err := run([]string{"vet", "--config", config, "--output", "json"}, &out, &bytes.Buffer{})
	var report vetReport
	if e := json.Unmarshal(out.Bytes(), &report); e != nil {
		t.Fatalf("vet output %q: %v (vet error %v)", out.String(), e, err)
	}
	if err == nil || len(report.Diagnostics) != 1 || report.Diagnostics[0].Rule != "unsupported-spanner-result-shape" {
		t.Fatalf("vet: %v: %s", err, out.String())
	}
}
