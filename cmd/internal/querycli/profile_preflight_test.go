package querycli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfilePreflight(t *testing.T) {
	const table = "CREATE TABLE T (Id INT64 NOT NULL, Seq INT64, S STRING(2), C TIMESTAMP OPTIONS (allow_commit_timestamp=true)) PRIMARY KEY (Id, Seq DESC)"
	const index = "CREATE INDEX Ix ON T(S) STORING (sEq)"
	const deps = "ALTER TABLE T ADD COLUMN X INT64 AS (UNIX_MICROS(c)) STORED"
	dir := t.TempDir()
	path := func(name, text string) string { p := filepath.Join(dir, name); writeTestFile(t, p, text); return p }
	ddl := path("test.sql", table+"; "+index+";")
	var out, diag bytes.Buffer
	call := func(want int, part string, args ...string) {
		t.Helper()
		out.Reset()
		diag.Reset()
		got := PreflightProfile(args, &out, &diag)
		if got != want || !strings.Contains(out.String()+diag.String(), part) || (want != 0 && out.Len() != 0) || strings.Contains(out.String()+diag.String(), "private") {
			t.Fatalf("%v code=%d stdout=%q stderr=%q", args, got, out.String(), diag.String())
		}
	}
	call(0, "--ddl", "--help")
	call(2, "--fixture")
	call(2, "--fixture", "--fixture", "bad", "--ddl", ddl)
	call(1, "primary key column sEq", "--ddl", ddl)
	call(1, "allow_commit_timestamp", "--ddl", path("alter.sql", table+"; "+deps))
	call(1, "allow_commit_timestamp", "--ddl", path("generated.sql", "CREATE TABLE Test (Id INT64, Atm TIMESTAMP OPTIONS (allow_commit_timestamp=true), Num INT64 AS (UNIX_MICROS(Atm)) STORED) PRIMARY KEY(Id)"))
	call(0, `"schema_available":true`, "--ddl", path("other.sql", table+"; ALTER TABLE T ADD COLUMN X BOOL AS (C IS NULL);"))
	call(0, `"schema_available":true`, "--ddl", path("function.sql", "CREATE TABLE T (Id INT64, UNIX_MICROS TIMESTAMP OPTIONS (allow_commit_timestamp=true), Atm TIMESTAMP, Num INT64 AS (UNIX_MICROS(Atm)) STORED) PRIMARY KEY(Id)"))
	call(0, `"schema_available":false`, "--ddl", path("unresolved.sql", index))
	call(0, `"schema_available":true`, "--ddl", path("drop.sql", "CREATE TABLE T(Id INT64,C TIMESTAMP,X INT64 AS (UNIX_MICROS(C)) STORED) PRIMARY KEY(Id); ALTER TABLE T DROP COLUMN X; ALTER TABLE T ALTER COLUMN C SET OPTIONS (allow_commit_timestamp=true)"))
	call(0, `"schema_available":true`, "--ddl", path("skip.sql", table+"; ALTER TABLE T ADD COLUMN IF NOT EXISTS Seq INT64 AS (UNIX_MICROS(C)) STORED"))
	call(0, `"schema_available":true`, "--ddl", path("part.sql", "CREATE TABLE T(Id INT64,Day TIMESTAMP OPTIONS (allow_commit_timestamp=true),Other TIMESTAMP,X TIMESTAMP AS (TIMESTAMP_TRUNC(Other,DAY)) STORED) PRIMARY KEY(Id)"))
	call(1, "allow_commit_timestamp", "--ddl", path("part-bad.sql", table+"; ALTER TABLE T ADD COLUMN X TIMESTAMP AS (TIMESTAMP_TRUNC(C,DAY)) STORED"))
	call(1, "cannot read preflight input file", "--fixture", filepath.Join(dir, "absent"))
	call(1, "expected v1alpha1", "--fixture", path("invalid.json", `{"version":"private"}`))
	call(1, "cannot read or parse", "--ddl", path("bad.sql", "SELECT 'private'"))
	fixture := func(name string, ddl []string, groups ...[]string) string {
		t.Helper()
		b, err := json.Marshal(map[string]any{"version": "v1alpha1", "ddl": ddl, "seed_commits": groups, "seed_check": map[string]string{"sql": "SELECT COUNT(*) FROM T"}})
		if err != nil {
			t.Fatal(err)
		}
		return path(name, string(b))
	}
	const ok = "INSERT INTO T (S,Id,Seq) VALUES ('日本',1,1), ('\\u6587a',2,1), (NULL,3,1), (DEFAULT,4,1)"
	good := fixture("good.json", []string{table}, []string{ok}, []string{"UPDATE T SET S = ('é') WHERE Id = 2", "UPDATE T SET S = CONCAT('x','y') WHERE Id = 1"})
	if _, err := readProfileFixture(good, false); err != nil {
		t.Fatal(err)
	}
	call(0, `"bounded_string_literals":3`, "--fixture", good)
	if !strings.Contains(out.String(), `"seed_statements":3`) {
		t.Fatal(out.String())
	}
	call(1, "row 2", "--fixture", fixture("bad.json", []string{table}, []string{"INSERT T (Id, Seq, s) VALUES (1, 1, 'ok'),(2, 2, 'private')"}))
	call(0, "seed commit 2 statement 1 if applied", "--fixture", fixture("update.json", []string{table}, []string{ok}, []string{"UPDATE t SET s=('private') WHERE TRUE"}))
	call(0, "statement 2 if applied", "--fixture", fixture("ignored.json", []string{table}, []string{ok, "INSERT OR IGNORE INTO T (Id,Seq,S) VALUES (1,1,'private')"}))
	call(0, "statement 1 if applied", "--fixture", fixture("miss.json", []string{table}, []string{"UPDATE T SET S='private' WHERE FALSE"}))
	call(1, "STORING", "--fixture", fixture("index.json", []string{table, index}, []string{ok}))
	base := path("base.sql", table)
	narrow := path("narrow.sql", strings.Replace(table, "STRING(2)", "STRING(1)", 1))
	paired := fixture("pair.json", []string{}, []string{ok})
	t.Setenv("SPANNER_EMULATOR_HOST", "")
	_, err := prepareProfileSchemaPair(profileSchemaPairOptions{FixturePath: paired, BaselineDDL: base, CandidateDDL: narrow})
	if err == nil || !strings.Contains(err.Error(), "--candidate-ddl") || !strings.Contains(err.Error(), "STRING(1)") {
		t.Fatalf("candidate preflight = %v", err)
	}
	f, err := readProfileFixture(good, false)
	if err != nil {
		t.Fatal(err)
	}
	f.Analyze = true
	plan := profilePhasePlan{steps: []profileSchemaDDL{{}, {statements: []string{"CREATE INDEX It ON T(Seq)"}}, {statements: []string{"ALTER INDEX It ADD STORED COLUMN Id"}}}}
	if err := plan.validate(f, nil); err == nil || !strings.Contains(err.Error(), "phase 2") || !strings.Contains(err.Error(), "primary key") {
		t.Fatalf("phase DDL = %v", err)
	}
}
