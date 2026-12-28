//go:build integration && omni

package querycli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/admin/database/apiv1/databasepb"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/api/iterator"
)

// TestIntegrationProfileSeededCaptureOnOmni runs seeded captures with the
// production fixture database path. The cold-start constructor is replaced
// by an attachment to the test endpoint so that the database list can show
// every fixture database is dropped after success, a comparison mismatch and
// a failed seed.
func TestIntegrationProfileSeededCaptureOnOmni(t *testing.T) {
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
	starts := 0
	deps.Runtime.NewColdStartRuntime = func(string) (spanemuboost.RuntimeHandle, error) {
		starts++
		return spanemuboost.NewAttachedRuntime(endpoint)
	}

	dir := t.TempDir()
	write := func(name string, value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		writeTestFile(t, path, string(data))
		return path
	}
	ddl := []string{
		"CREATE TABLE Samples (Id INT64 NOT NULL, Seq INT64 NOT NULL, Payload STRING(MAX)) PRIMARY KEY (Id)",
		"CREATE INDEX SamplesBySeq ON Samples(Seq)",
	}
	fixture := write("fixture.json", map[string]any{
		"version": "v1alpha1", "ddl": ddl,
		"seed":       []string{"INSERT INTO Samples (Id, Seq, Payload) SELECT n, n, CONCAT('payload-', CAST(n AS STRING)) FROM UNNEST(GENERATE_ARRAY(1, 1000)) AS n"},
		"seed_check": map[string]any{"sql": "SELECT COUNT(*), SUM(Seq), COUNTIF(Payload = CONCAT('payload-', CAST(Id AS STRING))) FROM Samples", "expected_rows": [][]string{{"1000", "500500", "1000"}}},
	})
	pair := func(caseID, base, index, bound string) map[string]any {
		return map[string]any{
			"case_id": caseID, "baseline_sql": base, "candidate_sql": index,
			"bindings": map[string]any{"bound": map[string]any{"type": map[string]string{"code": "INT64"}, "value": bound}},
		}
	}
	forced := func(sql string) (string, string) {
		return strings.ReplaceAll(sql, "Samples ", "Samples@{FORCE_INDEX=_BASE_TABLE} "), strings.ReplaceAll(sql, "Samples ", "Samples@{FORCE_INDEX=SamplesBySeq} ")
	}
	readBase, readIndex := forced("@{OPTIMIZER_VERSION=9} SELECT Id, Seq, Payload FROM Samples WHERE Seq > @bound ORDER BY Seq")
	updateBase, updateIndex := forced("@{OPTIMIZER_VERSION=9} UPDATE Samples SET Payload='changed' WHERE Seq > @bound")
	deleteBase, deleteIndex := forced("@{OPTIMIZER_VERSION=9} DELETE FROM Samples WHERE Seq > @bound THEN RETURN Id, Payload")
	workload := write("workload.json", map[string]any{"version": "v1alpha1", "pairs": []any{
		pair("read-selective", readBase, readIndex, "990"),
		pair("update-count", updateBase, updateIndex, "997"),
		pair("delete-returning", deleteBase, deleteIndex, "998"),
		pair("delete-returning-none", deleteBase, deleteIndex, "1000"),
	}})
	schedule := &profileSchedule{Warmup: 1, Repeat: 3, Order: profileAlternatingOrder}

	report, err := captureSeededProfiles(t.Context(), profileSeededOptions{FixturePath: fixture, WorkloadPath: workload, Schedule: schedule}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("SPANALYZER_PROFILE_SEEDED_EVIDENCE"); dir != "" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dir, "profile-seeded-report.json"), string(data))
	}
	check := report.Fixture.SeedCheck
	if report.Runtime == nil || report.Runtime.Source != planReportIdentitySourceRuntimeTargets || report.Fixture.DDLStatements != 2 || report.Fixture.SeedStatements != 1 || report.Fixture.SeedCommitCount != 1 ||
		check == nil || check.Rows != 1 || check.ExpectedRowsMatched == nil || !*check.ExpectedRowsMatched || !check.UnchangedAfterWorkload || report.ReadTimestamp == nil {
		t.Fatalf("receipts %+v %+v %+v", report.Runtime, report.Fixture, check)
	}
	want := []struct {
		kind, equivalence string
		rows              int
		affected          int64
	}{
		{"query", "result_rows", 10, -1},
		{"dml", "affected_row_count_only", 0, 3},
		{"dml", "returned_rows_and_affected_row_count", 2, 2},
		{"dml", "returned_rows_and_affected_row_count", 0, 0},
	}
	for i, comparison := range report.Comparisons {
		w := want[i]
		if comparison.StatementKind != w.kind || comparison.Equivalence != w.equivalence || comparison.ResultRows != w.rows ||
			(w.affected >= 0) != (comparison.AffectedRows != nil) || comparison.AffectedRows != nil && *comparison.AffectedRows != w.affected ||
			comparison.FixtureComparison != "same_digest" || len(comparison.Samples) != 3 || comparison.SampleSummary == nil {
			t.Errorf("%s: %+v", comparison.CaseID, comparison)
		}
		for _, sample := range comparison.Samples {
			if (sample.OrderedEqual == nil) != (w.equivalence == "affected_row_count_only") || sample.Baseline.ElapsedTime == nil {
				t.Errorf("%s sample %d: %+v", comparison.CaseID, sample.Round, sample)
			}
		}
		t.Logf("%s %s: rows %d affected %v baseline scanned %v candidate scanned %v", comparison.CaseID, comparison.Equivalence, comparison.ResultRows,
			profileCountLabel(comparison.AffectedRows), comparison.SampleSummary.Baseline.RowsScanned, comparison.SampleSummary.Candidate.RowsScanned)
	}

	// The candidate deletes one more row: no report, the seed is intact and
	// the fixture database is dropped.
	mismatch := write("mismatch.json", map[string]any{"version": "v1alpha1", "pairs": []any{
		pair("delete-returning", deleteBase, strings.Replace(deleteIndex, "Seq > @bound", "Seq >= @bound", 1), "998"),
	}})
	if report, err := captureSeededProfiles(t.Context(), profileSeededOptions{FixturePath: fixture, WorkloadPath: mismatch, Schedule: schedule}, deps); err == nil || !strings.Contains(err.Error(), "different affected row counts (baseline 2, candidate 3)") || report.Comparisons != nil {
		t.Fatalf("mismatch: %v, %+v", err, report)
	}

	// A failing seed leaves no database behind.
	badSeed := write("bad-seed.json", map[string]any{"version": "v1alpha1", "ddl": ddl, "seed": []string{
		"INSERT INTO Samples (Id, Seq, Payload) VALUES (1, 1, 'a')", "INSERT INTO Samples (Id, Seq, Payload) VALUES (1, 2, 'b')",
	}})
	if _, err := captureSeededProfiles(t.Context(), profileSeededOptions{FixturePath: badSeed, WorkloadPath: workload, Schedule: schedule}, deps); err == nil || !strings.Contains(err.Error(), "create fixture database") {
		t.Fatalf("bad seed: %v", err)
	}

	// A pending commit timestamp cannot be read in the transaction
	// writing it. The copy succeeds only across a real commit boundary.
	stampDDL := []string{"CREATE TABLE Samples (Id INT64 NOT NULL, Stamp TIMESTAMP NOT NULL OPTIONS (allow_commit_timestamp=true)) PRIMARY KEY (Id)"}
	const insert = "INSERT INTO Samples (Id, Stamp) VALUES (1, PENDING_COMMIT_TIMESTAMP())"
	const copyStamp = "INSERT INTO Samples (Id, Stamp) SELECT 2, Stamp FROM Samples WHERE Id=1"
	stampWork := write("stamps.json", map[string]any{"version": "v1alpha1", "pairs": []any{
		pair("read-stamps", "SELECT Id FROM Samples WHERE Id>@bound", "SELECT Id FROM Samples WHERE Id>@bound", "0"),
	}})
	runSeed := func(name string, groups [][]string) (profileBatchComparison, error) {
		input := write(name, map[string]any{
			"version": "v1alpha1", "ddl": stampDDL, "seed_commits": groups,
			"seed_check": map[string]any{"sql": "SELECT COUNT(*), COUNT(DISTINCT Stamp) FROM Samples", "expected_rows": [][]string{{"2", "1"}}},
		})
		return captureSeededProfiles(t.Context(), profileSeededOptions{FixturePath: input, WorkloadPath: stampWork}, deps)
	}
	if _, err := runSeed("same-transaction.json", [][]string{{insert, copyStamp}}); err == nil || !strings.Contains(err.Error(), "seed commit 1") {
		t.Fatalf("read an uncommitted timestamp: %v", err)
	}
	split, err := runSeed("split.json", [][]string{{insert}, {copyStamp}})
	if err != nil {
		t.Fatal(err)
	}
	if split.Fixture.SeedStatements != 2 || split.Fixture.SeedCommitCount != 2 || !split.Fixture.SeedCheck.UnchangedAfterWorkload || split.Comparisons[0].ResultRows != 2 {
		t.Fatalf("split seed: %+v", split.Fixture)
	}
	// Duplicate key in a later group. The database list below must also
	// exclude this fixture even though the first group committed.
	if failed, err := runSeed("later-failure.json", [][]string{{insert}, {insert}}); err == nil || !strings.Contains(err.Error(), "seed commit 2") || failed.Comparisons != nil {
		t.Fatalf("second group: %v, report: %+v", err, failed)
	}

	if starts != 6 {
		t.Fatalf("runtime starts = %d", starts)
	}
	t.Run("analyze boundary and cleanup", func(t *testing.T) {
		// Check the visible state at ANALYZE without waiting for the optimizer's
		// statistics builder. Both failure paths must release the database.
		for _, n := range []int{0, 1, 2} {
			input := write("boundary.json", map[string]any{
				"version": "v1alpha1", "ddl": stampDDL, "analyze": true, "analyze_after_seed_commit": n,
				"seed_commits": [][]string{{insert}, {copyStamp}, {insert}},
			})
			calls := 0
			d := deps
			stop := errors.New("stop at analysis")
			d.Analyze = func(ctx context.Context, c *spanemuboost.Clients) (string, error) {
				calls++
				it := c.Client.Single().Query(ctx, spanner.Statement{SQL: "SELECT COUNT(*) FROM Samples"})
				defer it.Stop()
				row, err := it.Next()
				if err != nil {
					t.Fatal(err)
				}
				var count int64
				if err := row.Columns(&count); err != nil || count != int64(n) {
					t.Fatalf("boundary %d: count=%d, err=%v", n, count, err)
				}
				if n == 0 {
					return "", stop
				}
				return "analyze_test", nil
			}
			failed, err := captureSeededProfiles(t.Context(), profileSeededOptions{FixturePath: input, WorkloadPath: stampWork}, d)
			if calls != 1 || err == nil || failed.Fixture != nil || failed.Comparisons != nil ||
				(n == 0 && !errors.Is(err, stop)) || (n > 0 && !strings.Contains(err.Error(), "seed commit 3")) {
				t.Fatalf("boundary %d: calls=%d, err=%v report=%+v", n, calls, err, failed)
			}
		}
	})
	t.Run("mutation-only skips analysis", func(t *testing.T) {
		// Two candidates exercise both the live and replayed baseline. The
		// probe can only insert key 1 if the second seed commit took effect.
		text := func(name, body string) string {
			path := filepath.Join(dir, name)
			writeTestFile(t, path, body)
			return path
		}
		const base = "CREATE TABLE T (Id INT64 NOT NULL, V INT64) PRIMARY KEY (Id);"
		fixturePath := write("mutation-seed.json", map[string]any{
			"version": "v1alpha1", "analyze": true, "analyze_after_seed_commit": 1,
			"seed_commits": [][]string{{"INSERT INTO T (Id,V) VALUES (1,2)"}, {"DELETE FROM T WHERE Id=1"}},
			"seed_check":   map[string]any{"sql": "SELECT COUNT(*) FROM T", "expected_rows": [][]string{{"0"}}},
		})
		scenarios := text("mutations.json", `{"version":"v1alpha1","scenarios":[{"case_id":"reinsert","mutations":[{"op":"insert","table":"T","columns":["Id","V"],"values":[["1","3"]]}]}]}`)
		d := deps
		d.Analyze = func(context.Context, *spanemuboost.Clients) (string, error) {
			return "", errors.New("unexpected ANALYZE")
		}
		opts := profileSchemaPairOptions{FixturePath: fixturePath, BaselineDDL: text("base.sql", base), MutationScenariosPath: scenarios}
		candidates := []string{text("asc.sql", base+" CREATE INDEX ByV ON T(V);"), text("desc.sql", base+" CREATE INDEX ByV ON T(V DESC);")}
		got, err := captureSchemaProfileComparisons(t.Context(), opts, candidates, d)
		if err != nil {
			t.Fatal(err)
		}
		matrix := got.(profileSchemaMatrixReport)
		want := profileMatrixWork{Runtimes: 1, BaselineDatabases: 1, CandidateDatabases: 2, BaselineScenarioProbes: 1, CandidateScenarioProbes: 2}
		if len(matrix.Candidates) != 2 || matrix.Work != want {
			t.Fatalf("work=%+v", matrix.Work)
		}
		for _, r := range matrix.Candidates {
			check := r.Fixture.SeedCheck
			if r.Fixture.AnalyzeSkipped != "no_sql_profiles" || r.Fixture.AnalyzeAfterSeedCommit != nil ||
				r.Schemas.Baseline.StatisticsPackage != "" || r.Schemas.Candidate.StatisticsPackage != "" || r.Optimizer.Effective.StatisticsPackage != "not_recorded" ||
				check == nil || !check.UnchangedAfterWorkload || check.EqualAcrossSchemas == nil || !*check.EqualAcrossSchemas ||
				len(r.MutationScenarios) != 1 || r.MutationScenarios[0].CandidateMinusBaseline == nil || *r.MutationScenarios[0].CandidateMinusBaseline != 1 {
				t.Errorf("mutation-only report = %+v", r)
			}
		}
	})
	t.Run("DDL phases", func(t *testing.T) {
		// The candidate forces an index that is absent at phase zero. This
		// exercises baseline-only capture and later replay with distinct pins.
		input := write("phase.json", map[string]any{
			"version": "v1alpha1", "ddl": ddl[:1], "analyze": true,
			"seed":       []string{"INSERT INTO Samples (Id, Seq, Payload) VALUES (1, 1, 'first'), (2, 2, 'second')"},
			"seed_check": map[string]any{"sql": "SELECT Id, Seq, Payload FROM Samples@{FORCE_INDEX=_BASE_TABLE} ORDER BY Id"},
		})
		pairs := write("phase-pairs.json", map[string]any{
			"version": "v1alpha1", "pairs": []any{pair("after-index", readBase, readIndex, "1")},
		})
		path := filepath.Join(dir, "phase.sql")
		writeTestFile(t, path, ddl[1]+";")
		step, err := readProfileSchemaDDL("--phase-ddl", path)
		if err != nil {
			t.Fatal(err)
		}
		opts := profileSeededOptions{FixturePath: input, WorkloadPath: pairs, Phases: &profilePhasePlan{steps: []profileSchemaDDL{{}, step}}}

		broken := deps
		broken.Analyze = func(context.Context, *spanemuboost.Clients) (string, error) { return "", context.DeadlineExceeded }
		failed, err := captureSeededProfiles(t.Context(), opts, broken)
		if err != nil || !failed.failedPhases() || failed.DDLPhases.Phases[0].Status != "analyze_failed" ||
			failed.DDLPhases.Phases[1].Status != "not_run" || failed.Fixture.AnalyzeAfterSeedCommit != nil {
			t.Fatalf("failed baseline: %+v, %v", failed.DDLPhases, err)
		}

		got, err := captureSeededProfiles(t.Context(), opts, deps)
		if err != nil || got.DDLPhases == nil || !got.DDLPhases.Complete || len(got.DDLPhases.Phases) != 2 {
			t.Fatalf("phases: %+v, %v", got.DDLPhases, err)
		}
		first, next := got.DDLPhases.Phases[0], got.DDLPhases.Phases[1]
		if first.ReadTimestamp == nil || next.ReadTimestamp != nil || next.ReadTimestamps == nil ||
			next.ReadTimestamps.Baseline == nil || !next.ReadTimestamps.Baseline.Equal(*first.ReadTimestamp) ||
			next.ReadTimestamps.Candidate == nil || !next.ReadTimestamps.Candidate.After(*first.ReadTimestamp) ||
			first.Package == next.Package || next.Confirmed != 1 {
			t.Fatalf("phase receipts: %+v", got.DDLPhases)
		}
		for _, stage := range got.DDLPhases.Phases {
			if stage.Optimizer == nil || stage.Package == "" || stage.Optimizer.Requested.StatisticsPackage != stage.Package ||
				stage.Optimizer.Effective.StatisticsPackage != stage.Package || len(stage.Comparisons) != 1 ||
				stage.SeedCheck == nil || !stage.SeedCheck.UnchangedAfterWorkload {
				t.Fatalf("phase %d: %+v", stage.Number, stage)
			}
			c := stage.Comparisons[0]
			if c.ResultRows != 1 || c.Baseline.OptimizerStatisticsPackage.GetStringValue() != first.Package ||
				c.Candidate.OptimizerStatisticsPackage.GetStringValue() != stage.Package {
				t.Fatalf("phase %d comparison: %+v", stage.Number, c)
			}
		}
		// Both queries now work on both schemas. Verify the common
		// baseline, the SQL run in each cell and the actual package pins.
		t.Run("compare axes", func(t *testing.T) {
			rewrite := strings.Replace(readBase, "Seq > @bound", "Seq >= @bound + 1", 1)
			opts.WorkloadPath = write("axes.json", map[string]any{
				"version": "v1alpha1", "pairs": []any{pair("bounds", readBase, rewrite, "1")},
			})
			opts.Phases.compareAxes = true
			got, err := captureSeededProfiles(t.Context(), opts, deps)
			if err != nil || got.DDLPhases == nil || !got.DDLPhases.Complete || len(got.DDLPhases.Phases) != 2 {
				t.Fatalf("axes: %+v, %v", got.DDLPhases, err)
			}
			base, added := got.DDLPhases.Phases[0], got.DDLPhases.Phases[1]
			if len(base.Comparisons) != 1 || len(added.Comparisons) != 2 || base.Package == "" || added.Package == "" ||
				base.Package == added.Package || base.ReadTimestamp == nil || added.ReadTimestamps == nil ||
				added.ReadTimestamps.Baseline == nil || !added.ReadTimestamps.Baseline.Equal(*base.ReadTimestamp) {
				t.Fatalf("bad anchor: %+v", got.DDLPhases)
			}
			for i, c := range []profileComparison{base.Comparisons[0], added.Comparisons[0], added.Comparisons[1]} {
				if c.Axis != []string{"sql_only", "ddl_only", "sql_and_ddl"}[i] || c.InputPair != 1 || c.ResultRows != 1 ||
					c.Baseline.SQLSHA256 != planReportDigest(readBase) || c.Candidate.SQLSHA256 != planReportDigest([]string{rewrite, readBase, rewrite}[i]) ||
					c.Baseline.OptimizerStatisticsPackage.GetStringValue() != base.Package ||
					c.Candidate.OptimizerStatisticsPackage.GetStringValue() != []string{base.Package, added.Package, added.Package}[i] {
					t.Fatalf("axis %d: %+v", i, c)
				}
			}
			t.Run("optimizer versions", func(t *testing.T) {
				left := strings.TrimPrefix(readBase, "@{OPTIMIZER_VERSION=9} ")
				right := strings.TrimPrefix(rewrite, "@{OPTIMIZER_VERSION=9} ")
				opts.WorkloadPath = write("versions.json", map[string]any{
					"version": "v1alpha1", "pairs": []any{pair("bounds", left, right, "1")},
				})
				opts.Versions = optimizerVersions{"9", "4"}
				got, err := captureSeededProfiles(t.Context(), opts, deps)
				if err != nil || got.DDLPhases == nil || !got.DDLPhases.Complete || len(got.DDLPhases.Phases) != 2 {
					t.Fatalf("versions: %+v, %v", got.DDLPhases, err)
				}
				for n, phase := range got.DDLPhases.Phases {
					m := phase.OptimizerMatrix
					if phase.ReadTimestamp == nil || phase.SeedCheck == nil || !phase.SeedCheck.UnchangedAfterWorkload ||
						phase.Package == "" || m == nil || !m.Complete || len(m.Rows) != 4 || len(phase.Comparisons) != 0 {
						t.Fatalf("phase %d: %+v", n, phase)
					}
					for i, r := range m.Rows {
						if r.Requested != opts.Versions[i/2] || r.Effective == nil || *r.Effective != r.Requested ||
							r.Package != phase.Package || r.EffectivePackage == nil || *r.EffectivePackage != phase.Package ||
							r.SQLSHA256 != planReportDigest([]string{left, right}[i%2]) || (r.VersusPhaseZero != nil) != (n == 1) {
							t.Fatalf("phase %d row %d: %+v", n, i, r)
						}
					}
				}
				a, b := got.DDLPhases.Phases[0], got.DDLPhases.Phases[1]
				if a.Package == b.Package || !a.ReadTimestamp.Before(*b.ReadTimestamp) {
					t.Fatal("expected distinct statistics packages and successive snapshots")
				}
			})
		})
	})
	t.Run("compare analyze", func(t *testing.T) {
		preset := filepath.Join("..", "..", "spanalyzer", "testdata", "compare_analyze")
		opts := profileSeededOptions{
			FixturePath:  filepath.Join(preset, "soft.json"),
			WorkloadPath: filepath.Join(preset, "reads.json"),
			Phases:       &profilePhasePlan{compareAnalyze: true, steps: make([]profileSchemaDDL, 2)},
			Optimizer:    profileOptimizerRequest{Version: "9", Source: profileOptimizerSourceFlag},
		}
		broken := deps
		broken.Analyze = func(context.Context, *spanemuboost.Clients) (string, error) { return "", context.DeadlineExceeded }
		failed, err := captureSeededProfiles(t.Context(), opts, broken)
		if err != nil || !failed.failedPhases() || failed.DDLPhases.Phases[0].Status != "ok" ||
			failed.DDLPhases.Phases[1].Status != "analyze_failed" || failed.Fixture.AnalyzeAfterSeedCommit != nil {
			t.Fatalf("failed manual analysis: %+v, %v", failed.DDLPhases, err)
		}

		got, err := captureSeededProfiles(t.Context(), opts, deps)
		if err != nil || got.DDLPhases == nil || !got.DDLPhases.Complete || len(got.DDLPhases.Phases) != 2 {
			t.Fatalf("phases: %+v, %v", got.DDLPhases, err)
		}
		if got.Fixture.AnalyzeAfterSeedCommit == nil || *got.Fixture.AnalyzeAfterSeedCommit != 2 {
			t.Fatalf("manual analysis boundary: %+v", got.Fixture)
		}
		before, after := got.DDLPhases.Phases[0], got.DDLPhases.Phases[1]
		if before.Kind != "before_analyze" || before.Package != "" || before.Optimizer == nil ||
			before.Optimizer.Requested.StatisticsPackage != "not_pinned" || after.Kind != "analyze_only" ||
			after.Package == "" || after.Optimizer == nil || after.Optimizer.Requested.StatisticsPackage != after.Package ||
			after.Optimizer.Effective.StatisticsPackage != after.Package {
			t.Fatalf("statistics receipts: %+v", got.DDLPhases)
		}
		if before.ReadTimestamp == nil || after.ReadTimestamps == nil ||
			after.ReadTimestamps.Baseline == nil || !after.ReadTimestamps.Baseline.Equal(*before.ReadTimestamp) ||
			after.ReadTimestamps.Candidate == nil || !after.ReadTimestamps.Candidate.After(*before.ReadTimestamp) ||
			len(before.Comparisons) != 4 || len(after.Comparisons) != 4 {
			t.Fatalf("snapshots: %+v", got.DDLPhases)
		}
		for i, c := range after.Comparisons {
			first := before.Comparisons[i]
			if c.ResultRows != 40 || first.ResultRows != 40 ||
				c.Baseline.OptimizerStatisticsPackage.GetStringValue() != first.Baseline.OptimizerStatisticsPackage.GetStringValue() ||
				c.Candidate.OptimizerStatisticsPackage.GetStringValue() != after.Package {
				t.Fatalf("replayed comparison %d: %+v", i, c)
			}
		}
	})
	if after := databases(); !slices.Equal(before, after) {
		t.Fatalf("databases before %v, after %v", before, after)
	}
}
