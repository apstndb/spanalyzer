//go:build integration && omni

package querycli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"cloud.google.com/go/spanner/admin/database/apiv1/databasepb"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/api/iterator"
)

// TestIntegrationProfileFixtureMatrixOnOmni runs one workload over two
// seeded distributions of the same table, a sparse one where 10 of 1,000
// rows match and a dense one where 900 match, first as a same-schema capture
// and then as a schema matrix with two candidate schemas. Each flow starts
// the runtime once. Every fixture gets fresh databases, the matrix shares its
// baseline only inside a fixture, and no database is left behind.
func TestIntegrationProfileFixtureMatrixOnOmni(t *testing.T) {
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
	starts := 0
	deps := defaultProfileSeededDeps()
	deps.Runtime.NewColdStartRuntime = func(string) (spanemuboost.RuntimeHandle, error) {
		starts++
		return spanemuboost.NewAttachedRuntime(endpoint)
	}

	dir := t.TempDir()
	write := func(name string, value any) string {
		path := filepath.Join(dir, name)
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, string(data))
		return path
	}
	const table = "CREATE TABLE Samples (Id INT64 NOT NULL, Seq INT64 NOT NULL, Payload STRING(100) NOT NULL) PRIMARY KEY (Id)"
	const index = "CREATE INDEX SamplesBySeq ON Samples(Seq)"
	seeds := map[string]string{
		"sparse": "INSERT INTO Samples (Id, Seq, Payload) SELECT n, n, 'original' FROM UNNEST(GENERATE_ARRAY(1, 1000)) AS n",
		"dense":  "INSERT INTO Samples (Id, Seq, Payload) SELECT n, IF(n <= 900, 991, 1), 'original' FROM UNNEST(GENERATE_ARRAY(1, 1000)) AS n",
	}
	matches := map[string]int{"sparse": 10, "dense": 900}
	check := map[string]any{"sql": "SELECT Id, Seq, Payload FROM Samples"}
	names := []string{"sparse", "dense"}
	var withDDL, shared []string
	for _, name := range names {
		withDDL = append(withDDL, write(name+"-ddl.json", map[string]any{"version": "v1alpha1", "ddl": []string{table, index}, "seed": []string{seeds[name]}, "seed_check": check}))
		shared = append(shared, write(name+".json", map[string]any{"version": "v1alpha1", "seed": []string{seeds[name]}, "seed_check": check}))
	}
	bound := map[string]any{"bound": map[string]any{"type": map[string]string{"code": "INT64"}, "value": "990"}}
	forced := write("forced.json", map[string]any{"version": "v1alpha1", "pairs": []any{map[string]any{
		"case_id":       "seq-range",
		"baseline_sql":  "SELECT Id, Seq, Payload FROM Samples@{FORCE_INDEX=_BASE_TABLE} WHERE Seq > @bound",
		"candidate_sql": "SELECT Id, Seq, Payload FROM Samples@{FORCE_INDEX=SamplesBySeq} WHERE Seq > @bound",
		"bindings":      bound,
	}}})
	schedule := &profileSchedule{Warmup: 1, Repeat: 2, Order: profileAlternatingOrder}

	// Same schema: forced base table against forced index in each fixture.
	deps.measurement = newProfileMeasurement(measurementFlags{jobs: 2, purpose: "work"}, len(withDDL))
	seeded := profileSeededOptions{WorkloadPath: forced, Schedule: schedule}
	result, err := captureProfileFixtureMatrix(t.Context(), deps, "", withDDL, prepareSeededFixtureRun(seeded, deps))
	if err != nil {
		t.Fatal(err)
	}
	matrix := result.(profileFixtureMatrixReport)
	if deps.measurement.Environment.PeakFixtures != 2 {
		t.Fatalf("fixtures did not overlap: %+v", deps.measurement)
	}
	for _, trial := range deps.measurement.Fixtures {
		if trial.Status != "completed" || len(trial.Databases) != 1 || trial.Databases[0].Closed == nil || !*trial.Databases[0].Closed {
			t.Fatalf("fixture not cleaned up: %+v", trial)
		}
	}
	for _, entry := range matrix.Fixtures {
		s := entry.Report.(profileBatchComparison).Comparisons[0].SampleSummary
		if s == nil || s.TimingOverlapOmitted != "concurrent_fixtures" || s.TimingOverlap != (profileTimingOverlap{}) {
			t.Fatalf("loaded ranges: %+v", s)
		}
	}
	deps.measurement = nil
	if starts != 1 || matrix.RuntimeStarts != 1 || len(matrix.Fixtures) != 2 || matrix.Fixtures[0].FixtureSHA256 == matrix.Fixtures[1].FixtureSHA256 {
		t.Fatalf("starts %d, report %+v", starts, matrix)
	}
	for i, entry := range matrix.Fixtures {
		report := entry.Report.(profileBatchComparison)
		c := report.Comparisons[0]
		seedCheck := report.Fixture.SeedCheck
		if entry.Ordinal != i+1 || report.Fixture.SHA256 != entry.FixtureSHA256 || seedCheck == nil || seedCheck.Rows != 1000 || !seedCheck.UnchangedAfterWorkload ||
			c.ResultRows != matches[names[i]] || c.ResultMultisetEqual == nil || !*c.ResultMultisetEqual {
			t.Errorf("%s: entry %+v, comparison %+v", names[i], entry.Ordinal, c)
		}
		// The base table scans every row in both data sets; the index scan
		// grows with the matching rows.
		if got := c.Baseline.RowsScanned.GetStringValue(); got != "1000" {
			t.Errorf("%s: base table rows_scanned %s", names[i], got)
		}
		t.Logf("%s: rows_scanned %s / %s", names[i], c.Baseline.RowsScanned.GetStringValue(), c.Candidate.RowsScanned.GetStringValue())
	}

	// Schema matrix: an unindexed baseline against two indexed candidates
	// with the same prepared baseline, in each fixture.
	starts = 0
	baseline := filepath.Join(dir, "baseline.sql")
	writeTestFile(t, baseline, table+";")
	candidates := []string{filepath.Join(dir, "indexed.sql"), filepath.Join(dir, "storing.sql")}
	writeTestFile(t, candidates[0], table+";\n"+index+";")
	writeTestFile(t, candidates[1], table+";\n"+index+" STORING (Payload);")
	plain := write("plain.json", map[string]any{"version": "v1alpha1", "pairs": []any{map[string]any{
		"case_id":       "seq-range",
		"baseline_sql":  "SELECT Id, Seq, Payload FROM Samples WHERE Seq > @bound",
		"candidate_sql": "SELECT Id, Seq, Payload FROM Samples WHERE Seq > @bound",
		"bindings":      bound,
	}}})
	pairOptions := profileSchemaPairOptions{WorkloadPath: plain, BaselineDDL: baseline, Schedule: schedule}
	result, err = captureProfileFixtureMatrix(t.Context(), deps, "", shared, prepareSchemaFixtureRun(pairOptions, candidates, deps))
	if err != nil {
		t.Fatal(err)
	}
	matrix = result.(profileFixtureMatrixReport)
	if starts != 1 || len(matrix.Fixtures) != 2 || matrix.Fixtures[0].FixtureSHA256 == matrix.Fixtures[1].FixtureSHA256 {
		t.Fatalf("starts %d, report %+v", starts, matrix)
	}
	for i, entry := range matrix.Fixtures {
		inner := entry.Report.(profileSchemaMatrixReport)
		// The fixture matrix counts the shared runtime once; the nested
		// matrix borrows it.
		if inner.Work.Runtimes != 0 || inner.Work.BaselineDatabases != 1 || inner.Work.CandidateDatabases != 2 || len(inner.Candidates) != 2 {
			t.Fatalf("%s: work %+v", names[i], inner.Work)
		}
		for n, candidate := range inner.Candidates {
			c := candidate.Comparisons[0]
			mode := profileBaselineLiveInterleaved
			if n == 1 {
				mode = profileBaselineReused
			}
			if candidate.MatrixCandidate == nil || candidate.MatrixCandidate.Ordinal != n+1 || candidate.MatrixCandidate.DDLSHA256 != candidate.Schemas.Candidate.DDLSHA256 ||
				candidate.BaselineCapture == nil || candidate.BaselineCapture.Mode != mode {
				t.Errorf("%s candidate %d: %+v %+v", names[i], n+1, candidate.MatrixCandidate, candidate.BaselineCapture)
			}
			// Baseline reuse stays inside the fixture: its seed is this
			// fixture's data.
			if seedCheck := candidate.Fixture.SeedCheck; seedCheck == nil || candidate.Fixture.SHA256 != entry.FixtureSHA256 ||
				seedCheck.EqualAcrossSchemas == nil || !*seedCheck.EqualAcrossSchemas || c.ResultRows != matches[names[i]] {
				t.Errorf("%s candidate %d: fixture %+v, rows %d", names[i], n+1, candidate.Fixture, c.ResultRows)
			}
			overlap := c.SampleSummary.TimingOverlap
			if replayed := n == 1; replayed != (overlap.ElapsedTimeMS == nil && overlap.CPUTimeMS == nil) {
				t.Errorf("%s candidate %d: timing_overlap %+v", names[i], n+1, overlap)
			}
		}
	}
	if after := databases(); !slices.Equal(before, after) {
		t.Fatalf("databases before %v, after %v", before, after)
	}
}
