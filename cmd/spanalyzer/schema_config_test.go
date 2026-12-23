package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const mixedDDL = ledgerDDL + `
CREATE TABLE Users (UserId STRING(30) NOT NULL, Age INT64, Note STRING(MAX)) PRIMARY KEY(UserId);
CREATE INDEX ByAge ON Users(Age);
`

type mixedQuery struct {
	Ordinal                     int
	Name, Status, Reason, Error string
	Target                      string   `json:"target_id"`
	Variant                     string   `json:"variant_label"`
	QueryNumber                 int      `json:"query_number"`
	WriteNumber                 int      `json:"write_number"`
	Tables                      []string `json:"scanned_tables"`
	Indexes                     map[string][]string
}
type mixedReport struct {
	Workload struct {
		Complete bool
		Catalog  string
		Counts   map[string]int
		Queries  []mixedQuery
	}
	Tables []struct {
		Name    string
		Design  *struct{ Queries []struct{ Ordinal int } } `json:"index_design"`
		Indexes []struct {
			Name       string
			Candidates []string         `json:"storing_candidates"`
			Queries    map[string][]int `json:"storing_candidate_queries"`
		} `json:"regular_indexes"`
	}
}

func runMixed(t *testing.T, code int, args ...string) mixedReport {
	t.Helper()
	status, out, diag := invoke(mixedDDL, append([]string{"schema", "inspect"}, args...)...)
	var r mixedReport
	if status != code || (code == 0 && diag != "") || json.Unmarshal([]byte(out), &r) != nil || r.Workload.Complete != (code == 0) {
		t.Fatalf("exit %d: %s %s", status, out, diag)
	}
	total := 0
	for _, n := range r.Workload.Counts {
		total += n
	}
	if total == 0 || total != len(r.Workload.Queries) {
		t.Fatalf("missing counts: %+v", r.Workload)
	}
	return r
}

func TestSchemaMixedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mixed.sql")
	const sql = `SELECT Note FROM Users;
SELECT COUNT(Amount) FROM Ledger;
SELECT Amount, Note FROM Ledger JOIN Users ON Age=Bucket;
SELECT 1;`
	if err := os.WriteFile(path, []byte(sql), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--ddl", "-", "--sql-file", path, "--suggest-indexes"}
	r := runMixed(t, 0, args...)
	w := r.Workload
	if len(r.Tables) != 2 || len(w.Queries) != 4 || w.Counts["included"] != 3 || w.Counts["unrelated"] != 1 || w.Queries[3].Status != "unrelated" || w.Queries[3].Reason == "" {
		t.Fatalf("tables or counts: %+v", r)
	}
	if !reflect.DeepEqual(w.Queries[2].Tables, []string{"Ledger", "Users"}) || !reflect.DeepEqual(w.Queries[2].Indexes, map[string][]string{"ByAge": {"Note"}, "LedgerByBucket": {"Amount"}}) {
		t.Errorf("join: %+v", w.Queries[2])
	}
	if !reflect.DeepEqual(r.Tables[0].Indexes[0].Queries["Amount"], []int{3}) || !reflect.DeepEqual(r.Tables[1].Indexes[0].Queries["Note"], []int{1, 3}) || len(r.Tables[1].Design.Queries) != 2 {
		t.Errorf("design: %+v", r.Tables)
	}
	args = append(args, "--table", "Ledger", "--skip-unrelated")
	selected := runMixed(t, 0, args...)
	if selected.Workload.Counts["unrelated"] != 2 || selected.Workload.Queries[0].Reason == "" || len(selected.Workload.Queries[2].Indexes) != 1 || len(selected.Tables) != 1 {
		t.Fatalf("filter: %+v", selected)
	}
	// Invalid statements and unsupported scans must not disappear as unrelated.
	bad := sql + "SELECT Unknown FROM Users;SELECT Note FROM Users@{FORCE_INDEX=Wrong};DELETE FROM Ledger WHERE TRUE;"
	if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
		t.Fatal(err)
	}
	w = runMixed(t, 1, append(args, "--force-index-mode", "respect")...).Workload
	if len(w.Queries) != 7 || w.Counts["failed"] != 3 || w.Counts["unrelated"] != 2 || w.Queries[4].Error == "" || w.Queries[5].Error == "" || w.Queries[6].Error == "" {
		t.Fatalf("failed: %+v", w)
	}
}

