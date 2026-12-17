//go:build integration && omni

package querycli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"cloud.google.com/go/spanner/admin/database/apiv1/databasepb"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/api/iterator"
)

// TestIntegrationProfileSchemaMatrixSharedBaselineOnOmni runs three
// candidates on one runtime. The first captures the baseline live and the
// others replay it. Each candidate commits a write probe and a Mutation API
// scenario, so the isolation control is that every later candidate's
// database still starts from the baseline seed and that the run drops every
// database it created.
func TestIntegrationProfileSchemaMatrixSharedBaselineOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	seed := spanemuboost.SetupClients(t, runtime, spanemuboost.EnableDatabaseAutoConfigOnly(), spanemuboost.WithRandomDatabaseID(), spanemuboost.ForceSchemaTeardown())
	endpoint := spanemuboost.Endpoint{Backend: spanemuboost.BackendOmni, URI: seed.URI(), ProjectID: seed.ProjectID, InstanceID: seed.InstanceID}
	t.Setenv("SPANNER_EMULATOR_HOST", "")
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
	runtimes := 0
	deps := defaultProfileSeededDeps()
	deps.Runtime.NewColdStartRuntime = func(string) (spanemuboost.RuntimeHandle, error) {
		runtimes++
		return spanemuboost.NewAttachedRuntime(endpoint)
	}

	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		writeTestFile(t, path, body)
		return path
	}
	const base = "CREATE TABLE Items (Id INT64 NOT NULL, Grp INT64, Label STRING(MAX)) PRIMARY KEY (Id);\n"
	baseline := write("baseline.sql", base)
	candidates := []string{
		write("by-grp.sql", base+"CREATE INDEX ItemsByGrp ON Items(Grp);\n"),
		write("by-grp-storing.sql", base+"CREATE INDEX ItemsByGrp ON Items(Grp) STORING (Label);\n"),
		write("by-label.sql", base+"CREATE INDEX ItemsByLabel ON Items(Label);\n"),
	}
	fixture := write("fixture.json", `{"version":"v1alpha1",
		"seed_commits":[
			["INSERT INTO Items (Id, Grp, Label) SELECT n, MOD(n, 5), CONCAT('l', CAST(n AS STRING)) FROM UNNEST(GENERATE_ARRAY(1, 51)) AS n"],
			["DELETE FROM Items WHERE Id=51"]
		],
		"seed_check":{"sql":"SELECT COUNT(*), SUM(Grp), COUNTIF(Label = CONCAT('l', CAST(Id AS STRING))) FROM Items","expected_rows":[["50","100","50"]]}}`)
	workload := write("workload.json", `{"version":"v1alpha1","pairs":[
		{"case_id":"read","baseline_sql":"SELECT Id, Label FROM Items WHERE Grp = @grp","candidate_sql":"SELECT Id, Label FROM Items WHERE Grp = @grp","bindings":{"grp":{"type":{"code":"INT64"},"value":"2"}}},
		{"case_id":"write","baseline_sql":"UPDATE Items SET Label = 'x' WHERE Grp = @grp","candidate_sql":"UPDATE Items SET Label = 'x' WHERE Grp = @grp","bindings":{"grp":{"type":{"code":"INT64"},"value":"3"}}}]}`)
	scenarios := write("scenarios.json", `{"version":"v1alpha1","scenarios":[{"case_id":"insert","mutations":[{"op":"insert","table":"Items","columns":["Id","Grp","Label"],"values":[["100","9","new"]]}]}]}`)
	schedule := &profileSchedule{Warmup: 1, Repeat: 2, Order: profileAlternatingOrder}
	opts := profileSchemaPairOptions{FixturePath: fixture, WorkloadPath: workload, BaselineDDL: baseline, Schedule: schedule,
		MeasureCommitStats: true, MutationScenariosPath: scenarios}
	result, err := captureSchemaProfileComparisons(t.Context(), opts, candidates, deps)
	if err != nil {
		t.Fatal(err)
	}
	matrix, ok := result.(profileSchemaMatrixReport)
	if !ok || len(matrix.Candidates) != 3 {
		t.Fatalf("report %T", result)
	}
	want := profileMatrixWork{Runtimes: 1, BaselineDatabases: 1, CandidateDatabases: 3,
		BaselineProfileExecutions: 6, CandidateProfileExecutions: 18,
		BaselineCommitProbes: 1, CandidateCommitProbes: 3, BaselineScenarioProbes: 1, CandidateScenarioProbes: 3}
	if runtimes != 1 || matrix.Work != want || matrix.TimingBoundary == "" {
		t.Fatalf("runtimes %d, work %+v", runtimes, matrix.Work)
	}
	first := matrix.Candidates[0]
	for i, report := range matrix.Candidates {
		mode := profileBaselineReused
		if i == 0 {
			mode = profileBaselineLiveInterleaved
		}
		if report.BaselineCapture == nil || report.BaselineCapture.Mode != mode || report.BaselineCapture.SourceCandidate != 1 {
			t.Errorf("candidate %d baseline capture %+v", i+1, report.BaselineCapture)
		}
		// Isolation control: earlier candidates committed a probe and a
		// scenario, yet every candidate database started from the seed.
		if report.Fixture.SeedStatements != 2 || report.Fixture.SeedCommitCount != 2 {
			t.Errorf("candidate %d seed groups %+v", i+1, report.Fixture)
		}
		check := report.Fixture.SeedCheck
		if check == nil || check.ExpectedRowsMatched == nil || !*check.ExpectedRowsMatched || !check.UnchangedAfterWorkload ||
			check.EqualAcrossSchemas == nil || !*check.EqualAcrossSchemas {
			t.Errorf("candidate %d seed %+v", i+1, check)
		}
		if report.Schemas.Candidate.IndexObservation == nil || report.Schemas.Candidate.IndexObservation.Status != profileIndexObservationObserved {
			t.Errorf("candidate %d index observation %+v", i+1, report.Schemas.Candidate.IndexObservation)
		}
		for n, comparison := range report.Comparisons {
			// A replayed baseline repeats the recorded baseline metrics.
			if i > 0 && comparison.Baseline.RowsScanned.GetStringValue() != first.Comparisons[n].Baseline.RowsScanned.GetStringValue() {
				t.Errorf("candidate %d pair %d baseline rows_scanned differs from the recording", i+1, n+1)
			}
			for _, sample := range comparison.Samples {
				if (sample.First == "") != (i > 0) {
					t.Errorf("candidate %d pair %d round %d first %q", i+1, n+1, sample.Round, sample.First)
				}
			}
		}
		write := report.Comparisons[1]
		if write.AffectedRows == nil || *write.AffectedRows != 10 || write.CommitStats == nil || write.CommitStats.Baseline.MutationCount == nil {
			t.Fatalf("candidate %d write %+v", i+1, write)
		}
		if *write.CommitStats.Baseline.MutationCount != *first.Comparisons[1].CommitStats.Baseline.MutationCount {
			t.Errorf("candidate %d reused baseline probe %d, recorded %d", i+1, *write.CommitStats.Baseline.MutationCount, *first.Comparisons[1].CommitStats.Baseline.MutationCount)
		}
		if len(report.MutationScenarios) != 1 || report.MutationScenarios[0].Baseline.MutationCount == nil {
			t.Errorf("candidate %d scenarios %+v", i+1, report.MutationScenarios)
		}
	}
	if after := databases(); !slices.Equal(before, after) {
		t.Fatalf("databases before %v, after %v", before, after)
	}
}
