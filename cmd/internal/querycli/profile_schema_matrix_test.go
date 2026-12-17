package querycli

import (
	"bytes"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/apstndb/spanemuboost"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestProfileSchemaMatrixPreflightsAllCandidates(t *testing.T) {
	dir, config := profileConfigFixture(t)
	fixture := filepath.Join(dir, "fixture.json")
	writeTestFile(t, fixture, `{"version":"v1alpha1","seed":["INSERT INTO Samples (Id,Seq,Payload) VALUES (1,2,'p')"],"seed_check":{"sql":"SELECT Id FROM Samples"}}`)
	cases := filepath.Join(dir, "cases.json")
	writeTestFile(t, cases, `{"version":"v1alpha1","cases":[{"case_id":"sample","target":"query/Payload","values":{"seq":"2"}}]}`)
	deps := defaultProfileSeededDeps()
	deps.Runtime.NewColdStartRuntime = func(string) (spanemuboost.RuntimeHandle, error) {
		t.Fatal("runtime opened before validating the last candidate")
		return nil, nil
	}
	_, err := captureSchemaProfileComparisons(t.Context(), profileSchemaPairOptions{
		FixturePath: fixture, BaselineDDL: filepath.Join(dir, "base.sql"),
		Config: &profileConfigInput{ConfigPath: config, Catalog: "app", CasesPath: cases},
	}, []string{filepath.Join(dir, "indexed.sql"), filepath.Join(dir, "missing.sql")}, deps)
	if err == nil || !strings.Contains(err.Error(), "candidate 2: --candidate-ddl") {
		t.Fatalf("error = %v", err)
	}
}

func TestProfileSchemaMatrixFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--candidate-ddl", ""}, "candidate DDL path is empty"},
		{[]string{"--candidate-ddl", "one.sql", "--candidate-ddl", "two.sql"}, "--baseline-ddl and --candidate-ddl are required together"},
	} {
		var out bytes.Buffer
		err := runProfileCompare("spanner-query-gen profile-compare", tc.args, &out, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
			t.Errorf("%v: got err %v and output %q", tc.args, err, out.String())
		}
	}
}

// profileMatrixInputs writes a fixture, a baseline and three candidate
// schemas, a workload with one read and one DML pair, and one mutation
// scenario, and prepares every candidate offline.
func profileMatrixInputs(t *testing.T, schedule *profileSchedule) []preparedProfileSchemaPair {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		writeTestFile(t, path, body)
		return path
	}
	fixture := write("fixture.json", `{"version":"v1alpha1","seed":["INSERT INTO Samples (Id,Seq,Payload) VALUES (1,2,'p')"],"seed_check":{"sql":"SELECT Id FROM Samples"}}`)
	base := write("base.sql", planCompareBaseDDL)
	candidates := []string{
		write("by_seq.sql", planCompareBaseDDL+"\nCREATE INDEX SamplesBySeq ON Samples(Seq);"),
		write("by_seq_payload.sql", planCompareBaseDDL+"\nCREATE INDEX SamplesBySeq ON Samples(Seq) STORING (Payload);"),
		write("by_payload.sql", planCompareBaseDDL+"\nCREATE INDEX SamplesByPayload ON Samples(Payload);"),
	}
	workload := write("workload.json", `{"version":"v1alpha1","pairs":[
		{"case_id":"read","baseline_sql":"SELECT Payload FROM Samples WHERE Seq=@seq","candidate_sql":"SELECT Payload FROM Samples WHERE Seq=@seq","bindings":{"seq":{"type":{"code":"INT64"},"value":"2"}}},
		{"case_id":"write","baseline_sql":"UPDATE Samples SET Payload='q' WHERE Seq=@seq","candidate_sql":"UPDATE Samples SET Payload='q' WHERE Seq=@seq","bindings":{"seq":{"type":{"code":"INT64"},"value":"2"}}}]}`)
	scenarios := write("scenarios.json", `{"version":"v1alpha1","scenarios":[{"case_id":"insert","mutations":[{"op":"insert","table":"Samples","columns":["Id","Seq","Payload"],"values":[["2","3","r"]]}]}]}`)
	opts := profileSchemaPairOptions{FixturePath: fixture, WorkloadPath: workload, BaselineDDL: base, Schedule: schedule,
		MeasureCommitStats: true, MutationScenariosPath: scenarios}
	prepared := make([]preparedProfileSchemaPair, len(candidates))
	for i, candidate := range candidates {
		opts.CandidateDDL = candidate
		var err error
		if prepared[i], err = prepareProfileSchemaPair(opts); err != nil {
			t.Fatalf("candidate %d: %v", i+1, err)
		}
	}
	return prepared
}

