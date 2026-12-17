//go:build integration && omni

package querycli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/admin/database/apiv1/databasepb"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/api/iterator"
)

// TestIntegrationProfileOptimizerAndCommitPolicyOnOmni pins an optimizer
// version that differs from the runtime default and runs a schema pair whose
// workload mixes a read, a DML pair with the same executed SQL and one whose
// sides differ. The eligible policy probes only the former. A single-fixture
// run takes its version from SPANNER_OPTIMIZER_VERSION, and a run without a
// version records the runtime default.
func TestIntegrationProfileOptimizerAndCommitPolicyOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	seed := spanemuboost.SetupClients(t, runtime, spanemuboost.EnableDatabaseAutoConfigOnly(), spanemuboost.WithRandomDatabaseID(), spanemuboost.ForceSchemaTeardown())
	endpoint := spanemuboost.Endpoint{Backend: spanemuboost.BackendOmni, URI: seed.URI(), ProjectID: seed.ProjectID, InstanceID: seed.InstanceID}
	t.Setenv("SPANNER_EMULATOR_HOST", "")
	t.Setenv(profileOptimizerEnv, "")
	databases := func() []string {
		var names []string
		it := seed.DatabaseClient.ListDatabases(t.Context(), &databasepb.ListDatabasesRequest{Parent: seed.InstancePath()})
		for {
			db, err := it.Next()
			if err == iterator.Done {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, db.GetName())
		}
		slices.Sort(names)
		return names
	}
	before := databases()
	deps := defaultProfileSeededDeps()
	deps.Runtime.NewColdStartRuntime = func(string) (spanemuboost.RuntimeHandle, error) {
		return spanemuboost.NewAttachedRuntime(endpoint)
	}

	dir := t.TempDir()
	write := func(name string, value any) string {
		path := filepath.Join(dir, name)
		if s, ok := value.(string); ok {
			writeTestFile(t, path, s)
			return path
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, string(data))
		return path
	}
	const table = "CREATE TABLE T (Id INT64 NOT NULL, A INT64 NOT NULL, B STRING(MAX)) PRIMARY KEY (Id)"
	baseline := write("baseline.sql", table+";\n")
	candidate := write("candidate.sql", table+";\nCREATE INDEX ByA ON T(A);\n")
	seedRows := "INSERT INTO T (Id, A, B) SELECT n, n, CONCAT('b-', CAST(n AS STRING)) FROM UNNEST(GENERATE_ARRAY(1, 50)) AS n"
	fixture := write("fixture.json", map[string]any{
		"version": "v1alpha1", "seed": []string{seedRows},
		"seed_check": map[string]any{"sql": "SELECT Id, A, B FROM T"},
	})
	pair := func(caseID, baselineSQL, candidateSQL, param, value string) map[string]any {
		return map[string]any{
			"case_id": caseID, "baseline_sql": baselineSQL, "candidate_sql": candidateSQL,
			"bindings": map[string]any{param: map[string]any{"type": map[string]string{"code": "INT64"}, "value": value}},
		}
	}
	workload := write("workload.json", map[string]any{"version": "v1alpha1", "pairs": []any{
		pair("read-by-a", "SELECT Id, B FROM T WHERE A = @a", "SELECT Id, B FROM T WHERE A = @a", "a", "21"),
		pair("update-same", "UPDATE T SET A = A + 1000 WHERE Id = @id", "UPDATE T SET A = A + 1000 WHERE Id = @id", "id", "7"),
		// The sides write different values, so one commit per schema would
		// not measure the same write.
		pair("update-differs", "UPDATE T SET B = 'x' WHERE Id = @id", "UPDATE T SET B = 'y' WHERE Id = @id", "id", "8"),
		// A matching hint is allowed with a pinned request.
		pair("delete-hinted", "@{OPTIMIZER_VERSION=8} DELETE FROM T WHERE Id = @id", "@{OPTIMIZER_VERSION=8} DELETE FROM T WHERE Id = @id", "id", "9"),
	}})
	opts := profileSchemaPairOptions{
		FixturePath: fixture, WorkloadPath: workload, BaselineDDL: baseline, CandidateDDL: candidate,
		MeasureCommitStats: true, CommitStatsPolicy: profileCommitStatsEligible,
		Optimizer: profileOptimizerRequest{Version: "8", Source: profileOptimizerSourceFlag},
	}
	report, err := captureSchemaPairProfiles(t.Context(), opts, deps)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("SPANALYZER_PROFILE_OPTIMIZER_EVIDENCE"); dir != "" {
		writeTestFile(t, filepath.Join(dir, "profile-optimizer-eligible-report.json"), string(data))
	}
	if got := report.Optimizer; got == nil || got.Requested.Version != "8" || got.Requested.Source != profileOptimizerSourceFlag ||
		got.Effective.Version != "8" || got.CommitProbes == nil || got.CommitProbes.VersionSent != "8" {
		t.Fatalf("optimizer %+v", got)
	}
	if check := report.Fixture.SeedCheck; check == nil || check.Rows != 50 || !check.UnchangedAfterWorkload {
		t.Fatalf("seed %+v", check)
	}
	byCase := map[string]profileComparison{}
	for _, comparison := range report.Comparisons {
		byCase[comparison.CaseID] = comparison
	}
	if c := byCase["read-by-a"]; c.CommitStats != nil || c.CommitStatsSkipReason != "" || c.ResultRows != 1 {
		t.Errorf("read %+v", c)
	}
	for _, id := range []string{"update-same", "delete-hinted"} {
		c := byCase[id]
		if c.CommitStatsSkipReason != "" || c.CommitStats == nil || c.CommitStats.AffectedRows != 1 || c.CommitStats.CandidateMinusBaseline == nil ||
			*c.CommitStats.CandidateMinusBaseline <= 0 {
			t.Errorf("%s commit stats %+v skip %q", id, c.CommitStats, c.CommitStatsSkipReason)
		}
	}
	differs := byCase["update-differs"]
	if differs.CommitStats != nil || differs.CommitStatsSkipReason != profileCommitStatsSkipExecutedDMLDiffers ||
		differs.AffectedRows == nil || *differs.AffectedRows != 1 || differs.Baseline.SQLSHA256 == differs.Candidate.SQLSHA256 {
		t.Errorf("update-differs %+v", differs)
	}
	if !strings.Contains(string(data), `"commit_stats_skip_reason": "executed_dml_differs",
      "commit_stats": null`) {
		t.Errorf("skipped pair is not encoded with a null commit_stats:\n%s", data)
	}

	// The strict default still rejects the mixed workload before a runtime.
	strict := opts
	strict.CommitStatsPolicy = ""
	if _, err := captureSchemaPairProfiles(t.Context(), strict, deps); err == nil || !strings.Contains(err.Error(), "pair 3: --measure-commit-stats requires the same executed DML") {
		t.Fatalf("strict err = %v", err)
	}

	// With every DML pair ineligible, the eligible policy still captures
	// each PROFILE, probes nothing and reports why.
	allDiffer := opts
	allDiffer.WorkloadPath = write("all-differ.json", map[string]any{"version": "v1alpha1", "pairs": []any{
		pair("hint-switch", "@{OPTIMIZER_VERSION=8} UPDATE T SET A = A + 1000 WHERE Id = @id", "UPDATE T SET A = A + 1000 WHERE Id = @id", "id", "11"),
		pair("update-differs", "UPDATE T SET B = 'x' WHERE Id = @id", "UPDATE T SET B = 'y' WHERE Id = @id", "id", "12"),
	}})
	report, err = captureSchemaPairProfiles(t.Context(), allDiffer, deps)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range report.Comparisons {
		if c.CommitStats != nil || c.CommitStatsSkipReason != profileCommitStatsSkipExecutedDMLDiffers || c.AffectedRows == nil || *c.AffectedRows != 1 {
			t.Errorf("all-ineligible %s: %+v", c.CaseID, c)
		}
	}
	if report.Optimizer == nil || report.Optimizer.CommitProbes != nil || report.Optimizer.Effective.Version != "8" {
		t.Errorf("all-ineligible optimizer %+v", report.Optimizer)
	}

	// A single fixture takes its version from the environment.
	single := write("single.json", map[string]any{"version": "v1alpha1", "ddl": []string{table}, "seed": []string{seedRows}})
	singleWork := write("single-work.json", map[string]any{"version": "v1alpha1", "pairs": []any{
		pair("read", "SELECT Id FROM T WHERE A = @a", "SELECT Id FROM T@{FORCE_INDEX=_BASE_TABLE} WHERE A = @a", "a", "3"),
		pair("update", "UPDATE T SET B = 'z' WHERE Id = @id", "UPDATE T SET B = 'z' WHERE Id = @id", "id", "3"),
	}})
	t.Setenv(profileOptimizerEnv, "8")
	request, err := resolveProfileOptimizer("", os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	report, err = captureSeededProfiles(t.Context(), profileSeededOptions{FixturePath: single, WorkloadPath: singleWork, Optimizer: request}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if got := report.Optimizer; got == nil || got.Requested.Version != "8" || got.Requested.Source != profileOptimizerSourceEnvironment ||
		got.Effective.Version != "8" || got.CommitProbes != nil {
		t.Fatalf("environment optimizer %+v", got)
	}

	// Without a version, the runtime default is recorded.
	t.Setenv(profileOptimizerEnv, "")
	report, err = captureSeededProfiles(t.Context(), profileSeededOptions{FixturePath: single, WorkloadPath: singleWork, Optimizer: profileOptimizerRequest{Source: profileOptimizerSourceNone}}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if got := report.Optimizer; got == nil || got.Requested.Version != "not_pinned" || got.Effective.Version == "8" ||
		got.Effective.Version == "not_recorded" || got.Effective.Version == "mixed" {
		t.Fatalf("default optimizer %+v", got)
	}
	t.Logf("runtime default optimizer version %s", report.Optimizer.Effective.Version)

	if after := databases(); !slices.Equal(before, after) {
		t.Fatalf("databases before %v, after %v", before, after)
	}
}
