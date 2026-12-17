package querycli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apstndb/spanemuboost"
)

func TestResolveProfileOptimizer(t *testing.T) {
	env := func(value string) func(string) string {
		return func(name string) string {
			if name != profileOptimizerEnv {
				t.Fatalf("read %s", name)
			}
			return value
		}
	}
	for _, tc := range []struct {
		name, flag, env   string
		version, source   string
		pinned, hasOption bool
	}{
		{"none", "", "", "", profileOptimizerSourceNone, false, false},
		{"flag", " 8 ", "9", "8", profileOptimizerSourceFlag, true, true},
		{"environment", "", "9", "9", profileOptimizerSourceEnvironment, true, true},
		{"moving alias", "latest_version", "", "latest_version", profileOptimizerSourceFlag, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveProfileOptimizer(tc.flag, env(tc.env))
			if err != nil {
				t.Fatal(err)
			}
			options := got.queryOptions()
			if got.Version != tc.version || got.Source != tc.source || got.pinned() != tc.pinned || (options != nil) != tc.hasOption ||
				(options != nil && options.GetOptimizerVersion() != tc.version) {
				t.Fatalf("got %+v pinned %v options %v", got, got.pinned(), options)
			}
		})
	}
	if _, err := resolveProfileOptimizer("8; DROP", env("")); err == nil || !strings.Contains(err.Error(), "--optimizer-version") {
		t.Fatalf("flag err = %v", err)
	}
	if _, err := resolveProfileOptimizer("", env("9 9")); err == nil || !strings.Contains(err.Error(), profileOptimizerEnv) {
		t.Fatalf("env err = %v", err)
	}
}

