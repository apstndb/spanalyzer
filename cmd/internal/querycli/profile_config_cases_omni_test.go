//go:build integration && omni

package querycli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/apstndb/spanemuboost"
)

// TestIntegrationProfileConfigCasesOnOmni runs registered config targets, a
// read and a DML update write, as the schema-pair workload with explicit
// case values, a pinned optimizer version and commit probes.
func TestIntegrationProfileConfigCasesOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	seed := spanemuboost.SetupClients(t, runtime, spanemuboost.EnableDatabaseAutoConfigOnly(), spanemuboost.WithRandomDatabaseID(), spanemuboost.ForceSchemaTeardown())
	endpoint := spanemuboost.Endpoint{Backend: spanemuboost.BackendOmni, URI: seed.URI(), ProjectID: seed.ProjectID, InstanceID: seed.InstanceID}
	t.Setenv("SPANNER_EMULATOR_HOST", "")
	deps := defaultProfileSeededDeps()
	deps.Runtime.NewColdStartRuntime = func(string) (spanemuboost.RuntimeHandle, error) {
		return spanemuboost.NewAttachedRuntime(endpoint)
	}

	dir, config := profileConfigFixture(t)
	fixture := filepath.Join(dir, "fixture.json")
	writeTestFile(t, fixture, `{"version":"v1alpha1",
	 "seed":["INSERT INTO Samples (Id, Seq, Payload) SELECT n, MOD(n, 10), CONCAT('p-', CAST(n AS STRING)) FROM UNNEST(GENERATE_ARRAY(1, 40)) AS n"],
	 "seed_check":{"sql":"SELECT Id, Seq, Payload FROM Samples"}}`)
	cases := filepath.Join(dir, "cases.json")
	writeTestFile(t, cases, `{"version":"v1alpha1","cases":[
	 {"case_id":"payload-seq-3","target":"query/Payload","values":{"seq":"3"}},
	 {"case_id":"filtered-without-payload","target":"query/Filtered/variant/KG5vbmUp","values":{"min":"7"}},
	 {"case_id":"relabel-5","target":"write/Relabel","values":{"Id":"5","Payload":"changed"}}]}`)
	covering := filepath.Join(dir, "covering.sql")
	writeTestFile(t, covering, planCompareBaseDDL+"\nCREATE INDEX BySeqCovering ON Samples(Seq) STORING (Payload);")
	captured, err := captureSchemaProfileComparisons(t.Context(), profileSchemaPairOptions{
		BaselineDDL: filepath.Join(dir, "base.sql"), FixturePath: fixture,
		Config:             &profileConfigInput{ConfigPath: config, Catalog: "app", CasesPath: cases},
		MeasureCommitStats: true, Optimizer: profileOptimizerRequest{Version: "8", Source: profileOptimizerSourceFlag},
	}, []string{filepath.Join(dir, "indexed.sql"), covering}, deps)
	if err != nil {
		t.Fatal(err)
	}
	matrix, ok := captured.(profileSchemaMatrixReport)
	if !ok || matrix.Mode != profileSchemaMatrixMode || len(matrix.Candidates) != 2 {
		t.Fatalf("matrix output %+v", captured)
	}
	for i, report := range matrix.Candidates {
		candidatePath := []string{filepath.Join(dir, "indexed.sql"), covering}[i]
		ddlDigest, err := planReportFileDigest(candidatePath)
		if err != nil {
			t.Fatal(err)
		}
		if report.Schemas.Candidate.DDLSHA256 != ddlDigest ||
			report.Fixture.SeedCheck.RowsSHA256 != matrix.Candidates[0].Fixture.SeedCheck.RowsSHA256 {
			t.Fatalf("candidate %d schema or seed receipt changed", i+1)
		}
	}
	report := matrix.Candidates[0]
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("SPANALYZER_PROFILE_OPTIMIZER_EVIDENCE"); dir != "" {
		writeTestFile(t, filepath.Join(dir, "profile-config-cases-report.json"), string(data))
	}
	if report.Config == nil || len(report.Config.Targets) != 3 || report.Config.Targets[2].TargetID != "write/Relabel" ||
		report.Optimizer == nil || report.Optimizer.Effective.Version != "8" || report.Mode != profileSchemaPairMode {
		t.Fatalf("receipts %s", data)
	}
	byCase := map[string]profileComparison{}
	for _, c := range report.Comparisons {
		byCase[c.CaseID] = c
	}
	if c := byCase["payload-seq-3"]; c.ResultRows != 4 || c.Baseline.RowsScanned.GetStringValue() != "40" || c.Candidate.RowsScanned.GetStringValue() == "40" {
		t.Errorf("payload read %+v %+v", c.Baseline, c.Candidate)
	}
	if c := byCase["filtered-without-payload"]; c.ResultRows != 8 {
		t.Errorf("filtered rows %d", c.ResultRows)
	}
	// Payload is not indexed, so the update maintains no index entry.
	if c := byCase["relabel-5"].CommitStats; c == nil || c.AffectedRows != 1 || c.CandidateMinusBaseline == nil || *c.CandidateMinusBaseline != 0 {
		t.Errorf("relabel commit stats %+v", c)
	}
}