// Three candidates with one prepared baseline share a live baseline: the
// baseline runs once per round and pair, its probes once, and every
// candidate gets its own database and probes.
func TestPlanProfileSchemaMatrixSharesBaseline(t *testing.T) {
	prepared := profileMatrixInputs(t, &profileSchedule{Warmup: 1, Repeat: 2, Order: profileAlternatingOrder})
	plan := planProfileSchemaMatrix(prepared, 1)
	if !slices.Equal(plan.sources, []int{0, 0, 0}) {
		t.Fatalf("sources = %v", plan.sources)
	}
	// 2 pairs x (1 warmup + 2 repeats) = 6 executions per live side.
	want := profileMatrixWork{Runtimes: 1, BaselineDatabases: 1, CandidateDatabases: 3,
		BaselineProfileExecutions: 6, CandidateProfileExecutions: 18,
		BaselineCommitProbes: 1, CandidateCommitProbes: 3, BaselineScenarioProbes: 1, CandidateScenarioProbes: 3}
	if plan.work != want {
		t.Fatalf("work = %+v, want %+v", plan.work, want)
	}

	// Two workload pairs with the same DML keep separate baseline probes;
	// each is still reused by the later candidates.
	for i := range prepared {
		prepared[i].pairs = append(slices.Clone(prepared[i].pairs), prepared[i].pairs[1])
		prepared[i].skips = append(slices.Clone(prepared[i].skips), "")
	}
	plan = planProfileSchemaMatrix(prepared, 1)
	if plan.work.BaselineCommitProbes != 2 || plan.work.CandidateCommitProbes != 6 {
		t.Fatalf("duplicated DML work = %+v", plan.work)
	}
}

// A candidate whose prepared baseline differs, as config mode can produce,
// captures its own live baseline instead of reusing the first one.
func TestPlanProfileSchemaMatrixSeparatesDifferentBaselines(t *testing.T) {
	prepared := profileMatrixInputs(t, nil)
	keys := []string{profileBaselineKey(prepared[0]), profileBaselineKey(prepared[1]), profileBaselineKey(prepared[2])}
	if keys[0] != keys[1] || keys[0] != keys[2] {
		t.Fatalf("equal prepared baselines have keys %v", keys)
	}
	// Changing only a baseline binding, a projection or the baseline's
	// executed SQL gives a different key.
	edits := []func(*preparedProfilePair){
		func(p *preparedProfilePair) {
			p.values = maps.Clone(p.values)
			p.values["seq"] = structpb.NewStringValue("3")
		},
		func(p *preparedProfilePair) { p.Baseline = "SELECT Payload, Id FROM Samples WHERE Seq=@seq" },
		func(p *preparedProfilePair) {
			p.BaselineExecution = "SELECT Payload FROM Samples@{FORCE_INDEX=_BASE_TABLE} WHERE Seq=@seq"
		},
	}
	for i, edit := range edits {
		changed := prepared[2]
		changed.pairs = slices.Clone(changed.pairs)
		edit(&changed.pairs[0])
		if profileBaselineKey(changed) == keys[0] {
			t.Errorf("edit %d kept the baseline key", i)
		}
	}
	// The candidate-side SQL is not part of the key.
	candidateOnly := prepared[2]
	candidateOnly.pairs = slices.Clone(candidateOnly.pairs)
	candidateOnly.pairs[0].Candidate = "SELECT Payload FROM Samples@{FORCE_INDEX=SamplesByPayload} WHERE Seq=@seq"
	if profileBaselineKey(candidateOnly) != keys[0] {
		t.Error("candidate SQL changed the baseline key")
	}

	prepared[2].pairs = slices.Clone(prepared[2].pairs)
	edits[1](&prepared[2].pairs[0])
	plan := planProfileSchemaMatrix(prepared, 1)
	if !slices.Equal(plan.sources, []int{0, 0, 2}) {
		t.Fatalf("sources = %v", plan.sources)
	}
	want := profileMatrixWork{Runtimes: 1, BaselineDatabases: 2, CandidateDatabases: 3,
		BaselineProfileExecutions: 4, CandidateProfileExecutions: 6,
		BaselineCommitProbes: 2, CandidateCommitProbes: 3, BaselineScenarioProbes: 2, CandidateScenarioProbes: 3}
	if plan.work != want {
		t.Fatalf("work = %+v, want %+v", plan.work, want)
	}
}

