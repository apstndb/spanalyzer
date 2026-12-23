package querycli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/googleapis/gax-go/v2"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/apstndb/spanalyzer/internal/profilecheck"
)

const seededFixtureJSON = `{"version":"v1alpha1",
 "ddl":["CREATE TABLE Logs (Shard INT64 NOT NULL, Id INT64 NOT NULL, Note STRING(MAX), Tag STRING(MAX)) PRIMARY KEY (Shard, Id)"],
 "seed":["INSERT INTO Logs (Shard, Id, Note, Tag) VALUES (1, 10, 'n', 'b'), (2, 10, 'n', 'a')"],
 "seed_check":{"sql":"SELECT Shard, Id FROM Logs","expected_rows":[["2","10"],["1","10"]]}}`

func TestReadProfileSeedFixture(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.json")
	writeTestFile(t, path, seededFixtureJSON)
	fixture, err := readProfileFixture(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixture.DDL) != 1 || len(fixture.Seed) != 1 || len(fixture.expected) != 2 || !profilecheck.IsDigest(fixture.digest) {
		t.Fatalf("fixture %+v", fixture)
	}
	for _, tc := range []struct{ name, body, want string }{
		{"version", `{"version":"v1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],"seed":[]}`, "version v1alpha1"},
		{"no ddl", `{"version":"v1alpha1","ddl":[],"seed":[]}`, "at least one ddl"},
		{"no seed", `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"]}`, "explicit seed list"},
		{"null seed", `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],"seed":null}`, "explicit seed list"},
		{"unknown field", `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],"seed":[],"database":"x"}`, "unknown field"},
		{"duplicate key", `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],"seed":[],"Seed":[]}`, "duplicate field"},
		{"trailing", `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],"seed":[]} {}`, "one PROFILE JSON document"},
		{"bad ddl", `{"version":"v1alpha1","ddl":["SELECT 1"],"seed":[]}`, "ddl 1"},
		{"query seed", `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],"seed":["SELECT 1"]}`, "seed 1"},
		{"seed param", `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],"seed":["INSERT INTO T (Id) VALUES (@id)"]}`, "seed 1"},
		{"check dml", `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],"seed":[],"seed_check":{"sql":"DELETE FROM T WHERE true"}}`, "seed_check"},
		{"check unknown", `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],"seed":[],"seed_check":{"sql":"SELECT 1","rows":[]}}`, "unknown field"},
		{"check row", `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],"seed":[],"seed_check":{"sql":"SELECT 1","expected_rows":["1"]}}`, "expected row 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeTestFile(t, path, tc.body)
			if _, err := readProfileFixture(path, false); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	if deps := defaultProfileSeededDeps(); deps.Runtime.InspectOmniEndpoint != nil || deps.Runtime.NewAttachedRuntime != nil || deps.Runtime.NewColdStartRuntime == nil {
		t.Fatal("seeded captures must always cold-start")
	}
}

// Every rejection below happens before a runtime is selected; a cold start
// would need Docker.
func TestProfileCompareFixtureRejections(t *testing.T) {
	dir := t.TempDir()
	fixture := filepath.Join(dir, "fixture.json")
	writeTestFile(t, fixture, seededFixtureJSON)
	workloads := 0
	workload := func(baseline, candidate string) string {
		workloads++
		path := filepath.Join(dir, fmt.Sprintf("workload-%d.json", workloads))
		data, err := json.Marshal(map[string]any{"version": "v1alpha1", "pairs": []any{map[string]any{
			"case_id": "c", "baseline_sql": baseline, "candidate_sql": candidate,
			"bindings": map[string]any{"note": map[string]any{"type": map[string]string{"code": "STRING"}, "value": "n"}},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, string(data))
		return path
	}
	const update = "UPDATE Logs SET Tag='x' WHERE Note=@note"
	t.Setenv("SPANNER_EMULATOR_HOST", "")
	for _, tc := range []struct {
		name string
		args []string
		env  string
		want string
	}{
		{"fixture without capture", []string{"--fixture", fixture}, "", "--fixture requires --capture"},
		{"fixture with database", []string{"--fixture", fixture, "--capture", workload(update, update), "--database", "projects/p/instances/i/databases/d"}, "", "mutually exclusive"},
		{"emulator host", []string{"--fixture", fixture, "--capture", workload(update, update)}, "localhost:9010", "unset SPANNER_EMULATOR_HOST"},
		{"write without fixture", []string{"--capture", workload(update, update), "--database", "projects/p/instances/i/databases/d"}, "", "INSERT, UPDATE and DELETE require --fixture"},
		{"insert mixed with update", []string{"--fixture", fixture, "--capture", workload("INSERT INTO Logs (Shard, Id, Note) VALUES (3, 1, @note)", update)}, "", "pair mixes INSERT and UPDATE statements"},
		{"ddl not dml", []string{"--fixture", fixture, "--capture", workload("CREATE TABLE X (Id INT64) PRIMARY KEY (Id)", update)}, "", "accepts queries, INSERT, UPDATE and DELETE"},
		{"mixed pair", []string{"--fixture", fixture, "--capture", workload("SELECT Id FROM Logs WHERE Note=@note", update)}, "", "pair mixes query and UPDATE statements"},
		{"mixed verbs", []string{"--fixture", fixture, "--capture", workload("DELETE FROM Logs WHERE Note=@note", update)}, "", "pair mixes DELETE and UPDATE statements"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SPANNER_EMULATOR_HOST", tc.env)
			var out bytes.Buffer
			err := run(append([]string{"profile-compare"}, tc.args...), &out, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

type fakeProfileWriteAPI struct {
	result      []byte // protojson ResultSet
	executeErr  error
	rollbackErr error
	requests    []*spannerpb.ExecuteSqlRequest
	rollbacks   int
	rollbackCtx error
}

func (f *fakeProfileWriteAPI) BeginTransaction(context.Context, *spannerpb.BeginTransactionRequest, ...gax.CallOption) (*spannerpb.Transaction, error) {
	return &spannerpb.Transaction{Id: []byte("tx")}, nil
}

func (f *fakeProfileWriteAPI) ExecuteSql(_ context.Context, req *spannerpb.ExecuteSqlRequest, _ ...gax.CallOption) (*spannerpb.ResultSet, error) {
	f.requests = append(f.requests, req)
	if f.executeErr != nil {
		return nil, f.executeErr
	}
	result := new(spannerpb.ResultSet)
	return result, protojson.Unmarshal(f.result, result)
}

func (f *fakeProfileWriteAPI) Rollback(ctx context.Context, req *spannerpb.RollbackRequest, _ ...gax.CallOption) error {
	f.rollbacks++
	f.rollbackCtx = ctx.Err()
	if string(req.GetTransactionId()) != "tx" {
		return errors.New("wrong transaction")
	}
	return f.rollbackErr
}

func profileFixtureResultSet(t *testing.T, name string, edit func(capture, stats map[string]any)) []byte {
	t.Helper()
	path := editProfileFixture(t, t.TempDir(), name, func(capture, stats map[string]any) {
		if edit != nil {
			edit(capture, stats)
		}
	})
	p, err := loadProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := protojson.Marshal(&p.Result)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func seededUpdatePair(t *testing.T, sql string) preparedProfilePair {
	t.Helper()
	pair, err := prepareProfilePair(profileWorkloadPair{CaseID: "notes", Baseline: sql, Candidate: sql, Bindings: profileBindings{
		"note": {Type: json.RawMessage(`{"code":"STRING"}`), Value: json.RawMessage(`"n"`)},
	}}, true)
	if err != nil {
		t.Fatal(err)
	}
	return pair
}

func TestProfileWriterRollsBackEverySide(t *testing.T) {
	pair := seededUpdatePair(t, "UPDATE Logs SET Tag='x' WHERE Note=@note")
	api := &fakeProfileWriteAPI{result: profileFixtureResultSet(t, "update_base", nil)}
	writer := &profileWriter{api: api, session: "s"}
	digest := planReportDigest("fixture")
	profile, err := writer.capture(t.Context(), pair, pair.Baseline, "", digest)
	if err != nil {
		t.Fatal(err)
	}
	req := api.requests[0]
	if api.rollbacks != 1 || profile.Affected != 2 || profile.Capture.FixtureSHA256 != digest || req.GetQueryMode() != spannerpb.ExecuteSqlRequest_PROFILE ||
		string(req.GetTransaction().GetId()) != "tx" || req.GetParams().GetFields()["note"].GetStringValue() != "n" || req.GetParamTypes()["note"].GetCode() != spannerpb.TypeCode_STRING {
		t.Fatalf("profile %+v, request %v", profile, req)
	}

	// A failed execution is still rolled back, on a live context even when
	// the capture context was cancelled.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	api = &fakeProfileWriteAPI{executeErr: errors.New("response too large")}
	writer.api = api
	if _, err := writer.capture(ctx, pair, pair.Baseline, "", digest); err == nil || !strings.Contains(err.Error(), "response too large") || api.rollbacks != 1 || api.rollbackCtx != nil {
		t.Fatalf("err = %v, rollbacks %d, rollback ctx %v", err, api.rollbacks, api.rollbackCtx)
	}

	// A rollback failure fails the capture even after a good execution.
	api = &fakeProfileWriteAPI{result: profileFixtureResultSet(t, "update_base", nil), rollbackErr: errors.New("gone")}
	writer.api = api
	if _, err := writer.capture(t.Context(), pair, pair.Baseline, "", digest); err == nil || !strings.Contains(err.Error(), "rollback: gone") {
		t.Fatalf("err = %v", err)
	}
}

func TestProfileScheduleDMLRounds(t *testing.T) {
	schedule := &profileSchedule{Warmup: 1, Repeat: 3, Order: profileAlternatingOrder}
	load := func(name string, edit func(capture, stats map[string]any)) *loadedProfile {
		p, err := loadProfile(editProfileFixture(t, t.TempDir(), name, func(capture, stats map[string]any) {
			if edit != nil {
				edit(capture, stats)
			}
		}))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	sequence := func(profiles ...*loadedProfile) func(int, string, string) (*loadedProfile, error) {
		calls := 0
		return func(int, string, string) (*loadedProfile, error) {
			p := profiles[min(calls/2, len(profiles)-1)]
			calls++
			return p, nil
		}
	}
	pair := seededUpdatePair(t, "UPDATE Logs SET Tag='x' WHERE Note=@note")

	// Count-only DML has no ordered row result in any sample.
	countOnly, err := captureProfilePair(sequence(load("update_base", nil)), "pair 1", pair, schedule, false)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(countOnly)
	if err != nil {
		t.Fatal(err)
	}
	if len(countOnly.Samples) != 3 || strings.Contains(string(data), "ordered_equal") || countOnly.SampleSummary.MeasuredRounds != 3 {
		t.Fatalf("count-only samples: %s", data)
	}

	// Zero-row returning DML keeps ordered_equal.
	zero, err := captureProfilePair(sequence(load("update_return_zero_base", nil)), "pair 1", pair, schedule, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range zero.Samples {
		if sample.OrderedEqual == nil || !*sample.OrderedEqual || *zero.AffectedRows != 0 {
			t.Fatalf("zero-row returning sample %+v", sample)
		}
	}

	// Rounds 1 and 2 (warmup, measured 1) affect two rows; measured round 2
	// affects three on both sides.
	three := load("update_base", func(_, stats map[string]any) { stats["rowCountExact"] = "3" })
	base := load("update_base", nil)
	_, err = captureProfilePair(sequence(base, base, three), "pair 1", pair, schedule, false)
	if err == nil || !strings.Contains(err.Error(), "pair 1 round 2: affected row count 3 differs from the first measured round (2)") {
		t.Fatalf("err = %v", err)
	}
}

func TestProfileSeedCommits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.json")
	read := func(input string) (preparedProfileFixture, error) {
		t.Helper()
		writeTestFile(t, path, `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],`+input+`}`)
		return readProfileFixture(path, false)
	}
	const insert = `"INSERT INTO T (Id) VALUES (1)"`
	const second = `"INSERT INTO T (Id) VALUES (2)"`
	const del = `"DELETE FROM T WHERE Id = 1"`
	for _, tc := range []struct{ input, want string }{
		{`"seed":[],"seed_commits":[]`, "only one"},
		{`"seed":null,"seed_commits":[[` + insert + `]]`, "only one"},
		{`"seed":[],"seed_commits":null`, "only one"},
		{`"seed_commits":null`, "nonempty"},
		{`"seed_commits":[]`, "nonempty"},
		{`"seed_commits":[[]]`, "group 1 is empty"},
		{`"seed_commits":[[` + insert + `],null]`, "group 2 is empty"},
		{`"seed_commits":[[` + insert + `],["SELECT 1"]]`, "group 2 statement 1"},
		{`"seed_commits":[[` + insert + `],[` + del + `,"DELETE FROM T WHERE Id=@id"]]`, "group 2 statement 2"},
		{`"seed_commits":[[` + insert + `],[null]]`, "group 2 statement 1"},
		{`"seed":[],"\u017feed_commits":[[` + insert + `]]`, "only one"},
		{`"seed_commits":[[` + insert + `]],"\u017feed_commits":[[` + del + `]]`, "duplicate field"},
		{`"seed_commits":[[` + insert + `]],"SEED_commits":[]`, "duplicate field"},
	} {
		if _, err := read(tc.input); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("input %s: %v, want %q", tc.input, err, tc.want)
		}
	}
	empty, err := read(`"seed":[]`)
	if err != nil || len(empty.commits) != 0 || empty.seedStatements != 0 {
		t.Fatalf("empty: %+v, %v", empty, err)
	}
	single, err := read(`"seed":[` + insert + "," + second + "," + del + `]`)
	if err != nil || len(single.commits) != 1 || len(single.commits[0]) != 3 {
		t.Fatalf("single: %+v, %v", single, err)
	}
	split, err := read(`"seed_commits":[[` + insert + `],[` + second + "," + del + `]]`)
	if err != nil || len(split.commits) != 2 || len(split.commits[0]) != 1 || len(split.commits[1]) != 2 || split.seedStatements != 3 ||
		split.digest == single.digest || split.commits[0][0].SQL != single.commits[0][0].SQL ||
		split.commits[1][0].SQL != single.commits[0][1].SQL || split.commits[1][1].SQL != single.commits[0][2].SQL {
		t.Fatalf("split: %+v, %v", split, err)
	}
}

func TestProfileFixtureAnalyzeBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.json")
	const ddl = `"ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"]`
	const insert = `"INSERT INTO T(Id) VALUES (1)"`
	const del = `"DELETE FROM T WHERE Id=1"`
	const split = `"seed_commits":[[` + insert + `],[` + del + `]]`
	const staged = split + `,"analyze":true`
	const field = `,"analyze_after_seed_commit":`
	read := func(schema, body string) (preparedProfileFixture, error) {
		t.Helper()
		writeTestFile(t, path, `{"version":"v1alpha1",`+schema+","+body+"}")
		return readProfileFixture(path, false)
	}
	for _, tc := range []struct{ body, want string }{
		{split + field + "1", "requires analyze"},
		{split + `,"analyze":false` + field + "1", "requires analyze"},
		{`"seed":[],"analyze":true` + field + "0", "seed_commits"},
		{staged + field + "-1", "from 0 to 2"},
		{staged + field + "3", "from 0 to 2"},
		{staged + field + "null", "from 0 to 2"},
		{staged + field + "1.5", "analyze_after_seed_commit"},
		{staged + field + "9223372036854775808", "analyze_after_seed_commit"},
		{staged + field + `"1"`, "analyze_after_seed_commit"},
		{staged + field + `0,"ANALYZE_AFTER_SEED_COMMIT":1`, "duplicate field"},
		{staged + field + `0,"analyze_after_\u017feed_commit":1`, "duplicate field"},
	} {
		if _, err := read(ddl, tc.body); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("read(%s) = %v, want %q", tc.body, err, tc.want)
		}
	}
	mustRead := func(schema, body string) preparedProfileFixture {
		t.Helper()
		f, err := read(schema, body)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	for _, tc := range []struct {
		body  string
		after int
	}{
		{`"analyze":true,"seed":[]`, 0},
		{`"analyze":true,"seed":[` + insert + `]`, 1},
		{staged + field + "0", 0}, {staged + field + "1", 1}, {staged + field + "2", 2}, {staged, 2},
	} {
		f := mustRead(ddl, tc.body)
		r := f.captureSetup(true)
		if r.AnalyzeAfterSeedCommit == nil || *r.AnalyzeAfterSeedCommit != tc.after || r.AnalyzeSkipped != "" {
			t.Errorf("%s: %+v", tc.body, r)
		}
		data, err := json.Marshal(r)
		if err != nil || !strings.Contains(string(data), fmt.Sprintf(`"analyze_after_seed_commit":%d`, tc.after)) {
			t.Errorf("receipt = %s, %v", data, err)
		}
		skip := f.captureSetup(false)
		if skip.AnalyzeAfterSeedCommit != nil || skip.AnalyzeSkipped != "no_sql_profiles" || skip.SeedCommitCount != len(f.commits) {
			t.Errorf("mutation only: %+v", skip)
		}
	}
	plain := mustRead(ddl, split)
	for _, hasSQL := range []bool{true, false} {
		if r := plain.captureSetup(hasSQL); r.AnalyzeAfterSeedCommit != nil || r.AnalyzeSkipped != "" {
			t.Errorf("plain: %+v", r)
		}
	}
	checked := mustRead(ddl, split+`, "seed_check": {"sql": "SELECT Id FROM T"}`)
	if checked.digest == plain.digest || checked.seedInputDigest != plain.seedInputDigest {
		t.Fatal("changing the check must affect only the full fixture digest")
	}
	legacy := mustRead(ddl, `"seed":[`+insert+`]`)
	explicit := mustRead(ddl, `"seed_commits":[ [`+insert+`] ]`)
	if legacy.seedInputDigest != explicit.seedInputDigest {
		t.Fatal("one seed batch must match one explicit commit")
	}
	pre := mustRead(ddl, staged+field+"1")
	post := mustRead(ddl, staged)
	if pre.digest == post.digest || pre.seedInputDigest == "" || pre.seedInputDigest != post.seedInputDigest || pre.seedInputDigest != plain.seedInputDigest {
		t.Fatal("statistics options must affect only the full fixture digest")
	}
	if pre.seedInputDigest == mustRead(ddl, `"seed":[`+insert+","+del+`]`).seedInputDigest ||
		pre.seedInputDigest == mustRead(strings.Replace(ddl, "Id INT64", "Id INT64 NOT NULL", 1), split).seedInputDigest ||
		pre.seedInputDigest == mustRead(ddl, strings.Replace(split, "VALUES (1)", "VALUES (2)", 1)).seedInputDigest {
		t.Fatal("seed input digest must cover inline DDL, commit boundaries and DML")
	}
}
