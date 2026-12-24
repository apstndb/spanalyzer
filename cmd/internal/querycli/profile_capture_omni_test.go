//go:build integration && omni

package querycli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"github.com/apstndb/spanemuboost"
)

func TestIntegrationProfileCaptureMatrixOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	const ddl = `CREATE TABLE SampleItems (Id INT64 NOT NULL, Seq INT64 NOT NULL, Payload STRING(MAX)) PRIMARY KEY (Id);
CREATE INDEX BySeq ON SampleItems(Seq);`
	clients := spanemuboost.SetupClients(t, runtime,
		spanemuboost.WithRandomDatabaseID(), spanemuboost.ForceSchemaTeardown(),
		spanemuboost.WithSetupDDLs(querygenIntegrationDDLs(t, "profile-workload.sql", ddl)),
	)
	rows := make([]*spanner.Mutation, 1000)
	for i := range rows {
		id := int64(i + 1)
		rows[i] = spanner.Insert("SampleItems", []string{"Id", "Seq", "Payload"}, []any{id, id, fmt.Sprintf("payload-%d", id)})
	}
	if _, err := clients.Client.Apply(t.Context(), rows); err != nil {
		t.Fatal(err)
	}

	manifest := filepath.Join(t.TempDir(), "workload.json")
	writeTestFile(t, manifest, `{"version":"v1alpha1","pairs":[
		{
			"case_id":"narrow",
			"baseline_sql":"@{OPTIMIZER_VERSION=9} SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=_BASE_TABLE} WHERE Seq > @bound ORDER BY Seq",
			"candidate_sql":"@{OPTIMIZER_VERSION=9} SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=BySeq} WHERE Seq > @bound ORDER BY Seq",
			"bindings":{"bound":{"type":{"code":"INT64"},"value":"990"}}
		},
		{
			"case_id":"wide",
			"baseline_sql":"@{OPTIMIZER_VERSION=9} SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=_BASE_TABLE} WHERE Seq > @bound ORDER BY Seq",
			"candidate_sql":"@{OPTIMIZER_VERSION=9} SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=BySeq} WHERE Seq > @bound ORDER BY Seq",
			"bindings":{"bound":{"type":{"code":"INT64"},"value":"100"}}
		}
	]} `)
	db := "projects/" + clients.ProjectID + "/instances/" + clients.InstanceID + "/databases/" + clients.DatabaseID
	t.Setenv("SPANNER_EMULATOR_HOST", clients.URI())
	var out bytes.Buffer
	if err := run([]string{"profile-compare", "--capture", manifest, "--database", db}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var report profileBatchComparison
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Comparisons) != 2 {
		t.Fatalf("comparisons = %d", len(report.Comparisons))
	}
	for i, want := range []int{10, 900} {
		pair := report.Comparisons[i]
		if pair.ResultRows != want || pair.OrderedEqual == nil || !*pair.OrderedEqual ||
			pair.Baseline.RowsScanned == nil || pair.Candidate.RowsScanned == nil {
			t.Errorf("%s: %+v", pair.CaseID, pair)
		}
		t.Logf("%s: %d rows, baseline read %v, candidate read %v", pair.CaseID, pair.ResultRows, pair.Baseline.RowsScanned, pair.Candidate.RowsScanned)
	}
	t.Run("optimizer versions", func(t *testing.T) {
		t.Setenv("SPANNER_OPTIMIZER_VERSION", "9")
		t.Setenv(profileStatisticsPackageEnv, "")
		// PLAN-only UPDATE must leave Seq=1 after both requests.
		rows := planVersionRows(t.Context(), &spannerPlanReportAnalyzer{clients: clients}, spanner.NewStatement("UPDATE SampleItems SET Seq=0 WHERE Id=1"), true, optimizerVersions{"4", "9"}, "")
		for _, row := range rows {
			if row.Status != "ok" || row.Effective != nil || row.RowsScanned != nil || row.PlanNodesSHA256 == "" {
				t.Fatalf("PLAN row: %+v", row)
			}
		}

		file := filepath.Join(t.TempDir(), "versions.json")
		writeTestFile(t, file, `{"version":"v1alpha1","pairs":[
		  {"case_id":"mismatch","baseline_sql":"SELECT Seq FROM SampleItems WHERE Id=1","candidate_sql":"SELECT Seq FROM SampleItems WHERE Id=2","bindings":{}},
		  {"case_id":"unchanged","baseline_sql":"SELECT Seq FROM SampleItems WHERE Id=1","candidate_sql":"SELECT 1 AS Seq","bindings":{}}
		]}`)
		var output bytes.Buffer
		err := run([]string{"profile-compare", "--database", db, "--capture", file, "--optimizer-versions", "4,9"}, &output, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "optimizer matrix") {
			t.Fatalf("expected a result mismatch, got %v", err)
		}
		var batch profileBatchComparison
		if err := json.Unmarshal(output.Bytes(), &batch); err != nil {
			t.Fatal(err)
		}
		m := batch.OptimizerMatrix
		if batch.Mode != optimizerMatrixMode || batch.ReadTimestamp == nil || batch.Measurement == nil || batch.Measurement.Status != "failed" || m == nil || m.Complete || len(m.Rows) != 8 {
			t.Fatalf("incomplete report lost: %+v", batch)
		}
		for i, row := range m.Rows {
			want := "ok"
			if i == 1 || i == 3 {
				want = "result_mismatch"
			}
			if row.Status != want || row.Effective == nil || *row.Effective != []string{"4", "9"}[i/2%2] {
				t.Errorf("row %d: %+v", i, row)
			}
		}
	})
}

