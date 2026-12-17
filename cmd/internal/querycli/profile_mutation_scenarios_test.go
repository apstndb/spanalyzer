package querycli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/internal/profilecheck"
)

func profileTestSchemaDDL(t *testing.T, ddl string) profileSchemaDDL {
	t.Helper()
	path := filepath.Join(t.TempDir(), "schema.sql")
	writeTestFile(t, path, ddl)
	out, err := readProfileSchemaDDL("--test-ddl", path)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

const profileScenarioBaseDDL = `CREATE TABLE Parent (Id INT64 NOT NULL, Name STRING(MAX)) PRIMARY KEY (Id);
CREATE TABLE Child (Id INT64 NOT NULL, Seq INT64 NOT NULL, Note STRING(MAX)) PRIMARY KEY (Id, Seq), INTERLEAVE IN PARENT Parent ON DELETE CASCADE`

func TestProfileMutationScenarioPreparation(t *testing.T) {
	base := profileTestSchemaDDL(t, profileScenarioBaseDDL)
	indexed := profileTestSchemaDDL(t, profileScenarioBaseDDL+";\nCREATE INDEX ChildByNote ON Child(Note) STORING (Seq)")
	write := func(body string) profileMutationWorkload {
		t.Helper()
		path := filepath.Join(t.TempDir(), "scenarios.json")
		writeTestFile(t, path, body)
		w, err := readProfileMutationWorkload(path)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	workload := write(`{"version":"v1alpha1","scenarios":[
		{"case_id":"insert-two","mutations":[{"op":"insert","table":"child","columns":["Id","Seq","Note"],"values":[["1","1","a"],["1","2",null]]}]},
		{"case_id":"cascade","mutations":[{"op":"delete","table":"Parent","key_set":{"keys":[["1"]]}}]},
		{"case_id":"range","mutations":[{"op":"delete","table":"Child","key_set":{"ranges":[{"start_closed":["1"],"end_open":["1","5"]}]}}]},
		{"case_id":"all","mutations":[{"op":"delete","table":"Child","key_set":{"all":true}}]},
		{"case_id":"unbounded","mutations":[{"op":"delete","table":"Child","key_set":{"ranges":[{"start_closed":[],"end_closed":["1"]}]}}]}
	]}`)
	scenarios, err := prepareProfileMutationScenarios(workload, [2]profileSchemaDDL{base, indexed})
	if err != nil {
		t.Fatal(err)
	}
	if len(scenarios) != 5 || len(scenarios[0].mutations[0]) != 2 || len(scenarios[0].mutations[1]) != 2 || scenarios[0].count != 1 ||
		len(scenarios[1].mutations[0]) != 1 || !profilecheck.IsDigest(scenarios[0].digest) || scenarios[0].digest == scenarios[1].digest {
		t.Fatalf("scenarios %+v", scenarios)
	}

	for _, tc := range []struct{ name, body, candidate, want string }{
		{"unknown table", `{"op":"insert","table":"Missing","columns":["Id"],"values":[["1"]]}`, profileScenarioBaseDDL, `unknown table "Missing"`},
		{"unknown column", `{"op":"update","table":"Parent","columns":["Id","Nope"],"values":[["1","x"]]}`, profileScenarioBaseDDL, "unknown column Parent.Nope"},
		{"wrong value type", `{"op":"insert","table":"Parent","columns":["Id"],"values":[[1]]}`, profileScenarioBaseDDL, "is not a valid INT64"},
		{"short row", `{"op":"insert","table":"Parent","columns":["Id","Name"],"values":[["1"]]}`, profileScenarioBaseDDL, "has 1 values for 2 columns"},
		{"partial key", `{"op":"delete","table":"Child","key_set":{"keys":[["1"]]}}`, profileScenarioBaseDDL, "has 1 values for 2 columns"},
		{"ambiguous range", `{"op":"delete","table":"Child","key_set":{"ranges":[{"start_closed":["1"],"start_open":["1"],"end_open":["2"]}]}}`, profileScenarioBaseDDL, "exactly one of start_closed"},
		{"all with keys", `{"op":"delete","table":"Parent","key_set":{"all":true,"keys":[["1"]]}}`, profileScenarioBaseDDL, "all excludes keys"},
		{"empty key set", `{"op":"delete","table":"Parent","key_set":{}}`, profileScenarioBaseDDL, "requires keys, ranges or all"},
		{"write with key set", `{"op":"insert","table":"Parent","columns":["Id"],"values":[["1"]],"key_set":{"all":true}}`, profileScenarioBaseDDL, "takes no key_set"},
		{"unknown op", `{"op":"upsert","table":"Parent","columns":["Id"],"values":[["1"]]}`, profileScenarioBaseDDL, `unsupported op "upsert"`},
		// One REST string must not mean INT64 on one side and STRING on the other.
		{"schema type change", `{"op":"insert","table":"Parent","columns":["Id","Name"],"values":[["1","2"]]}`,
			"CREATE TABLE Parent (Id INT64 NOT NULL, Name INT64) PRIMARY KEY (Id)", "different tables, columns or types on the two schemas"},
		// The same REST prefix selects other rows once the key order changes.
		{"key direction change", `{"op":"delete","table":"Child","key_set":{"ranges":[{"start_closed":["1"],"end_open":["2"]}]}}`,
			strings.Replace(profileScenarioBaseDDL, "PRIMARY KEY (Id, Seq)", "PRIMARY KEY (Id, Seq DESC)", 1), "different tables, columns or types on the two schemas"},
		{"null range bound", `{"op":"delete","table":"Child","key_set":{"ranges":[{"start_closed":null,"end_open":["2"]}]}}`, profileScenarioBaseDDL, "use [] for an unbounded range prefix"},
		{"null key", `{"op":"delete","table":"Parent","key_set":{"keys":[null]}}`, profileScenarioBaseDDL, "use [] for an unbounded range prefix"},
		{"missing on candidate", `{"op":"insert","table":"Child","columns":["Id","Seq"],"values":[["1","1"]]}`,
			"CREATE TABLE Parent (Id INT64 NOT NULL, Name STRING(MAX)) PRIMARY KEY (Id)", `on candidate: unknown table "Child"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := write(`{"version":"v1alpha1","scenarios":[{"case_id":"c","mutations":[` + tc.body + `]}]}`)
			_, err := prepareProfileMutationScenarios(w, [2]profileSchemaDDL{base, profileTestSchemaDDL(t, tc.candidate)})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestProfileMutationWorkloadRejections(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"version", `{"version":"v1","scenarios":[]}`, "version v1alpha1"},
		{"no mutations", `{"version":"v1alpha1","scenarios":[{"case_id":"c","mutations":[]}]}`, "at least one mutation"},
		{"duplicate case", `{"version":"v1alpha1","scenarios":[{"case_id":"c","mutations":[{"op":"delete","table":"T","key_set":{"all":true}}]},{"case_id":"c","mutations":[{"op":"delete","table":"T","key_set":{"all":true}}]}]}`, `duplicate case_id "c"`},
		{"unknown field", `{"version":"v1alpha1","scenarios":[{"case_id":"c","mutations":[{"op":"delete","table":"T","keys":[]}]}]}`, "unknown field"},
		{"duplicate field", `{"version":"v1alpha1","version":"v1alpha1","scenarios":[]}`, "duplicate field"},
		{"duplicate op", `{"version":"v1alpha1","scenarios":[{"case_id":"c","mutations":[{"op":"insert","op":"delete","table":"T","key_set":{"all":true}}]}]}`, `duplicate field "op"`},
		{"case-folded bound", `{"version":"v1alpha1","scenarios":[{"case_id":"c","mutations":[{"op":"delete","table":"T","key_set":{"ranges":[{"start_closed":["1"],"Start_Closed":["2"],"end_open":["3"]}]}}]}]}`, `duplicate field "Start_Closed"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.json")
			writeTestFile(t, path, tc.body)
			if _, err := readProfileMutationWorkload(path); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestProfileMutationScenarioFlags(t *testing.T) {
	dir := t.TempDir()
	scenarios := filepath.Join(dir, "scenarios.json")
	writeTestFile(t, scenarios, `{"version":"v1alpha1","scenarios":[{"case_id":"c","mutations":[{"op":"insert","table":"Missing","columns":["Id"],"values":[["1"]]}]}]}`)
	valid := filepath.Join(dir, "valid.json")
	writeTestFile(t, valid, `{"version":"v1alpha1","scenarios":[{"case_id":"c","mutations":[{"op":"insert","table":"Parent","columns":["Id"],"values":[["1"]]}]}]}`)
	fixture := filepath.Join(dir, "fixture.json")
	writeTestFile(t, fixture, `{"version":"v1alpha1","seed":[],"seed_check":{"sql":"SELECT 1"}}`)
	base := filepath.Join(dir, "base.sql")
	writeTestFile(t, base, profileScenarioBaseDDL)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"without schema pair", []string{"--fixture", fixture, "--mutation-scenarios", scenarios}, "--mutation-scenarios requires --fixture, --baseline-ddl and --candidate-ddl"},
		{"without fixture", []string{"--mutation-scenarios", scenarios, "--baseline-ddl", base, "--candidate-ddl", base}, "--mutation-scenarios requires --fixture"},
		// Scenarios alone are a workload, and they are resolved before any
		// runtime starts.
		{"scenarios only resolve first", []string{"--fixture", fixture, "--mutation-scenarios", scenarios, "--baseline-ddl", base, "--candidate-ddl", base}, `unknown table "Missing"`},
		{"scenarios and measure without dml", []string{"--fixture", fixture, "--mutation-scenarios", valid, "--baseline-ddl", base, "--candidate-ddl", base, "--measure-commit-stats"}, "at least one INSERT, UPDATE or DELETE pair"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SPANNER_EMULATOR_HOST", "")
			err := run(append([]string{"profile-compare"}, tc.args...), &bytes.Buffer{}, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
