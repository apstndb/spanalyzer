//go:build integration && omni

package querycli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"cloud.google.com/go/spanner"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/protobuf/encoding/protojson"
)

const scanRelationshipDDL = `CREATE TABLE Records (
 Tenant INT64 NOT NULL,
 Id INT64 NOT NULL,
 Tag STRING(20),
 Payload STRING(MAX)
) PRIMARY KEY (Tenant, Id);
CREATE INDEX RecordsByTag ON Records (Tag);
CREATE TABLE Owners (Tenant INT64 NOT NULL, Id INT64 NOT NULL) PRIMARY KEY (Tenant, Id);`

func TestIntegrationPlanReportScanRelationshipsOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	clients := spanemuboost.SetupClients(t, runtime,
		spanemuboost.WithRandomDatabaseID(),
		spanemuboost.WithSetupDDLs(querygenIntegrationDDLs(t, "scan-relationships.sql", scanRelationshipDDL)),
	)
	_, err := clients.Client.Apply(t.Context(), []*spanner.Mutation{
		spanner.Insert("Records", []string{"Tenant", "Id", "Tag", "Payload"}, []any{int64(1), int64(1), "selected", "before"}),
		spanner.Insert("Owners", []string{"Tenant", "Id"}, []any{int64(1), int64(1)}),
	})
	if err != nil {
		t.Fatal(err)
	}
	analyzer := &spannerPlanReportAnalyzer{clients: clients}
	const filtered = "SELECT r.Payload FROM Records@{FORCE_INDEX=RecordsByTag} r WHERE r.Tag=@tag"
	const selfJoin = "SELECT r.Payload FROM Records@{FORCE_INDEX=RecordsByTag} r JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} Records@{FORCE_INDEX=_BASE_TABLE} s ON r.Id+1=s.Id AND r.Tenant=s.Tenant WHERE r.Tag=@tag AND s.Payload='before'"
	for _, tc := range []struct {
		name, sql string
		dml       bool
		physical  int
		hint      string
	}{
		{"Direct", filtered, false, 1, "index_back_join_candidate"},
		{"Join", "SELECT r.Payload FROM Records@{FORCE_INDEX=RecordsByTag} r JOIN Owners o ON r.Id=o.Id AND r.Tenant=o.Tenant WHERE r.Tag=@tag", false, 1, "index_back_join_candidate"},
		{"Derived", "SELECT d.Payload FROM (" + filtered + ") d", false, 1, "index_back_join_candidate"},
		// A single-use CTE and these single-target writes each have one
		// logical Records reference. UNION below introduces a second one.
		{"CTE", "WITH d AS (" + filtered + ") SELECT d.Payload FROM d", false, 1, "index_back_join_candidate"},
		{"Scalar", "SELECT (" + filtered + " LIMIT 1) AS Payload", false, 1, "index_back_join_candidate"},
		{"Union", filtered + " UNION ALL SELECT r.Payload FROM Records@{FORCE_INDEX=_BASE_TABLE} r WHERE r.Id=2", false, 1, ""},
		{"Update", "UPDATE Records@{FORCE_INDEX=RecordsByTag} SET Payload=CONCAT(Payload, ' updated') WHERE Tag=@tag", true, 1, "index_back_join_candidate"},
		{"Delete", "DELETE FROM Records@{FORCE_INDEX=RecordsByTag} WHERE Tag=@tag AND Payload='before'", true, 1, "index_back_join_candidate"},
		{"SelfJoin", selfJoin, false, 1, "self_join_input"},
		{"NestedSelfJoin", "WITH d AS (" + selfJoin + ") SELECT d.Payload FROM d", false, 1, "self_join_input"},
		{"CoveringSelfJoin", "SELECT r.Id FROM Records@{FORCE_INDEX=RecordsByTag} r JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} Records@{FORCE_INDEX=_BASE_TABLE} s ON r.Id=s.Id AND r.Tenant=s.Tenant WHERE r.Tag=@tag AND s.Payload='before'", false, 1, "self_join_input"},
		{"UnrelatedKey", "SELECT r.Id FROM Records@{FORCE_INDEX=RecordsByTag} r JOIN Owners o ON r.Tenant=o.Tenant JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=TRUE} Records@{FORCE_INDEX=_BASE_TABLE} s ON s.Id=o.Id AND s.Tenant=o.Tenant WHERE r.Tag=@tag AND s.Payload='before'", false, 0, "self_join_input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt := spanner.NewStatement("@{OPTIMIZER_VERSION=9} " + tc.sql)
			stmt.Params["tag"] = "selected"
			plan, err := analyzer.AnalyzePlan(t.Context(), stmt, tc.dml)
			if err != nil {
				t.Fatal(err)
			}
			if dir := os.Getenv("SPANALYZER_SCAN_RELATIONSHIP_EVIDENCE"); dir != "" {
				payload, err := protojson.MarshalOptions{Multiline: true, Indent: "  "}.Marshal(plan)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, tc.name+".json"), payload, 0600); err != nil {
					t.Fatal(err)
				}
			}
			paths := planReportAccessPaths(plan, scanRelationshipTargets)
			annotateScanRelationships(stmt.SQL, plan, paths, scanRelationshipTargets)
			var physical, recordScans, fullRecordLookups int
			var indexPresent bool
			for _, path := range paths {
				if path.RelationshipHint != "" && path.BaseTable != "Records" {
					t.Errorf("unexpected relationship on %s: %s", path.ScanTarget, path.RelationshipHint)
				}
				if path.ScanTargetKind == "secondary_index" && path.ScanTarget == "RecordsByTag" {
					indexPresent = true
				}
				if path.ScanTargetKind == "table" && path.BaseTable == "Records" {
					recordScans++
					if path.LeadingEqualityPrefix != nil && *path.LeadingEqualityPrefix == int64(len(path.KeyColumns)) {
						fullRecordLookups++
					}
					if tc.hint != "index_back_join_candidate" && path.RelationshipHint != tc.hint {
						t.Errorf("scan %d hint = %q, want %q", path.ScanIndex, path.RelationshipHint, tc.hint)
					}
				}
				if path.PhysicalSourceIndexScan != nil {
					physical++
					if path.ScanTargetKind != "table" || path.BaseTable != "Records" ||
						!slices.ContainsFunc(paths, func(p planReportAccessPath) bool {
							return p.ScanIndex == *path.PhysicalSourceIndexScan && p.ScanTarget == "RecordsByTag"
						}) {
						t.Errorf("scan %d points to unexpected physical source %d", path.ScanIndex, *path.PhysicalSourceIndexScan)
					}
					if path.RelationshipHint != tc.hint {
						t.Errorf("physical scan %d hint = %q, want %q", path.ScanIndex, path.RelationshipHint, tc.hint)
					}
				}
				if path.RelationshipHint == "index_back_join_candidate" {
					if path.SourceIndexScan == nil || path.PhysicalSourceIndexScan == nil || *path.SourceIndexScan != *path.PhysicalSourceIndexScan {
						t.Errorf("scan %d lost the legacy candidate/source pair", path.ScanIndex)
					}
				} else if path.SourceIndexScan != nil {
					t.Errorf("scan %d has source_index_scan without candidate hint", path.ScanIndex)
				}
			}
			if tc.name == "UnrelatedKey" && (!indexPresent || fullRecordLookups == 0) {
				t.Error("control requires the same-table index and a separate complete primary-key lookup")
			}
			if recordScans == 0 || physical != tc.physical {
				t.Errorf("record base scans = %d, proven physical sources = %d, want %d sources", recordScans, physical, tc.physical)
				for _, path := range paths {
					t.Logf("%d %s: hint %q, key predicates %+v", path.ScanIndex, path.ScanTarget, path.RelationshipHint, path.SeekKeyPredicates)
				}
			}

		})
	}
	row, err := clients.Client.Single().ReadRow(t.Context(), "Records", spanner.Key{int64(1), int64(1)}, []string{"Payload"})
	if err != nil {
		t.Fatal(err)
	}
	var payload string
	if err := row.Column(0, &payload); err != nil || payload != "before" {
		t.Fatalf("DML PLAN changed data: %q, %v", payload, err)
	}
}
