package querycli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/internal/querygen"
)

// profileConfigFixture extends the plan-compare fixture with an optional
// predicate, an insert write and a delete write.
func profileConfigFixture(t *testing.T) (dir, config string) {
	t.Helper()
	dir = t.TempDir()
	writeTestFile(t, filepath.Join(dir, "base.sql"), planCompareBaseDDL)
	writeTestFile(t, filepath.Join(dir, "indexed.sql"), planCompareBaseDDL+"\nCREATE INDEX SamplesBySeq ON Samples(Seq);")
	writeTestFile(t, filepath.Join(dir, "other.sql"), "CREATE TABLE Others (Id INT64 NOT NULL) PRIMARY KEY (Id);")
	config = filepath.Join(dir, "querygen.yaml")
	writeTestFile(t, config, `version: v1alpha
go:
  package: demo
emit:
  spanner:
    dml: true
catalogs:
- name: app
  kind: spanner
  ddl: base.sql
- name: other
  kind: spanner
  ddl: other.sql
queries:
- name: Payload
  catalog: app
  kind: sql
  sql: SELECT Payload FROM Samples WHERE Seq = @seq
  params:
  - name: seq
    type: INT64
  result:
    struct: PayloadRow
- name: Filtered
  catalog: app
  kind: sql
  sql: SELECT Id FROM Samples WHERE Seq > @min /*?optional:payload*/ AND Payload = @payload /*?end*/
  params:
  - name: min
    type: INT64
  - name: payload
    type: STRING
    optional: omit_when_null
  result:
    struct: FilteredRow
- name: OtherIds
  catalog: other
  kind: sql
  sql: SELECT Id FROM Others
  result:
    struct: OtherRow
writes:
- name: Relabel
  catalog: app
  table: Samples
  operation: update
  input: SampleWrite
  key: [Id]
  update:
    columns: [Payload]
- name: AddSample
  catalog: app
  table: Samples
  operation: insert
  input: SampleInsert
  insert:
    columns: [Id, Seq, Payload]
`)
	return dir, config
}

