package querycli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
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
	call(1, "cannot read preflight input file", "--fixture", filepath.Join(dir, "absent"), "--ddl", ddl)
	call(1, "primary key column sEq", "--ddl", ddl)
	call(1, "allow_commit_timestamp", "--ddl", path("alter.sql", table+"; "+deps))
	call(1, "allow_commit_timestamp", "--ddl", path("generated.sql", "CREATE TABLE Test (Id INT64, Atm TIMESTAMP OPTIONS (allow_commit_timestamp=true), Num INT64 AS (UNIX_MICROS(Atm)) STORED) PRIMARY KEY(Id)"))
	call(0, `"schema_available":true`, "--ddl", path("other.sql", table+"; ALTER TABLE T ADD COLUMN X BOOL AS (C IS NULL);"))
	call(0, `"schema_available":true`, "--ddl", path("function.sql", "CREATE TABLE T (Id INT64, UNIX_MICROS TIMESTAMP OPTIONS (allow_commit_timestamp=true), Atm TIMESTAMP, Num INT64 AS (UNIX_MICROS(Atm)) STORED) PRIMARY KEY(Id)"))
	call(0, `"schema_available":false`, "--ddl", path("unresolved.sql", index))
	if !strings.Contains(out.String(), "schema-dependent checks skipped") {
		t.Fatal(out.String())
	}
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

func TestPhaseInputDiagnostics(t *testing.T) {
	dir := t.TempDir()
	live := func(path string) error {
		return runProfileCompare("profile compare", []string{"--capture", "pairs.json", "--fixture", "fixture.json", "--phase-ddl", ":analyze", "--phase-ddl", path}, io.Discard, io.Discard)
	}
	path := filepath.Join(dir, "private.sql")
	if err := live(path); !errors.Is(err, os.ErrNotExist) || strings.Count(err.Error(), "--phase-ddl") != 1 || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "phase 2") {
		t.Fatalf("live read error lost its path, phase or cause: %v", err)
	}
	writeTestFile(t, path, "INSERT T (Id) VALUES (1)")
	if err := live(path); err == nil || !strings.Contains(err.Error(), "seed_commits") || !strings.Contains(err.Error(), "phase 2") {
		t.Fatalf("live DML error lost its phase or seed guidance: %v", err)
	}
	inline := filepath.Join(dir, "inline.json")
	writeTestFile(t, inline, `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY(Id)"]}`)
	if _, err := readProfileFixture(inline, true); err == nil || !strings.Contains(err.Error(), "--baseline-ddl and --candidate-ddl") || strings.Contains(preflightDiagnostic(err, ""), "--baseline-ddl") {
		t.Fatalf("missing or ambiguous live flags: %v", err)
	}
}

