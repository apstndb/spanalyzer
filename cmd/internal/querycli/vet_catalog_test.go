package querycli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
)

func catalogVetFile(t *testing.T, targets string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	writeTestFile(t, filepath.Join(dir, "broken.sql"), "CREATE TABLE T (Id INT64")
	writeTestFile(t, filepath.Join(dir, "healthy.sql"), "CREATE TABLE T (Id INT64 NOT NULL) PRIMARY KEY (Id)")
	writeTestFile(t, path, `version: v1alpha
go: {package: db}
catalogs:
- {name: first, kind: spanner, ddl: broken.sql}
- {name: second, kind: spanner, ddl: broken.sql}
- {name: good, kind: spanner, ddl: healthy.sql}
queries:
`+targets)
	return path
}

func TestVetPlanOnlyCatalogFanout(t *testing.T) {
	var queries strings.Builder
	for i := 1; i <= 138; i++ {
		fmt.Fprintf(&queries, "- {name: Read%03d, catalog: first, kind: sql, sql: 'SELECT Id FROM T', result: {struct: Row%03d}}\n", i, i)
	}
	args := []string{"vet", "--config", catalogVetFile(t, queries.String()), "--plan-only"}
	for _, output := range []string{"json", "yaml", "text"} {
		t.Run(output, func(t *testing.T) {
			var out, stderr bytes.Buffer
			if err := run(append(args, "--output", output), &out, &stderr); err == nil {
				t.Fatal("missing failure")
			}
			if output == "text" {
				if msg := stderr.String(); strings.Count(msg, "error: catalog first: planning-error") != 1 || !strings.Contains(msg, "not evaluated (138)") || strings.Count(msg, "broken.sql") != 1 {
					t.Errorf("expected one failure and a count, got %d bytes: %.220s", len(msg), msg)
				}
				return
			}
			var r struct {
				Errors []struct {
					Scope   string   `json:"scope" yaml:"scope"`
					Name    string   `json:"name" yaml:"name"`
					Skipped []string `json:"not_evaluated" yaml:"not_evaluated"`
				} `json:"diagnostics" yaml:"diagnostics"`
			}
			decode := json.Unmarshal
			if output == "yaml" {
				decode = yaml.Unmarshal
			}
			if err := decode(out.Bytes(), &r); err != nil {
				t.Fatal(err)
			}
			if len(r.Errors) != 1 || r.Errors[0].Scope != "catalog" || r.Errors[0].Name != "first" || len(r.Errors[0].Skipped) != 138 || r.Errors[0].Skipped[0] != "query/Read001" || r.Errors[0].Skipped[137] != "query/Read138" {
				t.Fatalf("diagnostics=%d want one shared failure: %.280s", len(r.Errors), out.String())
			}
		})
	}
}

