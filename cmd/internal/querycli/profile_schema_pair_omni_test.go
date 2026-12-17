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

// TestIntegrationProfileSchemaPairOnOmni runs one workload against a table
// without and with a secondary index on A, using the production database
// path. The cold-start constructor attaches to the test endpoint so that the
// database list shows every PROFILE and probe database is dropped after
// success, a seed that differs across schemas, and a seed that fails.
func TestIntegrationProfileSchemaPairOnOmni(t *testing.T) {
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
	seedRows := "INSERT INTO T (Id, A, B) SELECT n, n, CONCAT('b-', CAST(n AS STRING)) FROM UNNEST(GENERATE_ARRAY(1, 100)) AS n"
	fixture := write("fixture.json", map[string]any{
		"version": "v1alpha1", "seed": []string{seedRows},
		"seed_check": map[string]any{"sql": "SELECT Id, A, B FROM T"},
	})
	pair := func(caseID, sql, param, value string) map[string]any {
		return map[string]any{
			"case_id": caseID, "baseline_sql": sql, "candidate_sql": sql,
			"bindings": map[string]any{param: map[string]any{"type": map[string]string{"code": "INT64"}, "value": value}},
		}
	}
	workload := write("workload.json", map[string]any{"version": "v1alpha1", "pairs": []any{
		pair("read-by-a", "@{OPTIMIZER_VERSION=9} SELECT Id, B FROM T WHERE A = @a", "a", "42"),
		pair("update-indexed-key", "@{OPTIMIZER_VERSION=9} UPDATE T SET A = A + 1000 WHERE Id = @id", "id", "7"),
		pair("update-unindexed", "@{OPTIMIZER_VERSION=9} UPDATE T SET B = 'changed' WHERE Id = @id", "id", "7"),
		pair("delete-returning", "@{OPTIMIZER_VERSION=9} DELETE FROM T WHERE Id = @id THEN RETURN Id, A", "id", "9"),
	}})
	opts := profileSchemaPairOptions{
		FixturePath: fixture, WorkloadPath: workload, BaselineDDL: baseline, CandidateDDL: candidate,
		Schedule: &profileSchedule{Warmup: 1, Repeat: 2, Order: profileAlternatingOrder}, MeasureCommitStats: true,
	}
	report, err := captureSchemaPairProfiles(t.Context(), opts, deps)
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("SPANALYZER_PROFILE_SCHEMA_EVIDENCE"); dir != "" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dir, "profile-schema-pair-report.json"), string(data))
	}
	check := report.Fixture.SeedCheck
	if report.Mode != profileSchemaPairMode || report.Schemas == nil || report.Schemas.Baseline.DDLSHA256 == report.Schemas.Candidate.DDLSHA256 ||
		report.Schemas.Baseline.DDLStatements != 1 || report.Schemas.Candidate.DDLStatements != 2 ||
		check == nil || check.Rows != 100 || check.EqualAcrossSchemas == nil || !*check.EqualAcrossSchemas || !check.UnchangedAfterWorkload ||
		report.ReadTimestamp != nil || report.ReadTimestamps == nil || report.ReadTimestamps.Baseline == nil || report.ReadTimestamps.Candidate == nil {
		t.Fatalf("receipts %+v %+v %+v", report.Schemas, report.Fixture, report.ReadTimestamps)
	}
	byCase := map[string]profileComparison{}
	for _, comparison := range report.Comparisons {
		byCase[comparison.CaseID] = comparison
		if comparison.FixtureComparison != "different" || len(comparison.Samples) != 2 {
			t.Errorf("%s: fixture %q, %d samples", comparison.CaseID, comparison.FixtureComparison, len(comparison.Samples))
		}
		stats := "-"
		if c := comparison.CommitStats; c != nil {
			data, _ := json.Marshal(c) // a plain struct of strings and integers always encodes
			stats = string(data)
		}
		t.Logf("%s %s rows %d affected %s scanned %v vs %v commit %s", comparison.CaseID, comparison.Equivalence, comparison.ResultRows,
			profileCountLabel(comparison.AffectedRows), comparison.SampleSummary.Baseline.RowsScanned.Median, comparison.SampleSummary.Candidate.RowsScanned.Median, stats)
	}
	// The index changes how rows are found: the baseline scans the table.
	read := byCase["read-by-a"]
	if read.ResultRows != 1 || read.CommitStats != nil || read.SampleSummary.Baseline.RowsScanned.Median.String() != "100" ||
		read.SampleSummary.Candidate.RowsScanned.Median.String() == "100" {
		t.Errorf("read-by-a: %+v", read.SampleSummary)
	}
	// CommitStats counts index entries: changing the indexed key adds
	// maintenance, changing an unindexed column adds none, and deleting a
	// row removes its index entry too.
	for _, tc := range []struct {
		caseID   string
		affected int64
		positive bool
	}{{"update-indexed-key", 1, true}, {"update-unindexed", 1, false}, {"delete-returning", 1, true}} {
		c := byCase[tc.caseID].CommitStats
		if c == nil || c.AffectedRows != tc.affected || c.Baseline.MutationCount == nil || c.Candidate.MutationCount == nil || c.CandidateMinusBaseline == nil ||
			(*c.CandidateMinusBaseline > 0) != tc.positive || *c.CandidateMinusBaseline < 0 {
			t.Errorf("%s commit stats: %+v", tc.caseID, c)
		}
	}

	// A column default makes the seeded rows differ across schemas.
	differs := write("differs.json", map[string]any{
		"version": "v1alpha1", "seed": []string{seedRows}, "seed_check": map[string]any{"sql": "SELECT * FROM T"},
	})
	withDefault := write("default.sql", "CREATE TABLE T (Id INT64 NOT NULL, A INT64 NOT NULL, B STRING(MAX), C STRING(MAX) DEFAULT ('d')) PRIMARY KEY (Id);\n")
	failing := opts
	failing.FixturePath, failing.CandidateDDL = differs, withDefault
	if report, err := captureSchemaPairProfiles(t.Context(), failing, deps); err == nil || !strings.Contains(err.Error(), "seed check differs across schemas") || report.Comparisons != nil {
		t.Fatalf("seed differs: %v, %+v", err, report)
	}
	// The seed violates a candidate-only constraint.
	constrained := write("constrained.sql", "CREATE TABLE T (Id INT64 NOT NULL, A INT64 NOT NULL, B STRING(MAX), CONSTRAINT SmallA CHECK (A < 50)) PRIMARY KEY (Id);\n")
	failing = opts
	failing.CandidateDDL = constrained
	if report, err := captureSchemaPairProfiles(t.Context(), failing, deps); err == nil || !strings.Contains(err.Error(), "candidate: create fixture database") || report.Comparisons != nil {
		t.Fatalf("seed fails on candidate: %v, %+v", err, report)
	}

	if after := databases(); !slices.Equal(before, after) {
		t.Fatalf("databases before %v, after %v", before, after)
	}
}