// A replay returns the recorded captures in order and fails when a
// candidate's schedule would need more or fewer of them.
func TestProfileBaselineRecordingReplay(t *testing.T) {
	r := &profileBaselineRecording{}
	if err := r.start(2); err != nil {
		t.Fatal(err)
	}
	a, b, c := &loadedProfile{}, &loadedProfile{}, &loadedProfile{}
	r.record(0, a)
	r.record(0, b)
	r.record(1, c)
	r.replaying = true
	if err := r.start(1); err == nil || !strings.Contains(err.Error(), "has 2 workload pairs, this candidate has 1") {
		t.Fatalf("pair count err = %v", err)
	}
	if err := r.start(2); err != nil {
		t.Fatal(err)
	}
	for _, want := range []*loadedProfile{a, b} {
		if got, err := r.next(0); err != nil || got != want {
			t.Fatalf("next = %p, %v; want %p", got, err, want)
		}
	}
	if _, err := r.next(0); err == nil || !strings.Contains(err.Error(), "needs more") {
		t.Fatalf("exhausted err = %v", err)
	}
	if err := r.finish(1); err == nil || !strings.Contains(err.Error(), "this candidate used 0") {
		t.Fatalf("unfinished err = %v", err)
	}
	// A second replay starts again from the first capture.
	if err := r.start(2); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.next(0); got != a {
		t.Fatal("replay did not rewind")
	}
}

// Only a baseline with later consumers is recorded, and each recording is
// dropped after its last consumer.
func TestProfileBaselineReuseLifetime(t *testing.T) {
	r := newProfileBaselineReuse([]int{0, 1, 0, 3, 3, 0})
	type step struct {
		shared bool
		mode   string
		held   int
	}
	want := []step{
		{true, profileBaselineLiveInterleaved, 1},
		{false, profileBaselineLiveInterleaved, 1},
		{true, profileBaselineReused, 1},
		{true, profileBaselineLiveInterleaved, 2},
		{true, profileBaselineReused, 1},
		{true, profileBaselineReused, 0},
	}
	var first *profileSharedBaseline
	for i, w := range want {
		baseline, mode := r.acquire(i)
		if (baseline != nil) != w.shared || mode != w.mode {
			t.Fatalf("candidate %d: shared %v mode %q, want %+v", i+1, baseline != nil, mode, w)
		}
		if baseline != nil && baseline.recording.replaying != (mode == profileBaselineReused) {
			t.Fatalf("candidate %d: replaying %v", i+1, baseline.recording.replaying)
		}
		if i == 0 {
			first = baseline
		} else if r.sources[i] == 0 && baseline != first {
			t.Fatalf("candidate %d: got a different baseline for source 1", i+1)
		}
		r.release(i)
		if len(r.shared) != w.held {
			t.Fatalf("after candidate %d: %d baselines held, want %d", i+1, len(r.shared), w.held)
		}
	}
}