func writeMixedConfig(t *testing.T, queries string) string {
	t.Helper()
	dir := t.TempDir()
	cfg := `version: v1alpha
go: {package: example, out: example.go}
catalogs:
- {name: app, kind: spanner, ddl: data.sql}
- {name: other, kind: spanner, ddl: missing.sql}
queries:
- {name: Ignored, catalog: other, kind: sql, sql: SELECT 1 AS Id, result: {struct: Other}}
` + queries
	for file, data := range map[string]string{"querygen.yaml": cfg, "data.sql": mixedDDL} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "querygen.yaml")
}

const mixedQueries = `- name: GetLedger
  catalog: app
  kind: sql
  sql: SELECT Seq FROM Ledger WHERE TRUE /*?optional:id*/ AND Amount=@id /*?end*/
  result: {struct: L}
  params: [{name: id, type: INT64, optional: omit_when_null}]
- name: GetUser
  catalog: app
  kind: sql
  sql: SELECT Note FROM Users WHERE UserId=@id
  result: {struct: U}
  params: [{name: id, type: STRING}]
- name: Filter
  catalog: app
  kind: sql
  sql: SELECT UserId FROM Users WHERE TRUE /*?empty:ids*/ AND Note IN UNNEST(@ids) /*?end*/
  result: {struct: F}
  params: [{name: ids, type: 'ARRAY<STRING>', optional: omit_when_empty}]
- {name: TableRead, catalog: app, kind: table, table: Ledger, result: {struct: R}}
- {name: IndexRead, catalog: app, kind: index, index: ByAge, result: {struct: I}}
- {name: UpdateLedger, catalog: app, kind: sql, sql: UPDATE Ledger SET Amount=0 WHERE TRUE, result: {cardinality: row_count}}
`

func TestSchemaMixedConfig(t *testing.T) {
	path := writeMixedConfig(t, mixedQueries)
	args := []string{"--config", path, "--catalog", "app", "--force-index-mode", "respect"}
	r := runMixed(t, 0, args...)
	w := r.Workload
	if w.Catalog != "app" || len(w.Queries) != 8 || w.Counts["included"] != 7 || w.Counts["excluded"] != 1 || w.Queries[7].Reason != "row_count" {
		t.Fatalf("counts: %+v", w)
	}
	if w.Queries[0].QueryNumber != 2 || w.Queries[0].Variant != "(none)" || !strings.HasPrefix(w.Queries[0].Target, "query/GetLedger/variant/") || w.Queries[1].Target != "query/GetLedger" || w.Queries[1].Variant != "id" || w.Queries[2].QueryNumber != 3 || w.Queries[2].Name != "GetUser" {
		t.Fatalf("identity: %+v", w)
	}
	if !reflect.DeepEqual(r.Tables[0].Indexes[0].Queries["Amount"], []int{2, 6}) || !reflect.DeepEqual(r.Tables[1].Indexes[0].Queries["Note"], []int{3, 5}) {
		t.Errorf("usage: %+v", r)
	}
	selected := runMixed(t, 0, append(args, "--table", "Users", "--skip-unrelated")...)
	if selected.Workload.Counts["unrelated"] != 3 || selected.Workload.Counts["included"] != 4 || selected.Workload.Counts["excluded"] != 1 {
		t.Fatalf("subset: %+v", selected)
	}
}

func TestSchemaMixedParamIsolation(t *testing.T) {
	path := writeMixedConfig(t, mixedQueries+`- {name: Missing, catalog: app, kind: sql, sql: 'SELECT UserId FROM Users WHERE UserId=@age', result: {struct: M}}
- {name: Bad, catalog: app, kind: sql, sql: 'SELECT UserId FROM Users WHERE UserId=@id', params: [{name: id, type: INT64}], result: {struct: B}}
- {name: Good, catalog: app, kind: sql, sql: 'SELECT UserId FROM Users WHERE UserId=@id', params: [{name: id, type: STRING}], result: {struct: G}}
`)
	w := runMixed(t, 1, "--config", path, "--catalog", "app").Workload
	if len(w.Queries) != 11 || w.Counts["failed"] != 2 || w.Queries[8].Error == "" || w.Queries[9].Error == "" || w.Queries[10].Status != "included" {
		t.Fatalf("scope: %+v", w)
	}
}