func TestProfileConfigPairs(t *testing.T) {
	dir, config := profileConfigFixture(t)
	base, indexed := filepath.Join(dir, "base.sql"), filepath.Join(dir, "indexed.sql")
	retyped := filepath.Join(dir, "retyped.sql")
	writeTestFile(t, retyped, "CREATE TABLE Samples (Id INT64 NOT NULL, Seq INT64, Payload BYTES(MAX)) PRIMARY KEY (Id);")
	casesFile := func(body string) string {
		path := filepath.Join(t.TempDir(), "cases.json")
		writeTestFile(t, path, body)
		return path
	}
	input := func(cases string) profileConfigInput {
		return profileConfigInput{ConfigPath: config, Catalog: "app", CasesPath: casesFile(cases)}
	}
	good := `{"version":"v1alpha1","cases":[
	 {"case_id":"payload-17","target":"query/Payload","values":{"seq":"17"}},
	 {"case_id":"filtered-with","target":"query/Filtered","values":{"min":"3","payload":"p"}},
	 {"case_id":"filtered-without","target":"query/Filtered/variant/KG5vbmUp","values":{"min":"3"}},
	 {"case_id":"relabel","target":"write/Relabel","values":{"Id":"4","Payload":"q"}}]}`
	pairs, receipt, err := profileConfigPairs(input(good), base, indexed)
	if err != nil {
		t.Fatal(err)
	}
	if got := profileConfigCaseIDs(pairs); !slices.Equal(got, []string{"payload-17", "filtered-with", "filtered-without", "relabel"}) {
		t.Fatalf("cases %v", got)
	}
	for _, pair := range pairs {
		if pair.Baseline != pair.Candidate || pair.BaselineExecution != "" || pair.CandidateExecution != "" {
			t.Errorf("%s does not send the same SQL on both sides: %+v", pair.CaseID, pair.profileWorkloadPair)
		}
	}
	if pairs[0].Baseline != "SELECT Payload FROM Samples WHERE Seq = @seq" || pairs[0].types["seq"].GetCode().String() != "INT64" || pairs[0].values["seq"].GetStringValue() != "17" {
		t.Errorf("payload pair %+v", pairs[0])
	}
	if strings.Contains(pairs[2].Baseline, "@payload") || len(pairs[2].Bindings) != 1 || !strings.Contains(pairs[1].Baseline, "Payload = @payload") {
		t.Errorf("variants %q / %q", pairs[1].Baseline, pairs[2].Baseline)
	}
	if pairs[3].dml != "UPDATE" || pairs[3].types["Payload"].GetCode().String() != "STRING" {
		t.Errorf("write pair %+v", pairs[3])
	}
	if receipt.Catalog != "app" || !profilecheck.IsDigest(receipt.ConfigSHA256) || !profilecheck.IsDigest(receipt.CasesSHA256) || len(receipt.Targets) != 4 ||
		receipt.Targets[3].TargetID != "write/Relabel" || receipt.Targets[0].SQLSHA256 != planReportDigest(pairs[0].Baseline) || !profilecheck.IsDigest(receipt.Targets[0].BindingsSHA256) {
		t.Errorf("receipt %+v", receipt)
	}

	for _, tc := range []struct{ name, cases, candidate, want string }{
		{"unknown target", `{"version":"v1alpha1","cases":[{"case_id":"c","target":"query/Missing","values":{}}]}`, indexed, `target "query/Missing" is not a query or write target of catalog "app"`},
		{"other catalog", `{"version":"v1alpha1","cases":[{"case_id":"c","target":"query/OtherIds","values":{}}]}`, indexed, `not a query or write target of catalog "app"`},
		{"missing value", `{"version":"v1alpha1","cases":[{"case_id":"c","target":"query/Filtered","values":{"min":"3"}}]}`, indexed, `missing value for parameter "payload" (STRING)`},
		{"extra value", `{"version":"v1alpha1","cases":[{"case_id":"c","target":"query/Filtered/variant/KG5vbmUp","values":{"min":"3","payload":"p"}}]}`, indexed, `value "payload" is not a bound parameter`},
		{"wrong value type", `{"version":"v1alpha1","cases":[{"case_id":"c","target":"query/Payload","values":{"seq":17}}]}`, indexed, `invalid typed binding "seq"`},
		{"duplicate case", `{"version":"v1alpha1","cases":[{"case_id":"c","target":"query/Payload","values":{"seq":"1"}},{"case_id":"c","target":"query/Payload","values":{"seq":"2"}}]}`, indexed, "case 2 (c): duplicate case_id"},
		{"schema-dependent types", `{"version":"v1alpha1","cases":[{"case_id":"c","target":"write/Relabel","values":{"Id":"4","Payload":"q"}}]}`, retyped, "resolves to different SQL or parameter types"},
		{"no values", `{"version":"v1alpha1","cases":[{"case_id":"c","target":"query/Payload"}]}`, indexed, "explicit values"},
		{"unknown field", `{"version":"v1alpha1","cases":[{"case_id":"c","target":"query/Payload","values":{"seq":"1"},"bindings":{}}]}`, indexed, "unknown field"},
		{"duplicate value", `{"version":"v1alpha1","cases":[{"case_id":"c","target":"query/Payload","values":{"seq":"1","SEQ":"2"}}]}`, indexed, "duplicate field"},
		{"no cases", `{"version":"v1alpha1","cases":[]}`, indexed, "at least one case"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := profileConfigPairs(input(tc.cases), base, tc.candidate); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	if _, _, err := profileConfigPairs(profileConfigInput{ConfigPath: config, Catalog: "nope", CasesPath: casesFile(good)}, base, indexed); err == nil || !strings.Contains(err.Error(), `catalog "nope" was not found`) {
		t.Fatalf("catalog err = %v", err)
	}
}

// Every rejection below happens before a runtime is selected.
func TestProfileConfigFlagRejections(t *testing.T) {
	dir, config := profileConfigFixture(t)
	t.Setenv("SPANNER_EMULATOR_HOST", "")
	base, indexed := filepath.Join(dir, "base.sql"), filepath.Join(dir, "indexed.sql")
	cases := filepath.Join(dir, "cases.json")
	writeTestFile(t, cases, `{"version":"v1alpha1","cases":[{"case_id":"c","target":"query/Missing","values":{}}]}`)
	fixture := filepath.Join(dir, "fixture.json")
	writeTestFile(t, fixture, `{"version":"v1alpha1","seed":[],"seed_check":{"sql":"SELECT COUNT(*) FROM Samples"}}`)
	pair := []string{"--fixture", fixture, "--baseline-ddl", base, "--candidate-ddl", indexed}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"cases without config", append([]string{"--cases", cases, "--catalog", "app"}, pair...), "--config, --catalog and --cases are required together"},
		{"config without cases", append([]string{"--config", config, "--catalog", "app", "--capture", cases}, pair...), "required together"},
		{"cases and capture", append([]string{"--config", config, "--catalog", "app", "--cases", cases, "--capture", cases}, pair...), "alternative workloads"},
		{"cases without schema pair", []string{"--config", config, "--catalog", "app", "--cases", cases, "--fixture", fixture}, "--cases requires --fixture, --baseline-ddl and --candidate-ddl"},
		{"cases without fixture", []string{"--config", config, "--catalog", "app", "--cases", cases, "--baseline-ddl", base, "--candidate-ddl", indexed}, "require --capture and --fixture"},
		{"resolution before runtime", append([]string{"--config", config, "--catalog", "app", "--cases", cases}, pair...), `target "query/Missing"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := run(append([]string{"profile-compare"}, tc.args...), &out, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestProfileConfigPairRejectsUnresolvedProtoTypes(t *testing.T) {
	for _, typ := range []string{planReportUserType, "ARRAY<STRUCT<kind " + planReportUserType + ">>", "examples.user.User"} {
		targets := map[string]profileConfigTarget{"query/T": {
			sql:    "SELECT @id",
			params: []querygen.QueryCodegenParam{{Name: "id", Type: typ}},
		}}
		c := profileConfigCase{CaseID: "sample", Target: "query/T", Values: map[string]json.RawMessage{"id": json.RawMessage("null")}}
		_, _, err := profileConfigPair(c, [2]map[string]profileConfigTarget{targets, targets}, "app")
		if err == nil || !strings.Contains(err.Error(), "proto descriptors") || !strings.Contains(err.Error(), typ) {
			t.Errorf("parameter type %s: %v", typ, err)
		}
	}
}