// TestIntegrationProfileCaptureScheduleOnOmni repeats captures with
// execution SQL distinct from the identifying SQL.
func TestIntegrationProfileCaptureScheduleOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	const ddl = `CREATE TABLE SampleItems (Id INT64 NOT NULL, Seq INT64 NOT NULL, Payload STRING(MAX)) PRIMARY KEY (Id);
CREATE INDEX BySeq ON SampleItems(Seq);`
	clients := spanemuboost.SetupClients(t, runtime,
		spanemuboost.WithRandomDatabaseID(), spanemuboost.ForceSchemaTeardown(),
		spanemuboost.WithSetupDDLs(querygenIntegrationDDLs(t, "profile-schedule.sql", ddl)),
	)
	rows := make([]*spanner.Mutation, 1000)
	for i := range rows {
		id := int64(i + 1)
		rows[i] = spanner.Insert("SampleItems", []string{"Id", "Seq", "Payload"}, []any{id, id, fmt.Sprintf("payload-%d", id)})
	}
	if _, err := clients.Client.Apply(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	db := "projects/" + clients.ProjectID + "/instances/" + clients.InstanceID + "/databases/" + clients.DatabaseID
	t.Setenv("SPANNER_EMULATOR_HOST", clients.URI())

	const (
		identity = "SELECT Id, Seq, Payload FROM SampleItems WHERE Seq > @bound ORDER BY Seq"
		base     = "@{OPTIMIZER_VERSION=9} SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=_BASE_TABLE} WHERE Seq > @bound ORDER BY Seq"
		index    = "@{OPTIMIZER_VERSION=9} SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=BySeq} WHERE Seq > @bound ORDER BY Seq"
	)
	workload := func(candidateExecution string) string {
		pair := func(caseID, bound string) map[string]any {
			return map[string]any{
				"case_id": caseID, "baseline_sql": identity, "candidate_sql": identity,
				"baseline_execution_sql": base, "candidate_execution_sql": candidateExecution,
				"bindings": map[string]any{"bound": map[string]any{"type": map[string]string{"code": "INT64"}, "value": bound}},
			}
		}
		data, err := json.Marshal(map[string]any{"version": "v1alpha1", "pairs": []any{pair("selective", "990"), pair("broad", "100")}})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "workload.json")
		writeTestFile(t, path, string(data))
		return path
	}

	var out bytes.Buffer
	args := []string{"profile-compare", "--capture", workload(index), "--database", db, "--warmup", "1", "--repeat", "4"}
	if err := run(args, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("SPANALYZER_PROFILE_SCHEDULE_EVIDENCE"); dir != "" {
		writeTestFile(t, filepath.Join(dir, "schedule-report.json"), out.String())
	}
	var report profileBatchComparison
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Schedule == nil || *report.Schedule != (profileSchedule{Warmup: 1, Repeat: 4, Order: profileAlternatingOrder}) || report.ReadTimestamp == nil {
		t.Fatalf("schedule = %+v, read timestamp %v", report.Schedule, report.ReadTimestamp)
	}
	for i, want := range []int{10, 900} {
		pair := report.Comparisons[i]
		if pair.ResultRows != want || len(pair.Samples) != 4 ||
			pair.Baseline.SQLSHA256 != planReportDigest(identity) || pair.Baseline.ExecutionSQLSHA256 != planReportDigest(base) ||
			pair.Candidate.SQLSHA256 != planReportDigest(identity) || pair.Candidate.ExecutionSQLSHA256 != planReportDigest(index) {
			t.Fatalf("%s: %+v", pair.CaseID, pair)
		}
		for k, sample := range pair.Samples {
			first := []string{"baseline", "candidate", "baseline", "candidate"}[k]
			if sample.Round != k+1 || sample.First != first || sample.OrderedEqual == nil || !*sample.OrderedEqual ||
				sample.Baseline.RowsScanned == nil || sample.Candidate.RowsScanned == nil {
				t.Errorf("%s sample %d: %+v", pair.CaseID, k+1, sample)
			}
			t.Logf("%s round %d (%s first): baseline rows_scanned %v elapsed %v; candidate rows_scanned %v elapsed %v",
				pair.CaseID, sample.Round, sample.First, sample.Baseline.RowsScanned, sample.Baseline.ElapsedTime,
				sample.Candidate.RowsScanned, sample.Candidate.ElapsedTime)
		}
		if !reflect.DeepEqual(pair.Baseline, pair.Samples[0].Baseline) || !reflect.DeepEqual(pair.Candidate, pair.Samples[0].Candidate) {
			t.Errorf("%s: top-level metrics are not the first round", pair.CaseID)
		}
		// The summary covers the measured rounds only. Timings are present on
		// every round; rows_scanned is deterministic for one snapshot.
		summary := pair.SampleSummary
		if summary == nil || summary.MeasuredRounds != 4 {
			t.Fatalf("%s: summary %+v", pair.CaseID, summary)
		}
		for name, side := range map[string]profileSideSummary{"baseline": summary.Baseline, "candidate": summary.Candidate} {
			for metric, stat := range map[string]profileStatSummary{"elapsed": side.ElapsedTimeMS, "cpu": side.CPUTimeMS, "rows": side.RowsScanned} {
				if stat.Valid != 4 || stat.Missing != 0 || stat.Invalid != 0 || stat.Min == nil || stat.Median == nil || stat.Max == nil ||
					(metric == "rows" && *stat.Min != *stat.Max) {
					t.Errorf("%s %s %s: %+v", pair.CaseID, name, metric, stat)
				}
			}
		}
		logged, _ := json.Marshal(summary)
		t.Logf("%s summary: %s", pair.CaseID, logged)
	}

	// An execution text that returns other rows fails the whole run.
	out.Reset()
	wrong := "@{OPTIMIZER_VERSION=9} SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=BySeq} WHERE Seq >= @bound ORDER BY Seq"
	args = []string{"profile-compare", "--capture", workload(wrong), "--database", db, "--repeat", "2"}
	if err := run(args, &out, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "pair 1 round 1: different result row multisets") || out.Len() != 0 {
		t.Fatalf("want atomic row mismatch, got %v, %q", err, out.String())
	}
}