func TestSchemaMixedFlags(t *testing.T) {
	path := writeMixedConfig(t, mixedQueries)
	pair := []string{"--config", path, "--catalog", "app"}
	for _, extra := range [][]string{{"--ddl", "-"}, {"--sql", "SELECT 1"}, {"--sql-file", "x"}, {"--param", "id=INT64"}, {"--positional-param", "STRING"}, {"--proto-descriptors-file", "x"}, {"--config", path}, {"--skip-unrelated"}} {
		args := append([]string{"schema", "inspect"}, pair...)
		if c, out, diag := invoke("", append(args, extra...)...); c != 2 || out != "" || diag == "" {
			t.Errorf("%s: %d %s %s", extra, c, out, diag)
		}
	}
	for _, bad := range [][]string{{"--config", path}, {"--catalog", "app", "--ddl", "-"}, {"--config", path, "--catalog", "missing"}, {"--config", path, "--catalog", "other"}, {"--ddl", "-", "--table", "Users", "--skip-unrelated"}} {
		if c, out, diag := invoke("", append([]string{"schema", "inspect"}, bad...)...); c == 0 || out != "" || diag == "" {
			t.Errorf("%s: %d %s %s", bad, c, out, diag)
		}
	}
}

func TestSchemaMixedClientWorkload(t *testing.T) {
	// Use the same input as the generated Spanner client. Its DDL imports
	// protocol buffers, and the SELECT reading only a CTE shadows a table.
	path := filepath.Join("..", "..", "internal", "querygen", "testdata", "clients", "spanner", "config.yaml")
	w := runMixed(t, 0, "--config", path, "--catalog", "app").Workload
	if len(w.Queries) != 12 || w.Counts["included"] != 6 || w.Counts["excluded"] != 5 || w.Counts["unrelated"] != 1 {
		t.Fatalf("workload: %+v", w)
	}
	for i, label := range []string{"(none)", "ids", "ids+name", "name"} {
		if q := w.Queries[i]; q.Ordinal != i+1 || q.Name != "Find" || q.Variant != label || q.Status != "included" {
			t.Errorf("variant %d: %+v", i, q)
		}
	}
	if q := w.Queries[6]; q.Name != "ReadShadow" || q.Status != "unrelated" || len(q.Tables) != 0 {
		t.Errorf("CTE shadow: %+v", q)
	}
	for i, q := range w.Queries[7:] {
		if q.WriteNumber != i+1 || q.QueryNumber != 0 || q.Target != "write/"+q.Name || q.Status != "excluded" || q.Reason != "write" {
			t.Errorf("write %d: %+v", i, q)
		}
	}
}

func TestSchemaMixedUnexpandedMarkerAndCase(t *testing.T) {
	path := writeMixedConfig(t, `- name: Broken
  catalog: app
  kind: sql
  sql: SELECT Seq FROM Ledger WHERE TRUE /*?optional:id*/ AND Amount=@id /*?end*/
  result: {struct: BrokenRow}
  params: [{name: id, type: INT64}]
- {name: Valid, catalog: app, kind: sql, sql: SELECT note FROM users, result: {struct: ValidRow}}
`)
	w := runMixed(t, 1, "--config", path, "--catalog", "app").Workload
	if len(w.Queries) != 2 || w.Counts["failed"] != 1 || w.Queries[0].Error == "" || !reflect.DeepEqual(w.Queries[1].Tables, []string{"Users"}) || !reflect.DeepEqual(w.Queries[1].Indexes["ByAge"], []string{"Note"}) {
		t.Fatalf("workload: %+v", w)
	}
}

