package querycli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/plancontract"
	"google.golang.org/protobuf/encoding/protojson"
)

// observedBackingIndex stands in for a generated foreign-key backing index
// name; the DDL never names it.
const observedBackingIndex = "IDX_Records_Tag_N_0123456789ABCDEF"

var observedIndexDDL = []string{
	"CREATE TABLE Tags (Tag STRING(MAX) NOT NULL) PRIMARY KEY (Tag)",
	"CREATE TABLE Records (Tenant INT64 NOT NULL, Id INT64 NOT NULL, Tag STRING(MAX), Payload STRING(MAX), CONSTRAINT RecordsTagRef FOREIGN KEY (Tag) REFERENCES Tags (Tag)) PRIMARY KEY (Tenant, Id)",
}

func observedBackingSnapshot() []spanalyzer.MutationCountIndexObservation {
	return []spanalyzer.MutationCountIndexObservation{{
		Table: "Records", Name: observedBackingIndex, Type: "INDEX", State: "READ_WRITE", Managed: true, NullFiltered: true, Columns: []string{"Tag"},
	}}
}

// loadObservedBackingPlan is the Omni index back-join plan with its index
// scan renamed to a generated backing-index name, the shape of a query that
// Spanner answers through a foreign key's backing index.
func loadObservedBackingPlan(t *testing.T) *spannerpb.QueryPlan {
	t.Helper()
	data, err := os.ReadFile("../../spanner-query-gen/testdata/scan_relationships/omni_index_back_join_r6.json")
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte(`"RecordsByTag"`), []byte(`"`+observedBackingIndex+`"`))
	plan := &spannerpb.QueryPlan{}
	if err := protojson.Unmarshal(data, plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

func observedBackingScans(t *testing.T, targets []plancontract.ScanTarget) (index, base profileScanMetrics) {
	t.Helper()
	p := &loadedProfile{Decoded: &profilecheck.Decoded{
		Capture: profilecheck.Capture{SQL: "SELECT Payload FROM Records WHERE Tag=@tag"},
		Result:  spannerpb.ResultSet{Stats: &spannerpb.ResultSetStats{QueryPlan: loadObservedBackingPlan(t)}},
	}, scanTargets: targets,
	}
	scans := p.metrics().Scans
	find := func(n int32) profileScanMetrics {
		i := slices.IndexFunc(scans, func(s profileScanMetrics) bool { return s.Index == n })
		if i < 0 || scans[i].Access == nil {
			t.Fatalf("scan %d missing or without access in %+v", n, scans)
		}
		return scans[i]
	}
	return find(6), find(31)
}

// With DDL-only targets the backing index is unknown, so its seek has no
// known equality prefix and the base scan has no back-join source. The
// observed snapshot supplies the index's key under its generated name.
func TestProfileObservedBackingIndexAccess(t *testing.T) {
	index, base := observedBackingScans(t, profileDDLScanTargets(observedIndexDDL))
	if index.Access.LeadingEqualityPrefix != nil || base.Access.SourceIndexScan != nil || base.Access.RelationshipHint != "" {
		t.Fatalf("DDL-only access: index %+v, base %+v", index.Access, base.Access)
	}

	targets, receipt := mergeProfileObservedIndexes(observedIndexDDL, observedBackingSnapshot(), nil)
	if receipt == nil || receipt.Status != profileIndexObservationObserved || receipt.Source != "information_schema_snapshot" ||
		receipt.Indexes == nil || *receipt.Indexes != 1 || receipt.Managed == nil || *receipt.Managed != 1 || receipt.Error != "" || receipt.Limitation == "" {
		t.Fatalf("receipt = %+v", receipt)
	}
	i := slices.IndexFunc(targets, func(target plancontract.ScanTarget) bool { return target.Name == observedBackingIndex })
	if i < 0 || targets[i].BaseTable != "Records" || !slices.Equal(targets[i].KeyColumns, []string{"Tag"}) ||
		targets[i].Managed == nil || !*targets[i].Managed || targets[i].IndexOrigin != "observed_snapshot" ||
		!slices.Contains(targets[i].Aliases, "RecordsTagRef") {
		t.Fatalf("observed target = %+v", targets)
	}
	index, base = observedBackingScans(t, targets)
	if index.Access.LeadingEqualityPrefix == nil || *index.Access.LeadingEqualityPrefix != 1 {
		t.Errorf("backing index prefix = %v, want 1", index.Access.LeadingEqualityPrefix)
	}
	if base.Access.RelationshipHint != "index_back_join_candidate" || base.Access.SourceIndexScan == nil || *base.Access.SourceIndexScan != 6 {
		t.Errorf("base scan access = %+v, want a back join from scan 6", base.Access)
	}
}

// A snapshot that cannot be read or does not reconcile with the DDL keeps
// the DDL-only targets and says why.
func TestProfileObservedIndexFallbacks(t *testing.T) {
	declared := profileDDLScanTargets(observedIndexDDL)
	targets, receipt := mergeProfileObservedIndexes(observedIndexDDL, nil, errors.New("permission denied"))
	if receipt.Status != profileIndexObservationUnavailable || receipt.Error != "permission denied" || receipt.Indexes != nil || !sameScanTargets(targets, declared) {
		t.Fatalf("unavailable: receipt %+v, targets %+v", receipt, targets)
	}

	// The DDL declares an index the snapshot lacks: the snapshot is from a
	// different schema, so it must not replace the declared target.
	ddl := append(slices.Clone(observedIndexDDL), "CREATE INDEX RecordsByPayload ON Records (Payload)")
	targets, receipt = mergeProfileObservedIndexes(ddl, observedBackingSnapshot(), nil)
	if receipt.Status != profileIndexObservationRejected || !strings.Contains(receipt.Error, "RecordsByPayload") ||
		receipt.Indexes == nil || *receipt.Indexes != 1 || !sameScanTargets(targets, profileDDLScanTargets(ddl)) {
		t.Fatalf("rejected: receipt %+v, targets %+v", receipt, targets)
	}

	// The snapshot names a table the DDL does not have.
	snapshot := append(observedBackingSnapshot(), spanalyzer.MutationCountIndexObservation{Table: "Other", Name: "OtherByX", Type: "INDEX", State: "READ_WRITE", Columns: []string{"X"}})
	if _, receipt = mergeProfileObservedIndexes(observedIndexDDL, snapshot, nil); receipt.Status != profileIndexObservationRejected {
		t.Fatalf("foreign table: receipt %+v", receipt)
	}

	// No observer, or DDL the analyzer cannot model, reports nothing.
	called := false
	observe := func(context.Context, *spanner.Client) ([]spanalyzer.MutationCountIndexObservation, error) {
		called = true
		return nil, nil
	}
	if targets, receipt := profileObservedScanTargets(t.Context(), nil, nil, observedIndexDDL); receipt != nil || !sameScanTargets(targets, declared) {
		t.Fatalf("nil observer: receipt %+v", receipt)
	}
	if targets, receipt := profileObservedScanTargets(t.Context(), observe, nil, []string{"CREATE TABLE Broken ("}); receipt != nil || targets != nil || called {
		t.Fatalf("unmodeled DDL: targets %+v, receipt %+v, observed %v", targets, receipt, called)
	}
}

func sameScanTargets(a, b []plancontract.ScanTarget) bool {
	key := func(targets []plancontract.ScanTarget) []string {
		var out []string
		for _, target := range targets {
			out = append(out, target.Kind+"\x00"+target.Name+"\x00"+strings.Join(target.KeyColumns, ","))
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(key(a), key(b))
}

// The attached path observes the --database itself and records the outcome
// beside the unverified --scan-ddl source; a failed snapshot keeps the
// declared targets and the capture.
func TestProfileDatabaseScanDDLIndexObservation(t *testing.T) {
	t.Setenv("SPANNER_EMULATOR_HOST", "127.0.0.1:1")
	dir := t.TempDir()
	workload := filepath.Join(dir, "workload.json")
	writeTestFile(t, workload, `{"version":"v1alpha1","pairs":[{"case_id":"notes",
		"baseline_sql":"UPDATE Logs SET Tag='x' WHERE Note=@note",
		"candidate_sql":"UPDATE Logs SET Tag='x' WHERE Note=@note",
		"bindings":{"note":{"type":{"code":"STRING"},"value":"n"}}}]}`)
	scanDDL := filepath.Join(dir, "schema.sql")
	writeTestFile(t, scanDDL, `CREATE TABLE Logs (Shard INT64 NOT NULL, Id INT64 NOT NULL, Note STRING(MAX), Tag STRING(MAX)) PRIMARY KEY (Shard, Id);
CREATE INDEX LogsByNote ON Logs(Note)`)
	const db = "projects/p/instances/i/databases/d"
	for _, tc := range []struct {
		name     string
		snapshot []spanalyzer.MutationCountIndexObservation
		err      error
		status   string
	}{
		{"observed", []spanalyzer.MutationCountIndexObservation{{Table: "Logs", Name: "LogsByNote", Type: "INDEX", State: "READ_WRITE", Columns: []string{"Note"}}}, nil, profileIndexObservationObserved},
		{"different database", []spanalyzer.MutationCountIndexObservation{{Table: "Logs", Name: "LogsByNote", Type: "INDEX", State: "READ_WRITE", Columns: []string{"Tag"}}}, nil, profileIndexObservationRejected},
		{"unavailable", nil, errors.New("INFORMATION_SCHEMA denied"), profileIndexObservationUnavailable},
		{"undeclared table", []spanalyzer.MutationCountIndexObservation{
			{Table: "Logs", Name: "LogsByNote", Type: "INDEX", State: "READ_WRITE", Columns: []string{"Note"}},
			{Table: "other.Unrelated", Name: "other.UnrelatedByValue", Type: "INDEX", State: "READ_WRITE", Columns: []string{"Value"}},
		}, nil, profileIndexObservationObserved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &fakeProfileWriteAPI{result: profileFixtureResultSet(t, "update_base", nil)}
			var observedDB []*spanner.Client
			deps := profileDatabaseDeps{
				NewClient: func(ctx context.Context, database string) (*spanner.Client, error) {
					return spanner.NewClient(ctx, database)
				},
				NewWriter: func(context.Context, string) (*profileWriter, func() error, error) {
					return &profileWriter{api: api, session: "s"}, func() error { return nil }, nil
				},
				ObserveIndexes: func(_ context.Context, client *spanner.Client) ([]spanalyzer.MutationCountIndexObservation, error) {
					observedDB = append(observedDB, client)
					return tc.snapshot, tc.err
				},
			}
			report, err := captureAndCompareProfiles(t.Context(), profileDatabaseOptions{Database: db, WorkloadPath: workload, RollbackDML: true, ScanDDLPath: scanDDL}, deps)
			if err != nil {
				t.Fatal(err)
			}
			if len(observedDB) != 1 || observedDB[0] == nil {
				t.Fatalf("observed %d clients", len(observedDB))
			}
			schema := report.ScanSchema
			if schema == nil || schema.Source != "local_ddl_unverified" || schema.IndexObservation == nil || schema.IndexObservation.Status != tc.status ||
				schema.IndexObservation.Scope != profileIndexScopeScanDDLTables {
				t.Fatalf("scan schema = %+v", schema)
			}
			// The declared LogsByNote key still yields the one-column prefix.
			scans := report.Comparisons[0].Baseline.Scans
			if len(scans) != 1 || scans[0].Access == nil || scans[0].Access.LeadingEqualityPrefix == nil || *scans[0].Access.LeadingEqualityPrefix != 1 {
				t.Fatalf("scans = %+v", scans)
			}
		})
	}
}

// scopedObservationDDL declares one table in a named schema with one index;
// the attached database also holds other.Unrelated, which it does not declare.
var scopedObservationDDL = []string{
	"CREATE SCHEMA app",
	"CREATE TABLE app.Logs (Shard INT64 NOT NULL, Id INT64 NOT NULL, Note STRING(MAX), Tag STRING(MAX)) PRIMARY KEY (Shard, Id)",
	"CREATE INDEX app.LogsByNote ON app.Logs(Note)",
}

func scopedLogsIndex(table string, columns ...string) spanalyzer.MutationCountIndexObservation {
	return spanalyzer.MutationCountIndexObservation{Table: table, Name: "app.LogsByNote", Type: "INDEX", State: "READ_WRITE", Columns: columns}
}

// unrelatedIndexes are on a table --scan-ddl does not declare: a regular
// index, a foreign-key backing index, an index in a state and on a column the
// analyzer would reject, and the table's primary key.
var unrelatedIndexes = []spanalyzer.MutationCountIndexObservation{
	{Table: "other.Unrelated", Name: "other.UnrelatedByValue", Type: "INDEX", State: "READ_WRITE", Columns: []string{"Value"}},
	{Table: "other.Unrelated", Name: "other.IDX_Unrelated_Ref_U_0123456789ABCDEF", Type: "INDEX", State: "READ_WRITE", Managed: true, Columns: []string{"Ref"}},
	{Table: "Unrelated", Name: "Building", Type: "INDEX", State: "WRITE_ONLY", Columns: []string{"NoSuchColumn"}},
	{Table: "other.Unrelated", Name: "PRIMARY_KEY", Type: "PRIMARY_KEY", State: "", Columns: []string{"Id"}},
}

func TestProfileScopedObservedIndexes(t *testing.T) {
	observe := func(snapshot []spanalyzer.MutationCountIndexObservation, err error) profileIndexObserver {
		return func(context.Context, *spanner.Client) ([]spanalyzer.MutationCountIndexObservation, error) {
			return snapshot, err
		}
	}
	intp := func(n int) *int { return &n }
	for _, tc := range []struct {
		name             string
		snapshot         []spanalyzer.MutationCountIndexObservation
		err              error
		status, errText  string
		indexes, ignored *int
		ignoredManaged   *int
	}{
		{"declared named schema with unrelated indexes", append([]spanalyzer.MutationCountIndexObservation{scopedLogsIndex("app.Logs", "Note")}, unrelatedIndexes...), nil,
			profileIndexObservationObserved, "", intp(1), intp(3), intp(1)},
		{"table names compare case-insensitively", []spanalyzer.MutationCountIndexObservation{scopedLogsIndex("APP.logs", "Note")}, nil,
			profileIndexObservationObserved, "", intp(1), intp(0), intp(0)},
		{"declared index missing", unrelatedIndexes, nil,
			profileIndexObservationRejected, "snapshot omits declared index app.LogsByNote", intp(0), intp(3), intp(1)},
		{"declared index disagrees", append([]spanalyzer.MutationCountIndexObservation{scopedLogsIndex("app.Logs", "Tag")}, unrelatedIndexes...), nil,
			profileIndexObservationRejected, "snapshot disagrees with declared index app.LogsByNote", intp(1), intp(3), intp(1)},
		{"unavailable", nil, errors.New("INFORMATION_SCHEMA denied"),
			profileIndexObservationUnavailable, "INFORMATION_SCHEMA denied", nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			targets, receipt := profileScopedObservedScanTargets(t.Context(), observe(tc.snapshot, tc.err), nil, scopedObservationDDL)
			if receipt == nil || receipt.Status != tc.status || receipt.Scope != profileIndexScopeScanDDLTables || !strings.Contains(receipt.Error, tc.errText) {
				t.Fatalf("receipt = %+v", receipt)
			}
			if !equalIntPtr(receipt.Indexes, tc.indexes) || !equalIntPtr(receipt.IgnoredIndexes, tc.ignored) || !equalIntPtr(receipt.IgnoredManaged, tc.ignoredManaged) {
				t.Fatalf("counts: indexes %v, ignored %v, ignored managed %v", receipt.Indexes, receipt.IgnoredIndexes, receipt.IgnoredManaged)
			}
			names := map[string]string{}
			for _, target := range targets {
				// The catalog also lists built-in INFORMATION_SCHEMA and
				// SPANNER_SYS tables; only declared objects matter here.
				if strings.HasPrefix(strings.ToLower(target.Name), "other.") || strings.EqualFold(target.BaseTable, "Unrelated") {
					t.Fatalf("undeclared target %+v", target)
				}
				names[target.Name] = target.IndexOrigin
			}
			// The declared table and index stay targets, the index observed or
			// from the DDL.
			if _, ok := names["app.Logs"]; !ok {
				t.Fatalf("targets lack app.Logs")
			}
			if _, ok := names["app.LogsByNote"]; !ok {
				t.Fatalf("targets lack app.LogsByNote")
			}
			if wantObserved := tc.status == profileIndexObservationObserved; (names["app.LogsByNote"] == "observed_snapshot") != wantObserved {
				t.Fatalf("app.LogsByNote origin %q", names["app.LogsByNote"])
			}
		})
	}
}

func equalIntPtr(a, b *int) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// The scoped snapshot still binds the base-table scan to the generated
// backing index scan, and owned databases keep the strict whole-snapshot
// reconciliation, which rejects an index on an undeclared table.
func TestProfileScopedObservedIndexesKeepSourceBindingAndStrictPaths(t *testing.T) {
	snapshot := append(observedBackingSnapshot(), unrelatedIndexes...)
	observe := func(context.Context, *spanner.Client) ([]spanalyzer.MutationCountIndexObservation, error) {
		return snapshot, nil
	}
	targets, receipt := profileScopedObservedScanTargets(t.Context(), observe, nil, observedIndexDDL)
	if receipt.Status != profileIndexObservationObserved || *receipt.Managed != 1 || *receipt.IgnoredIndexes != 3 {
		t.Fatalf("receipt = %+v", receipt)
	}
	index, base := observedBackingScans(t, targets)
	if index.Access.LeadingEqualityPrefix == nil || *index.Access.LeadingEqualityPrefix != 1 ||
		base.Access.SourceIndexScan == nil || *base.Access.SourceIndexScan != 6 || base.Access.RelationshipHint != "index_back_join_candidate" {
		t.Fatalf("scoped access: index %+v, base %+v", index.Access, base.Access)
	}
	i := slices.IndexFunc(targets, func(target plancontract.ScanTarget) bool { return target.Name == observedBackingIndex })
	if i < 0 || !slices.Equal(targets[i].InferredConstraintSelectors, []string{"RecordsTagRef:referencing"}) {
		t.Fatalf("backing target = %+v", targets)
	}

	_, strict := mergeProfileObservedIndexes(observedIndexDDL, snapshot, nil)
	if strict.Status != profileIndexObservationRejected || strict.Scope != "" || !strings.Contains(strict.Error, "refers to table absent from DDL") {
		t.Fatalf("owned receipt = %+v", strict)
	}
	model, err := spanalyzer.NewMutationCountAnalyzer(strings.Join(observedIndexDDL, ";\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := model.WithObservedIndexes(model.SchemaSHA256(), snapshot); err == nil || !strings.Contains(err.Error(), "refers to table absent from DDL") {
		t.Fatalf("mutation estimator err = %v", err)
	}
}