func TestProfileOptimizerHints(t *testing.T) {
	pair := func(baseline, candidate string) []preparedProfilePair {
		p, err := prepareProfilePair(profileWorkloadPair{CaseID: "c", Baseline: baseline, Candidate: candidate, Bindings: profileBindings{
			"id": {Type: json.RawMessage(`{"code":"INT64"}`), Value: json.RawMessage(`"1"`)},
		}}, true)
		if err != nil {
			t.Fatal(err)
		}
		return []preparedProfilePair{p}
	}
	pinned := profileOptimizerRequest{Version: "8", Source: profileOptimizerSourceFlag}
	for _, tc := range []struct {
		name, baseline, candidate string
		request                   profileOptimizerRequest
		want                      string
	}{
		{"no hint", "SELECT Id FROM T WHERE Id = @id", "SELECT Id FROM T WHERE Id = @id", pinned, ""},
		{"same hint", "@{OPTIMIZER_VERSION=8} SELECT Id FROM T WHERE Id = @id", "@{optimizer_version='8'} SELECT Id FROM T WHERE Id = @id", pinned, ""},
		{"table hint only", "SELECT Id FROM T@{FORCE_INDEX=_BASE_TABLE} WHERE Id = @id", "SELECT Id FROM T WHERE Id = @id", pinned, ""},
		{"conflict", "SELECT Id FROM T WHERE Id = @id", "@{OPTIMIZER_VERSION=9} SELECT Id FROM T WHERE Id = @id", pinned, "statement hint OPTIMIZER_VERSION=9 conflicts with the requested optimizer version 8"},
		{"dml conflict", "@{OPTIMIZER_VERSION=latest_version} UPDATE T SET A = 1 WHERE Id = @id", "UPDATE T SET A = 1 WHERE Id = @id", pinned, "OPTIMIZER_VERSION=latest_version conflicts"},
		{"unpinned keeps hint", "@{OPTIMIZER_VERSION=9} SELECT Id FROM T WHERE Id = @id", "SELECT Id FROM T WHERE Id = @id", profileOptimizerRequest{Source: profileOptimizerSourceNone}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.request.checkHints(pair(tc.baseline, tc.candidate))
			if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestProfileOptimizerObserver(t *testing.T) {
	load := func(version any) *loadedProfile {
		t.Helper()
		p, err := loadProfile(editProfileFixture(t, t.TempDir(), "select_base", func(_, stats map[string]any) {
			queryStats := stats["queryStats"].(map[string]any)
			if version == nil {
				delete(queryStats, "optimizer_version")
			} else {
				queryStats["optimizer_version"] = version
			}
		}))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	receipt := func(o *profileOptimizerObserver, probes bool) string {
		data, err := json.Marshal(o.receipt(probes))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	unpinned := newProfileOptimizerObserver(profileOptimizerRequest{Source: profileOptimizerSourceNone})
	for _, version := range []any{"9", 9.0} {
		if err := unpinned.observe(load(version)); err != nil {
			t.Fatal(err)
		}
	}
	if got := receipt(unpinned, false); got != `{"requested":{"version":"not_pinned","source":"none","statistics_package":"not_pinned","statistics_package_source":"none"},"effective":{"version":"9","statistics_package":"not_recorded","basis":"profile_query_stats"}}` {
		t.Fatalf("unpinned %s", got)
	}
	if err := unpinned.observe(load("8")); err != nil {
		t.Fatal(err)
	}
	if got := receipt(unpinned, true); !strings.Contains(got, `"effective":{"version":"mixed"`) ||
		!strings.Contains(got, `"commit_probes":{"version_sent":"not_pinned","statistics_package_sent":"not_pinned","effective":"not_recorded"}`) {
		t.Fatalf("mixed %s", got)
	}

	pinned := newProfileOptimizerObserver(profileOptimizerRequest{Version: "8", Source: profileOptimizerSourceFlag})
	if err := pinned.observe(load("8")); err != nil {
		t.Fatal(err)
	}
	if err := pinned.observe(load("9")); err == nil || !strings.Contains(err.Error(), "PROFILE reported optimizer version 9, but 8 was requested") {
		t.Fatalf("err = %v", err)
	}

	missing := newProfileOptimizerObserver(profileOptimizerRequest{Version: "8", Source: profileOptimizerSourceEnvironment})
	for _, version := range []any{"8", nil} {
		if err := missing.observe(load(version)); err != nil {
			t.Fatal(err)
		}
	}
	if got := receipt(missing, true); got != `{"requested":{"version":"8","source":"environment","statistics_package":"not_pinned","statistics_package_source":"none"},"effective":{"version":"not_recorded","statistics_package":"not_recorded","basis":"profile_query_stats"},"commit_probes":{"version_sent":"8","statistics_package_sent":"not_pinned","effective":"not_recorded"}}` {
		t.Fatalf("missing %s", got)
	}
	var none *profileOptimizerObserver
	if err := none.observe(load("9")); err != nil {
		t.Fatal(err)
	}
}

func TestProfileWriterSendsOptimizerVersion(t *testing.T) {
	pair := seededUpdatePair(t, "UPDATE Logs SET Tag='x' WHERE Note=@note")
	api := &fakeProfileWriteAPI{result: profileFixtureResultSet(t, "update_base", nil)}
	request := profileOptimizerRequest{Version: "8", Source: profileOptimizerSourceFlag}
	writer := &profileWriter{api: api, session: "s", options: request.queryOptions()}
	if _, err := writer.capture(t.Context(), pair, pair.Baseline, "", ""); err != nil {
		t.Fatal(err)
	}
	if got := api.requests[0].GetQueryOptions().GetOptimizerVersion(); got != "8" {
		t.Fatalf("optimizer version %q", got)
	}
	api = &fakeProfileWriteAPI{result: profileFixtureResultSet(t, "update_base", nil)}
	writer = &profileWriter{api: api, session: "s"}
	if _, err := writer.capture(t.Context(), pair, pair.Baseline, "", ""); err != nil {
		t.Fatal(err)
	}
	if api.requests[0].GetQueryOptions() != nil {
		t.Fatalf("unpinned request options %v", api.requests[0].GetQueryOptions())
	}
}

func TestProfileComparisonCommitStatsEncoding(t *testing.T) {
	for _, tc := range []struct {
		name       string
		comparison profileComparison
		want, not  string
	}{
		{"read", profileComparison{CaseID: "r"}, "", `"commit_stats`},
		{"skipped", profileComparison{CaseID: "w", CommitStatsSkipReason: profileCommitStatsSkipExecutedDMLDiffers},
			`"commit_stats_skip_reason":"executed_dml_differs","commit_stats":null`, ""},
		{"measured", profileComparison{CaseID: "w", CommitStats: &profileCommitStats{AffectedRows: 1}}, `"commit_stats":{"executed_sql_sha256":""`, "skip_reason"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(profileBatchComparison{Comparisons: []profileComparison{tc.comparison}})
			if err != nil {
				t.Fatal(err)
			}
			s := string(data)
			if (tc.want != "" && !strings.Contains(s, tc.want)) || (tc.not != "" && strings.Contains(s, tc.not)) {
				t.Fatalf("%s", s)
			}
			var back profileBatchComparison
			if err := json.Unmarshal(data, &back); err != nil || back.Comparisons[0].CommitStatsSkipReason != tc.comparison.CommitStatsSkipReason {
				t.Fatalf("round trip %v %+v", err, back)
			}
		})
	}
}

// Every rejection below happens before a runtime is selected; a cold start
// would need Docker.
func TestProfileOptimizerAndPolicyRejections(t *testing.T) {
	dir := t.TempDir()
	path := func(name, body string) string {
		p := filepath.Join(dir, name)
		writeTestFile(t, p, body)
		return p
	}
	const table = "CREATE TABLE T (Id INT64 NOT NULL, A INT64, B STRING(MAX)) PRIMARY KEY (Id)"
	seed := path("seed.json", `{"version":"v1alpha1","seed":["INSERT INTO T (Id, A, B) VALUES (1, 1, 'b')"],"seed_check":{"sql":"SELECT COUNT(*) FROM T"}}`)
	single := path("single.json", `{"version":"v1alpha1","ddl":["`+table+`"],"seed":[]}`)
	base := path("base.sql", table+";")
	cand := path("cand.sql", table+";\nCREATE INDEX ByA ON T(A);")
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
	const hinted = "@{OPTIMIZER_VERSION=9} UPDATE T SET A = A + 1 WHERE Id = @id"
	read := [2]string{"SELECT B FROM T WHERE Id = @id", "SELECT B FROM T WHERE Id = @id"}
	differs := [2]string{update, "UPDATE T SET A = A + 2 WHERE Id = @id"}
	pair := []string{"--fixture", seed, "--baseline-ddl", base, "--candidate-ddl", cand}
	for _, tc := range []struct {
		name string
		args []string
		env  string
		want string
	}{
		{"optimizer offline", []string{"--baseline", "a.json", "--candidate", "b.json", "--optimizer-version", "8"}, "", "--optimizer-version requires --capture with --fixture or --database"},
		{"runtime targets with database", []string{"--capture", workload(read), "--database", "projects/p/instances/i/databases/d", "--runtime-targets", "targets.json"}, "", "--runtime-targets requires --capture and --fixture"},
		{"runtime targets offline", []string{"--baseline", "a.json", "--candidate", "b.json", "--runtime-targets", "targets.json"}, "", "--runtime-targets requires --capture and --fixture"},
		{"invalid optimizer", append([]string{"--capture", workload(read), "--optimizer-version", "8 9"}, pair...), "", "not a valid optimizer version"},
		{"invalid environment optimizer", append([]string{"--capture", workload(read)}, pair...), "9 9", "SPANNER_OPTIMIZER_VERSION"},
		{"single hint conflict", []string{"--fixture", single, "--capture", workload([2]string{hinted, update}), "--optimizer-version", "8"}, "", "pair 1: statement hint OPTIMIZER_VERSION=9 conflicts"},
		{"pair hint conflict from environment", append([]string{"--capture", workload(read, [2]string{update, hinted})}, pair...), "8", "pair 2: statement hint OPTIMIZER_VERSION=9 conflicts with the requested optimizer version 8"},
		{"policy without measure", append([]string{"--capture", workload(update2(update)), "--commit-stats-policy", "eligible"}, pair...), "", "--commit-stats-policy requires --measure-commit-stats"},
		{"unknown policy", append([]string{"--capture", workload(update2(update)), "--measure-commit-stats", "--commit-stats-policy", "best_effort"}, pair...), "", `unsupported --commit-stats-policy "best_effort"`},
		{"strict names the policy", append([]string{"--capture", workload(read, differs), "--measure-commit-stats", "--commit-stats-policy", "strict"}, pair...), "", "pair 2: --measure-commit-stats requires the same executed DML on both sides; use --commit-stats-policy=eligible"},
		{"eligible reads only", append([]string{"--capture", workload(read), "--measure-commit-stats", "--commit-stats-policy", "eligible"}, pair...), "", "at least one INSERT, UPDATE or DELETE pair"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SPANNER_EMULATOR_HOST", "")
			t.Setenv(profileOptimizerEnv, tc.env)
			var out bytes.Buffer
			err := run(append([]string{"profile-compare"}, tc.args...), &out, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func update2(sql string) [2]string { return [2]string{sql, sql} }

// The registry reaches the pin resolver of both seeded modes; the resolver
// stops the run before anything starts.
func TestProfileSeededRuntimeTargets(t *testing.T) {
	t.Setenv("SPANNER_EMULATOR_HOST", "")
	dir := t.TempDir()
	path := func(name, body string) string {
		p := filepath.Join(dir, name)
		writeTestFile(t, p, body)
		return p
	}
	const table = "CREATE TABLE T (Id INT64 NOT NULL, A INT64) PRIMARY KEY (Id)"
	single := path("single.json", `{"version":"v1alpha1","ddl":["`+table+`"],"seed":[]}`)
	shared := path("shared.json", `{"version":"v1alpha1","seed":[],"seed_check":{"sql":"SELECT COUNT(*) FROM T"}}`)
	ddl := path("t.sql", table+";")
	work := path("work.json", `{"version":"v1alpha1","pairs":[{"case_id":"c","baseline_sql":"SELECT A FROM T","candidate_sql":"SELECT A FROM T","bindings":{}}]}`)
	var registries []string
	deps := defaultProfileSeededDeps()
	deps.Runtime.ResolveImage = func(registry, kind, _, platform string) (string, error) {
		registries = append(registries, registry+" "+kind)
		return "", fmt.Errorf("stop")
	}
	deps.Runtime.NewColdStartRuntime = func(string) (spanemuboost.RuntimeHandle, error) {
		t.Fatal("started a runtime")
		return nil, nil
	}
	if _, err := captureSeededProfiles(t.Context(), profileSeededOptions{FixturePath: single, WorkloadPath: work, RuntimeTargets: "a.json"}, deps); err == nil || !strings.Contains(err.Error(), "stop") {
		t.Fatalf("single err = %v", err)
	}
	if _, err := captureSchemaPairProfiles(t.Context(), profileSchemaPairOptions{FixturePath: shared, WorkloadPath: work, BaselineDDL: ddl, CandidateDDL: ddl, RuntimeTargets: "b.json"}, deps); err == nil || !strings.Contains(err.Error(), "stop") {
		t.Fatalf("pair err = %v", err)
	}
	if got := strings.Join(registries, ","); got != "a.json omni,b.json omni" {
		t.Fatalf("registries %q", got)
	}
}

// Under the eligible policy, a workload whose DML pairs all differ passes
// validation and reaches the runtime; the resolver stops it there.
func TestProfileEligibleAllIneligibleReachesRuntime(t *testing.T) {
	t.Setenv("SPANNER_EMULATOR_HOST", "")
	dir := t.TempDir()
	path := func(name, body string) string {
		p := filepath.Join(dir, name)
		writeTestFile(t, p, body)
		return p
	}
	const table = "CREATE TABLE T (Id INT64 NOT NULL, A INT64) PRIMARY KEY (Id)"
	shared := path("shared.json", `{"version":"v1alpha1","seed":[],"seed_check":{"sql":"SELECT COUNT(*) FROM T"}}`)
	ddl := path("t.sql", table+";")
	work := path("work.json", `{"version":"v1alpha1","pairs":[
	 {"case_id":"hint","baseline_sql":"@{OPTIMIZER_VERSION=8} UPDATE T SET A = 1 WHERE Id = @id","candidate_sql":"UPDATE T SET A = 1 WHERE Id = @id","bindings":{"id":{"type":{"code":"INT64"},"value":"1"}}},
	 {"case_id":"read","baseline_sql":"SELECT A FROM T","candidate_sql":"SELECT A FROM T","bindings":{}}]}`)
	deps := defaultProfileSeededDeps()
	deps.Runtime.ResolveImage = func(string, string, string, string) (string, error) { return "", fmt.Errorf("stop") }
	opts := profileSchemaPairOptions{FixturePath: shared, WorkloadPath: work, BaselineDDL: ddl, CandidateDDL: ddl, MeasureCommitStats: true}
	if _, err := captureSchemaPairProfiles(t.Context(), opts, deps); err == nil || !strings.Contains(err.Error(), "pair 1: --measure-commit-stats requires the same executed DML") {
		t.Fatalf("strict err = %v", err)
	}
	opts.CommitStatsPolicy = profileCommitStatsEligible
	if _, err := captureSchemaPairProfiles(t.Context(), opts, deps); err == nil || err.Error() != "resolve Omni runtime pin for linux/"+deps.Runtime.HostGOARCH+": stop" {
		t.Fatalf("eligible err = %v", err)
	}
}