func TestVetPlanOnlyCatalogIsolation(t *testing.T) {
	path := catalogVetFile(t, `- {name: One, catalog: first, kind: sql, sql: SELECT Id FROM T, result: {struct: OneRow}}
- {name: BadSQL, catalog: first, kind: sql, sql: 'SELECT )', result: {struct: BadRow}}
- {name: Two, catalog: second, kind: table, table: T, result: {struct: TwoRow}}
- {name: GoodWarning, catalog: good, kind: sql, sql: SELECT COUNT(*) FROM T, result: {struct: CountRow}}
- {name: GoodFailure, catalog: good, kind: sql, sql: SELECT Missing FROM T, result: {struct: BadResult}}
writes:
- {name: Save, catalog: first, table: T, operation: insert, input: SaveRow, insert: {columns: [Id]}}
`)
	var report vetReport
	var out, stderr bytes.Buffer
	args := []string{"vet", "--config", path, "--output", "json"}
	if err := run(append(args, "--plan-only"), &out, &stderr); err == nil || stderr.Len() != 0 {
		t.Fatalf("error: %v, stderr: %s", err, &stderr)
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range report.Diagnostics {
		got = append(got, d.Scope+"/"+d.Name+"/"+d.Severity)
		if d.Scope == "catalog" && (d.Rule != "planning-error" || d.Suppressible || d.Suppressed || !strings.Contains(d.Message, "broken.sql")) {
			t.Errorf("unexpected diagnostic: %+v", d)
		}
	}
	slices.Sort(got)
	want := []string{"catalog/first/error", "catalog/second/error", "query/BadSQL/error", "query/GoodFailure/error", "query/GoodWarning/warning"}
	if !slices.Equal(got, want) || len(report.Warnings) != 1 || !strings.Contains(out.String(), `"write/Save"`) {
		t.Fatalf("diagnostics: %v, expected %v:\n%s", got, want, &out)
	}
	out.Reset()
	if err := run(args, &out, &stderr); err == nil || strings.Contains(out.String(), "not_evaluated") || !strings.Contains(out.String(), `"name": "One"`) {
		t.Fatalf("plain vet changed: %s", &out)
	}
}

func TestVetPlanOnlyCatalogFailuresAndOriginalPositions(t *testing.T) {
	path := catalogVetFile(t, `- {name: Unplanned, catalog: first, kind: sql, sql: SELECT Id FROM T, result: {struct: U}}
- {name: BadType, catalog: second, kind: sql, sql: SELECT @p FROM T, result: {struct: B}, params: [{name: p, type: 'ARRAY<'}]}
- {name: NoMarker, catalog: first, kind: sql, sql: SELECT @p FROM T, result: {struct: N}, params: [{name: p, type: INT64, optional: omit_when_null}]}
- {name: First, catalog: good, kind: sql, sql: SELECT Id FROM T, result: {struct: Foo}}
- {name: Foo, catalog: good, kind: sql, sql: SELECT Id FROM T, result: {struct: Last}}
`)
	cfg, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Schemas[1].DDL = "missing.sql"
	got := inspectPlanOnly(cfg, filepath.Dir(path))
	if got.cause == nil {
		t.Fatal("expected planning failure")
	}
	d := map[string]string{}
	for _, e := range got.Errors {
		d[e.Scope+"/"+e.Name] = e.Message
	}
	for key, part := range map[string]string{
		"catalog/first":          "broken.sql",
		"catalog/second":         "missing.sql",
		"query/BadType":          "parameter p",
		"query/NoMarker":         "marker",
		"plan/spanner-query-gen": "queries[3] (First) result struct and queries[4] (Foo) function",
	} {
		if !strings.Contains(d[key], part) {
			t.Errorf("want %q for %s, got %+v", part, key, d)
		}
	}
}

func TestVetPlanOnlyCatalogDependency(t *testing.T) {
	path := catalogVetFile(t, `- {name: ViaBinding, catalog: warehouse, kind: sql, sql: SELECT 1 AS Id, result: {struct: Bound}}
- {name: ReadRemote, catalog: warehouse, kind: external_query, binding: conn, inner_sql: SELECT Id FROM T, result: {struct: Remote}}
- {name: Ordinary, catalog: good, kind: sql, sql: SELECT Id FROM T, result: {struct: Other}}
`)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const warehouse = `- name: warehouse
  kind: bigquery
  bindings:
    external_query_connections:
    - {name: conn, id: projects/p/locations/us/connections/example, spanner_catalog: first}
`
	writeTestFile(t, path, strings.Replace(string(data), "queries:\n", warehouse+"queries:\n", 1))
	cfg, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	got := inspectPlanOnly(cfg, filepath.Dir(path))
	if got.cause == nil || len(got.Errors) != 1 || got.Errors[0].Name != "first" || !slices.Equal(got.Errors[0].NotEvaluated, []string{"query/ViaBinding", "query/ReadRemote"}) || got.Plan == nil || len(got.Plan.Queries) != 1 || got.Plan.Queries[0].Name != "Ordinary" {
		t.Fatalf("dependent query failure: %+v, %v", got.Errors, got.cause)
	}

	// YAML always resolves the source from a catalog binding. Internal
	// callers can supply an already resolved inner query independently.
	cfg.Queries = cfg.Queries[1:]
	for i := range cfg.Schemas {
		if cfg.Schemas[i].Name == "warehouse" {
			cfg.Schemas[i].ExternalQueryConnections = nil
		}
	}
	got = inspectPlanOnly(cfg, filepath.Dir(path))
	if got.cause == nil || len(got.Errors) != 1 || got.Errors[0].Name != "first" || !slices.Equal(got.Errors[0].NotEvaluated, []string{"query/ReadRemote"}) {
		t.Fatalf("direct dependency: %+v, %v", got.Errors, got.cause)
	}
}

func TestVetPlanOnlyCatalogExpressionRead(t *testing.T) {
	path := catalogVetFile(t, `- {name: Get, catalog: good, kind: sql, sql: SELECT Id FROM T, result: {struct: U}}
`)
	writeTestFile(t, filepath.Join(filepath.Dir(path), "healthy.sql"), `CREATE TABLE T (Id INT64 NOT NULL, Val STRING(50)) PRIMARY KEY(Id);
CREATE INDEX ByVal ON T((LOWER(Val)));`)
	var out bytes.Buffer
	if err := run([]string{"vet", "--plan-only", "--config", path, "--output", "json"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatalf("expression key blocks SQL read: %v %s", err, &out)
	}
}

func TestVetPlanOnlyCatalogNamedTypes(t *testing.T) {
	path := catalogVetFile(t, `- name: Typed
  catalog: first
  kind: sql
  sql: SELECT @msg AS Info, @states AS History FROM Extended
  params:
    - {name: msg, type: "\u0060examples.shipping.Order\u0060"}
    - {name: states, type: "ARRAY<\u0060examples.user.User.UserType\u0060>"}
  result: {struct: TypedRow}
`)
	cfg, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, dialect := range []string{"spanner", "", "SPANNER"} {
		cfg.Schemas[0].Dialect = dialect
		got := inspectPlanOnly(cfg, filepath.Dir(path))
		if got.cause == nil || len(got.Errors) != 1 || got.Errors[0].Scope != "catalog" || !slices.Equal(got.Errors[0].NotEvaluated, []string{"query/Typed"}) {
			t.Errorf("dialect %q: %+v, %v", dialect, got.Errors, got.cause)
		}
	}
}
