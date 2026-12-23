package querycli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// Every rejection below happens before a runtime is selected; a cold start
// would need Docker.
func TestProfileSchemaPairRejections(t *testing.T) {
	dir := t.TempDir()
	path := func(name, body string) string {
		p := filepath.Join(dir, name)
		writeTestFile(t, p, body)
		return p
	}
	const table = "CREATE TABLE T (Id INT64 NOT NULL, A INT64, B STRING(MAX)) PRIMARY KEY (Id)"
	seed := path("seed.json", `{"version":"v1alpha1","seed":["INSERT INTO T (Id, A, B) VALUES (1, 1, 'b')"],"seed_check":{"sql":"SELECT COUNT(*) FROM T"}}`)
	analyzed := path("analyzed.json", `{"version":"v1alpha1","analyze":true,"analyze_after_seed_commit":0,"seed_commits":[["INSERT INTO T (Id) VALUES (1)"]],"seed_check":{"sql":"SELECT Id FROM T"}}`)
	scenarios := path("scenarios.json", `{"version":"v1alpha1","scenarios":[{"case_id":"add","mutations":[{"op":"insert","table":"T","columns":["Id"],"values":[["2"]]}]}]}`)
	inlineDDL := path("inline.json", `{"version":"v1alpha1","ddl":["`+table+`"],"seed":[],"seed_check":{"sql":"SELECT 1"}}`)
	noCheck := path("nocheck.json", `{"version":"v1alpha1","seed":[]}`)
	base := path("base.sql", table+";")
	cand := path("cand.sql", table+";\nCREATE INDEX ByA ON T(A);")
	empty := path("empty.sql", "-- nothing\n")
	bad := path("bad.sql", "SELECT 1;")
	workloads := 0
	workload := func(pairs ...[2]string) string {
		workloads++
		var list []any
		for i, p := range pairs {
			list = append(list, map[string]any{
				"case_id": fmt.Sprint("c", i), "baseline_sql": p[0], "candidate_sql": p[1],
				"bindings": map[string]any{"id": map[string]any{"type": map[string]string{"code": "INT64"}, "value": "1"}},
			})
		}
		data, err := json.Marshal(map[string]any{"version": "v1alpha1", "pairs": list})
		if err != nil {
			t.Fatal(err)
		}
		return path(fmt.Sprintf("workload-%d.json", workloads), string(data))
	}
	const update = "UPDATE T SET A = A + 1 WHERE Id = @id"
	read := workload([2]string{"SELECT B FROM T WHERE Id = @id", "SELECT B FROM T WHERE Id = @id"})
	writes := workload([2]string{update, update})
	pair := []string{"--fixture", seed, "--baseline-ddl", base, "--candidate-ddl", cand}
	for _, tc := range []struct {
		name string
		args []string
		env  string
		want string
	}{
		{"baseline only", []string{"--capture", writes, "--fixture", seed, "--baseline-ddl", base}, "", "required together"},
		{"candidate only", []string{"--capture", writes, "--fixture", seed, "--candidate-ddl", cand}, "", "required together"},
		{"no fixture", []string{"--capture", writes, "--database", "projects/p/instances/i/databases/d", "--baseline-ddl", base, "--candidate-ddl", cand}, "", "require --capture and --fixture"},
		{"no capture", append([]string{}, pair...), "", "--fixture requires --capture"},
		{"measure without pair", []string{"--capture", writes, "--fixture", seed, "--measure-commit-stats"}, "", "--measure-commit-stats requires --baseline-ddl"},
		{"inline ddl", []string{"--capture", writes, "--fixture", inlineDDL, "--baseline-ddl", base, "--candidate-ddl", cand}, "", "ddl is ambiguous"},
		// Skipping unused statistics work must not disable fixture validation.
		{"mutation-only package conflict", []string{"--mutation-scenarios", scenarios, "--fixture", analyzed, "--baseline-ddl", base, "--candidate-ddl", cand, "--optimizer-statistics-package", "analyze_test"}, "", "conflicts with fixture analyze"},
		{"no seed check", []string{"--capture", writes, "--fixture", noCheck, "--baseline-ddl", base, "--candidate-ddl", cand}, "", "require a fixture seed_check"},
		{"missing ddl file", []string{"--capture", writes, "--fixture", seed, "--baseline-ddl", base, "--candidate-ddl", filepath.Join(dir, "none.sql")}, "", "--candidate-ddl:"},
		{"empty ddl file", []string{"--capture", writes, "--fixture", seed, "--baseline-ddl", empty, "--candidate-ddl", cand}, "", "--baseline-ddl: no DDL statements"},
		{"invalid ddl file", []string{"--capture", writes, "--fixture", seed, "--baseline-ddl", bad, "--candidate-ddl", cand}, "", "--baseline-ddl:"},
		{"emulator host", append([]string{"--capture", writes}, pair...), "localhost:9010", "unset SPANNER_EMULATOR_HOST"},
		{"measure different dml", append([]string{"--capture", workload([2]string{update, "UPDATE T SET A = A + 2 WHERE Id = @id"}), "--measure-commit-stats"}, pair...), "", "pair 1: --measure-commit-stats requires the same executed DML"},
		{"measure reads only", append([]string{"--capture", read, "--measure-commit-stats"}, pair...), "", "at least one INSERT, UPDATE or DELETE pair"},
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

// With identical SQL on both sides, the side index is the only thing that
// routes a capture to its database.
func TestProfileCapturePairPassesSides(t *testing.T) {
	pair := seededUpdatePair(t, "UPDATE Logs SET Tag='x' WHERE Note=@note")
	profile, err := loadProfile(profileFixture("update_base"))
	if err != nil {
		t.Fatal(err)
	}
	var sides []int
	capture := func(side int, sql, execution string) (*loadedProfile, error) {
		if sql != pair.Baseline || execution != "" {
			t.Fatalf("capture(%d, %q, %q)", side, sql, execution)
		}
		sides = append(sides, side)
		return profile, nil
	}
	got, err := captureProfilePair(capture, "pair 1", pair, &profileSchedule{Warmup: 1, Repeat: 3, Order: profileAlternatingOrder}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Samples) != 3 || got.Baseline.RenderedTree != got.Samples[0].Baseline.RenderedTree {
		t.Fatal("unexpected first round tree")
	}
	for _, s := range got.Samples {
		if s.Baseline.RenderedTree == "" || s.Candidate.RenderedTree == "" {
			t.Fatalf("missing trees in round %d", s.Round)
		}
	}
	// Warmup and round 1 run the baseline first; round 2 the candidate.
	if got := fmt.Sprint(sides); got != "[0 1 0 1 1 0 0 1]" {
		t.Fatalf("sides %s", got)
	}
}

func TestProfileSchemaPairReportShape(t *testing.T) {
	two, five := int64(2), int64(5)
	if d := profileCommitDelta(&two, &five); d == nil || *d != 3 {
		t.Fatalf("delta %v", d)
	}
	if profileCommitDelta(nil, &five) != nil || profileCommitDelta(&two, nil) != nil {
		t.Fatal("an unavailable count must not produce a difference")
	}
	stats := profileCommitStats{Baseline: profileCommitProbe{MutationCount: &two}}
	data, err := json.Marshal(stats)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"candidate":{"mutation_count":null}`) || !strings.Contains(string(data), `"candidate_minus_baseline":null`) {
		t.Fatalf("unavailable stats: %s", data)
	}
	// The single-schema and offline reports keep their previous fields.
	data, err = json.Marshal(profileBatchComparison{Version: "v1alpha1", Comparisons: []profileComparison{{CaseID: "c"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"mode", "schemas", "read_timestamps", "commit_stats"} {
		if strings.Contains(string(data), `"`+field+`"`) {
			t.Errorf("default report has %q: %s", field, data)
		}
	}
}