func TestSchemaMixedUnknownDeclarationCatalog(t *testing.T) {
	for _, extra := range []string{
		`- {name: Mistyped, catalog: typo, kind: sql, sql: SELECT Seq FROM Ledger, result: {struct: MistypedRow}}
`,
		`writes:
- {name: Mistyped, catalog: typo, table: Ledger, operation: insert, input: Added, insert: {columns: [Seq]}}
`,
	} {
		path := writeMixedConfig(t, mixedQueries+extra)
		c, out, diag := invoke("", "schema", "inspect", "--config", path, "--catalog", "app")
		var msg struct{ Error string }
		if c == 0 || out != "" || json.Unmarshal([]byte(diag), &msg) != nil || !strings.Contains(msg.Error, `unknown catalog "typo"`) || !strings.Contains(msg.Error, "Mistyped") {
			t.Errorf("mistyped catalog: exit %d, stdout length %d, stderr %s", c, len(out), diag)
		}
	}
}

func TestSchemaMixedExternalRead(t *testing.T) {
	const binding = `
version: v1alpha
go: {package: example}
catalogs:
- {name: app, kind: spanner, ddl: data.sql}
- {name: other, kind: spanner, ddl: unread.sql}
- name: warehouse
  kind: bigquery
  bindings:
    external_query_connections:
    - {name: skip, id: example-project.us.skip, spanner_catalog: other}
    - {name: read, id: example-project.us.read, spanner_catalog: app}
queries:
- {name: Skip, catalog: warehouse, kind: external_query, binding: skip, inner_sql: SELECT Id FROM Other, result: {struct: Other}}
- {name: Federated, catalog: warehouse, kind: external_query, binding: read, inner_sql: SELECT Seq FROM Ledger, result: {struct: Row}}
`
	dir := t.TempDir()
	path := filepath.Join(dir, "querygen.yaml")
	if err := os.WriteFile(filepath.Join(dir, "data.sql"), []byte(mixedDDL), 0600); err != nil {
		t.Fatal(err)
	}
	config := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	config(binding)
	w := runMixed(t, 0, "--config", path, "--catalog", "app").Workload
	if w.Counts["excluded"] != 1 || len(w.Queries) != 1 {
		t.Fatalf("federated read missing: %+v", w)
	}
	r := w.Queries[0]
	if r.Status != "excluded" || r.Reason != "external_query" || r.QueryNumber != 2 || r.Ordinal != 1 || r.Target != "query/Federated#inner" || r.Indexes == nil || len(r.Indexes) != 0 {
		t.Fatalf("federated target: %+v", r)
	}
	for _, invalid := range []string{"typo", "warehouse"} {
		config(strings.Replace(binding, "spanner_catalog: app", "spanner_catalog: "+invalid, 1))
		c, out, diag := invoke("", "schema", "inspect", "--config", path, "--catalog", "app")
		if c == 0 || out != "" || !strings.Contains(diag, "Federated") || !strings.Contains(diag, invalid) {
			t.Errorf("invalid source %q: exit %d, stdout length %d, stderr %s", invalid, c, len(out), diag)
		}
	}
}

func TestSchemaMixedRowCountChecksShape(t *testing.T) {
	path := writeMixedConfig(t, `- name: InvalidUpdate
  catalog: app
  kind: sql
  sql: UPDATE Ledger SET Amount=0 WHERE TRUE /*?empty:ids*/ AND Seq IN UNNEST(@ids) /*?end*/
  params: [{name: ids, type: 'ARRAY<INT64>', optional: omit_when_empty}]
  result: {cardinality: row_count}
- {name: NoRead, catalog: app, kind: sql, sql: UPDATE Ledger SET Amount=0 WHERE TRUE, result: {cardinality: row_count}}
`)
	w := runMixed(t, 1, "--config", path, "--catalog", "app").Workload
	if w.Counts["failed"] != 1 || w.Counts["excluded"] != 1 || len(w.Queries) != 2 || !strings.Contains(w.Queries[0].Error, "row_count") || w.Queries[1].Reason != "row_count" {
		t.Fatalf("row_count: %+v", w)
	}
}