func TestComposedProfilePreflight(t *testing.T) {
	const table = "CREATE TABLE T(Id INT64, S STRING(2), C TIMESTAMP OPTIONS (allow_commit_timestamp=true)) PRIMARY KEY(Id)"
	const seed = `"seed_commits":[["INSERT INTO T (Id,S) VALUES (1,'日本')"],["UPDATE T SET S='private' WHERE FALSE"]]`
	dir := t.TempDir()
	path := func(name, text string) string {
		p := filepath.Join(dir, name)
		writeTestFile(t, p, text)
		return p
	}
	base := path("base.sql", table)
	external := path("external.json", `{"version":"v1alpha1",`+seed+`}`)
	inline := path("inline.json", `{"version":"v1alpha1","ddl":["`+table+`"],`+seed+`}`)
	add := path("add.sql", "ALTER TABLE T ADD COLUMN N INT64; CREATE INDEX Ix ON T(N DESC)")
	store := path("store.sql", "ALTER INDEX Ix ADD STORED COLUMN S")
	for _, tc := range []struct {
		args                          []string
		ddl, seeds, checked, warnings int
	}{
		{[]string{"--fixture", external, "--ddl", base}, 1, 2, 2, 1},
		{[]string{"--ddl=" + base, "-fixture=" + external, "-phase-ddl=" + add, "--phase-ddl", ":analyze", "--phase-ddl", store}, 4, 2, 2, 1},
		{[]string{"--fixture", inline, "--phase-ddl", add, "--phase-ddl", store}, 4, 2, 2, 1},
		{[]string{"--ddl", base, "--phase-ddl", add, "--phase-ddl", store}, 4, 0, 0, 0},
		{[]string{"--ddl", base, "--phase-ddl", path("expr.sql", "CREATE INDEX LowerS ON T((LOWER(S))) STORING (S)")}, 2, 0, 0, 0},
		{[]string{"--ddl", path("synonym.sql", "CREATE SCHEMA app; CREATE TABLE app.Tab(Id INT64, S STRING(2), SYNONYM (Old)) PRIMARY KEY(Id)"), "--fixture", path("alias.json", `{"version":"v1alpha1","ddl":[],"seed":["INSERT INTO app.old(Id,S) VALUES (1,'ok')"]}`)}, 2, 1, 1, 0},
	} {
		var out, diag bytes.Buffer
		code := PreflightProfile(tc.args, &out, &diag)
		var receipt profilePreflight
		if code != 0 || diag.Len() != 0 || strings.Contains(out.String(), "private") || json.Unmarshal(out.Bytes(), &receipt) != nil ||
			!receipt.SchemaAvailable || receipt.Version != "v1alpha1" || receipt.DDL != tc.ddl || receipt.Seed != tc.seeds || receipt.CheckedStrings != tc.checked || len(receipt.Warnings) != tc.warnings {
			t.Errorf("%v: code=%d stdout=%q stderr=%q", tc.args, code, out.String(), diag.String())
		}
	}
	fail := func(want int, part string, args ...string) {
		t.Helper()
		var out, diag bytes.Buffer
		code := PreflightProfile(args, &out, &diag)
		if code != want || out.Len() != 0 || !strings.Contains(diag.String(), part) || strings.Contains(diag.String(), "private") || strings.Contains(diag.String(), dir) {
			t.Errorf("%v: code=%d stdout=%q stderr=%q", args, code, out.String(), diag.String())
		}
	}
	fail(2, "--fixture", "--phase-ddl", add)
	fail(2, "--phase-ddl", "--ddl", base, "--phase-ddl= ")
	fail(2, "invalid or repeated option", "--ddl", base, "-ddl=private")
	fail(2, "--fixture", "--fixture", inline, "--fixture=private")
	fail(2, "--ddl", "--fixture", inline, "--ddl=")
	fail(1, "ambiguous", "--fixture", inline, "--ddl", base)
	fail(1, "inline ddl", "--fixture", external, "--phase-ddl", add)
	fail(1, "cannot read or parse", "--fixture", external, "--ddl", path("bad.sql", "SELECT 'private'"))
	fail(1, "exceeds STRING(2)", "--fixture", path("long.json", `{"version":"v1alpha1","seed":["INSERT T (Id,S) VALUES (1,'private')"]}`), "--ddl", base, "--phase-ddl", add)
	for _, input := range []string{`"seed":null`, `"seed":[],"seed_commits":[]`, `"seed_commits":[[]]`, `"seed":["SELECT 'private'"]`, `"seed":["INSERT T(Id) VALUES (@private)"]`} {
		fail(1, "invalid PROFILE fixture", "--fixture", path("invalid.json", `{"version":"v1alpha1",`+input+`}`), "--ddl", base)
	}
	for _, dml := range []string{"DELETE FROM Missing WHERE TRUE", "UPDATE Missing SET S='private' WHERE TRUE", "INSERT Missing (Id) SELECT 1"} {
		fail(1, "unknown table", "--fixture", path("missing.json", `{"version":"v1alpha1","seed":["`+dml+`"]}`), "--ddl", base)
	}
	for _, dml := range []string{"INSERT T(Id,N) VALUES(1,1)", "UPDATE T SET N=1 WHERE TRUE"} {
		fail(1, "column", "--fixture", path("later.json", `{"version":"v1alpha1","seed":["`+dml+`"]}`), "--ddl", base, "--phase-ddl", add)
	}
	fail(1, "row 1", "--fixture", path("width.json", `{"version":"v1alpha1","seed":["INSERT T(Id,S) VALUES(1)"]}`), "--ddl", base)
	fail(1, "phase 1", "--ddl", base, "--phase-ddl", store, "--phase-ddl", add)
	fail(1, "phase 2", "--ddl", base, "--phase-ddl", ":analyze", "--phase-ddl", filepath.Join(dir, "private.sql"))
	fail(1, "phase 2", "--ddl", base, "--phase-ddl", add, "--phase-ddl", path("invalid.sql", "SELECT 'private'"))
	fail(1, "phase 1 statement 2", "--ddl", base, "--phase-ddl", path("drop.sql", "CREATE INDEX Ix ON T(S); DROP TABLE T"))
	fail(1, "phase 1 statement 1", "--ddl", base, "--phase-ddl", path("guard.sql", "CREATE INDEX IF NOT EXISTS Ix ON T(S)"))
	fail(1, "phase 1 statement 1", "--ddl", base, "--phase-ddl", path("pk.sql", "ALTER TABLE T ADD COLUMN N INT64 PRIMARY KEY"))
	fail(1, "phase 1 statement 1", "--ddl", base, "--phase-ddl", path("order.sql", "CREATE INDEX Ix ON T(N); ALTER TABLE T ADD COLUMN N INT64"))
	fail(1, "index key column", "--ddl", path("key.sql", table+"; CREATE INDEX ByS ON T(S) STORING (s)"))
	fail(1, "allow_commit_timestamp", "--ddl", base, "--phase-ddl", path("generated.sql", "ALTER TABLE T ADD COLUMN X INT64 AS (UNIX_MICROS(C)) STORED"))

	// Compare must reject the same cumulative violations before a runtime
	// is selected, including after an analysis-only phase.
	work := path("work.json", `{"version":"v1alpha1","pairs":[{"case_id":"read","baseline_sql":"SELECT Id FROM T","candidate_sql":"SELECT Id FROM T","bindings":{}}]}`)
	live := path("live.json", `{"version":"v1alpha1","ddl":["`+table+`"],"seed":[],"analyze":true,"seed_check":{"sql":"SELECT Id FROM T"}}`)
	for _, tc := range []struct{ sql, want string }{
		{"CREATE INDEX Bad ON UnknownTable(S)", "base table"},
		{"CREATE INDEX Bad ON T(S) STORING (s)", "index key column"},
		{"ALTER INDEX Ix ADD STORED COLUMN n", "index key column"},
		{"ALTER INDEX Ix ADD STORED COLUMN iD", "primary key column"},
	} {
		last := path("last.sql", tc.sql)
		fail(1, "phase 3 statement 1", "--fixture", inline, "--phase-ddl", add, "--phase-ddl", ":analyze", "--phase-ddl", last)
		plan, err := (profilePhaseFlags{paths: []string{add, ":analyze", last}}).readPlan()
		if err != nil {
			t.Fatal(err)
		}
		_, err = prepareSeededProfiles(profileSeededOptions{FixturePath: live, WorkloadPath: work, Phases: plan})
		if err == nil || !strings.Contains(err.Error(), "phase 3 statement 1") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("compare accepted %s or failed for the wrong reason: %v", tc.sql, err)
		}
	}
}
