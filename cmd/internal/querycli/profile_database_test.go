package querycli

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

// The attached-database path never commits: every DML side goes through the
// rolled-back writer, the requested optimizer version is forwarded, and the
// report states that the seed is unattested.
func TestProfileDatabaseRollbackDML(t *testing.T) {
	// The read client is created but never used by a write-only workload; the
	// emulator host keeps it away from real credentials and endpoints.
	t.Setenv("SPANNER_EMULATOR_HOST", "127.0.0.1:1")
	workload := filepath.Join(t.TempDir(), "workload.json")
	writeTestFile(t, workload, `{"version":"v1alpha1","pairs":[{"case_id":"notes",
		"baseline_sql":"UPDATE Logs SET Tag='x' WHERE Note=@note",
		"candidate_sql":"UPDATE Logs SET Tag='x' WHERE Note=@note",
		"bindings":{"note":{"type":{"code":"STRING"},"value":"n"}}}]}`)
	api := &fakeProfileWriteAPI{result: profileFixtureResultSet(t, "update_base", nil)}
	closed := 0
	deps := profileDatabaseDeps{
		NewClient: func(ctx context.Context, database string) (*spanner.Client, error) {
			return spanner.NewClient(ctx, database)
		},
		NewWriter: func(context.Context, string) (*profileWriter, func() error, error) {
			return &profileWriter{api: api, session: "s"}, func() error { closed++; return nil }, nil
		},
	}
	const db = "projects/p/instances/i/databases/d"
	optimizer := profileOptimizerRequest{Version: "9", Source: profileOptimizerSourceFlag}

	// Without the explicit opt-in the write pair is rejected before any client opens.
	if _, err := captureAndCompareProfiles(t.Context(), profileDatabaseOptions{Database: db, WorkloadPath: workload, Optimizer: optimizer}, deps); err == nil ||
		!strings.Contains(err.Error(), "require --fixture, or --database with --rollback-dml") || len(api.requests) != 0 {
		t.Fatalf("err = %v, requests %d", err, len(api.requests))
	}

	scanDDL := filepath.Join(t.TempDir(), "schema.sql")
	writeTestFile(t, scanDDL, `CREATE TABLE Logs (Shard INT64 NOT NULL, Id INT64 NOT NULL, Note STRING(MAX), Tag STRING(MAX)) PRIMARY KEY (Shard, Id);
CREATE INDEX LogsByNote ON Logs(Note)`)
	report, err := captureAndCompareProfiles(t.Context(), profileDatabaseOptions{Database: db, WorkloadPath: workload, Optimizer: optimizer, RollbackDML: true, ScanDDLPath: scanDDL}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(api.requests) != 2 || api.rollbacks != 2 || closed != 1 {
		t.Fatalf("requests %d, rollbacks %d, closed %d", len(api.requests), api.rollbacks, closed)
	}

	for _, req := range api.requests {
		if req.GetQueryOptions().GetOptimizerVersion() != "9" || req.GetQueryMode() != spannerpb.ExecuteSqlRequest_PROFILE {
			t.Fatalf("request options %v", req.GetQueryOptions())
		}
	}
	c := report.Comparisons[0]
	if c.FixtureComparison != "unattested" || c.AffectedRows == nil || *c.AffectedRows != 2 {
		t.Fatalf("comparison %+v", c)
	}
	if report.WriteIsolation == nil || report.WriteIsolation.Mode != "rollback_only" || report.WriteIsolation.Seed != "unattested" ||
		report.WriteIsolation.Locks != "may_hold_until_rollback" || report.WriteIsolation.NontransactionalEffects != "not_attested" {
		t.Fatalf("write isolation %+v", report.WriteIsolation)
	}
	// The captured Omni fixture reports optimizer 9, matching the pin.
	if report.Optimizer == nil || report.Optimizer.Requested.Version != "9" || report.Optimizer.Requested.Source != "flag" || report.Optimizer.Effective.Version != "9" {
		t.Fatalf("optimizer %+v", report.Optimizer)
	}
	// The local DDL supplies LogsByNote's declared key, so the equality on
	// Note becomes a known one-column prefix.
	scans := c.Baseline.Scans
	if report.ScanSchema == nil || report.ScanSchema.Source != "local_ddl_unverified" || len(scans) != 1 || scans[0].Access == nil ||
		scans[0].Access.LeadingEqualityPrefix == nil || *scans[0].Access.LeadingEqualityPrefix != 1 {
		t.Fatalf("scan schema %+v, scans %+v", report.ScanSchema, scans)
	}
	if report.ReadTimestamp != nil {
		t.Fatalf("write-only workload reported a read timestamp")
	}

	// A pinned version that the PROFILE statistics contradict fails the run.
	api.requests, api.rollbacks = nil, 0
	mismatch := profileOptimizerRequest{Version: "8", Source: profileOptimizerSourceFlag}
	if _, err := captureAndCompareProfiles(t.Context(), profileDatabaseOptions{Database: db, WorkloadPath: workload, Optimizer: mismatch, RollbackDML: true}, deps); err == nil ||
		!strings.Contains(err.Error(), "reported optimizer version 9, but 8 was requested") || api.rollbacks != 1 {
		t.Fatalf("err = %v, rollbacks %d", err, api.rollbacks)
	}
}

func TestProfileDatabaseFlagErrors(t *testing.T) {
	dir := t.TempDir()
	workload := filepath.Join(dir, "workload.json")
	writeTestFile(t, workload, `{"version":"v1alpha1","pairs":[{"case_id":"c","baseline_sql":"SELECT 1","candidate_sql":"SELECT 1","bindings":{}}]}`)
	fixture := filepath.Join(dir, "fixture.json")
	writeTestFile(t, fixture, `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],"seed":[]}`)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"rollback without database", []string{"--rollback-dml", "--fixture", fixture, "--capture", workload}, "--rollback-dml requires --capture and --database"},
		{"rollback offline", []string{"--rollback-dml", "--baseline", "a.json", "--candidate", "b.json"}, "--rollback-dml requires --capture and --database"},
		{"scan ddl offline", []string{"--scan-ddl", "schema.sql", "--baseline", "a.json", "--candidate", "b.json"}, "--scan-ddl requires --capture and --database"},
		{"scan ddl missing", []string{"--capture", workload, "--database", "projects/p/instances/i/databases/d", "--scan-ddl", filepath.Join(dir, "missing.sql")}, "--scan-ddl"},
		{"invalid optimizer", []string{"--capture", workload, "--database", "projects/p/instances/i/databases/d", "--optimizer-version", "8 9"}, "not a valid optimizer version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SPANNER_EMULATOR_HOST", "")
			err := run(append([]string{"profile-compare"}, tc.args...), &bytes.Buffer{}, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// The new report field is omitted for read-only and offline reports.
func TestProfileWriteIsolationOmitted(t *testing.T) {
	data, err := json.Marshal(profileBatchComparison{Version: "v1alpha1", Comparisons: []profileComparison{}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "write_isolation") {
		t.Fatalf("report = %s", data)
	}
}
