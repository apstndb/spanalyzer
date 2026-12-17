//go:build integration && omni

package querycli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/protobuf/encoding/protojson"
)

// mapLookupDDL gives a two-column primary key with an index on each
// component and a one-column key reached through a grouped index scan.
const mapLookupDDL = `CREATE TABLE Logs (Shard INT64 NOT NULL, Id INT64 NOT NULL, Note STRING(MAX), Tag STRING(MAX)) PRIMARY KEY (Shard, Id);
CREATE INDEX LogsByNote ON Logs (Note);
CREATE INDEX LogsById ON Logs (Id);
CREATE TABLE HistTbl (HistUuid STRING(36) NOT NULL, SeqId INT64 NOT NULL, Payload STRING(100) NOT NULL) PRIMARY KEY (HistUuid);
CREATE INDEX HistBySeq ON HistTbl (SeqId);`

func TestIntegrationPlanReportMapLookupsOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	clients := spanemuboost.SetupClients(t, runtime,
		spanemuboost.WithRandomDatabaseID(),
		spanemuboost.ForceSchemaTeardown(),
		spanemuboost.WithSetupDDLs(querygenIntegrationDDLs(t, "map-lookups.sql", mapLookupDDL)),
	)
	_, err := clients.Client.Apply(t.Context(), []*spanner.Mutation{
		spanner.Insert("Logs", []string{"Shard", "Id", "Note", "Tag"}, []any{int64(1), int64(10), "n", "b"}),
		spanner.Insert("Logs", []string{"Shard", "Id", "Note", "Tag"}, []any{int64(2), int64(10), "n", "a"}),
		spanner.Insert("HistTbl", []string{"HistUuid", "SeqId", "Payload"}, []any{"u1", int64(1), "p"}),
		spanner.Insert("HistTbl", []string{"HistUuid", "SeqId", "Payload"}, []any{"u2", int64(1), ""}),
	})
	if err != nil {
		t.Fatal(err)
	}
	analyzer := &spannerPlanReportAnalyzer{clients: clients}
	params := map[string]any{"note": "n", "id": int64(10), "shard": int64(1), "s": "10"}
	for _, tc := range []struct {
		name, sql string
		// source is the index scan expected to feed the base-table lookup;
		// empty means no lookup may claim a physical source.
		source string
	}{
		{"map_sort_limit", mapLookupSortLimit, "LogsByNote"},
		{"map_aggregate", mapLookupAggregate, "HistBySeq"},
		{"MapAggregateEquality", strings.Replace(mapLookupAggregate, "SeqId>=@id", "SeqId=@id", 1), "HistBySeq"},
		{"MapAggregateMax", "SELECT SeqId, MAX(Payload) AS p FROM HistTbl@{FORCE_INDEX=HistBySeq} WHERE SeqId>=@id GROUP BY SeqId", "HistBySeq"},
		{"invariant_param", invariantParam, "LogsById"},
		{"invariant_literal", invariantLiteral, "LogsById"},
		{"InvariantNegativeLiteral", strings.Replace(invariantLiteral, "Id=10", "Id=-5", 1), "LogsById"},
		// Controls: a range binds both components from the index; a cast
		// parameter is not an invariant, and the optimizer then reads Id from
		// the index too.
		{"InvariantRange", strings.Replace(invariantParam, "Id=@id", "Id>=@id", 1), "LogsById"},
		{"InvariantCast", strings.Replace(invariantParam, "Id=@id", "Id=CAST(@s AS INT64)", 1), "LogsById"},
		{"invariant_only", invariantOnly, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt := spanner.Statement{SQL: "@{OPTIMIZER_VERSION=9} " + tc.sql, Params: map[string]any{}}
			for name, value := range params {
				if strings.Contains(tc.sql, "@"+name) {
					stmt.Params[name] = value
				}
			}
			plan, err := analyzer.AnalyzePlan(t.Context(), stmt, false)
			if err != nil {
				t.Fatal(err)
			}
			if dir := os.Getenv("SPANALYZER_SCAN_RELATIONSHIP_EVIDENCE"); dir != "" && strings.ToLower(tc.name) == tc.name {
				payload, err := protojson.Marshal(plan)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "omni_"+tc.name+"_r4lts3.json"), payload, 0600); err != nil {
					t.Fatal(err)
				}
			}
			paths := planReportAccessPaths(plan, mapLookupTargets)
			annotateScanRelationships(stmt.SQL, plan, paths, mapLookupTargets)
			lookups := 0
			for _, path := range paths {
				if path.ScanTargetKind != "table" || path.LeadingEqualityPrefix == nil ||
					*path.LeadingEqualityPrefix != int64(len(path.KeyColumns)) {
					if path.PhysicalSourceIndexScan != nil {
						t.Errorf("scan %d (%s) has physical source %d", path.ScanIndex, path.ScanTarget, *path.PhysicalSourceIndexScan)
					}
					continue
				}
				lookups++
				switch {
				case tc.source == "" && path.PhysicalSourceIndexScan != nil:
					t.Errorf("scan %d claims physical source %d", path.ScanIndex, *path.PhysicalSourceIndexScan)
				case tc.source != "" && path.PhysicalSourceIndexScan == nil:
					t.Errorf("scan %d has no physical source", path.ScanIndex)
				case tc.source != "" && !slices.ContainsFunc(paths, func(p planReportAccessPath) bool {
					return p.ScanIndex == *path.PhysicalSourceIndexScan && p.ScanTarget == tc.source
				}):
					t.Errorf("scan %d points to %d, want a %s scan", path.ScanIndex, *path.PhysicalSourceIndexScan, tc.source)
				}
			}
			if lookups != 1 {
				t.Errorf("complete base-table lookups = %d, want 1", lookups)
			}
			if t.Failed() {
				for _, path := range paths {
					t.Logf("%d %s: hint %q, physical %v, predicates %+v", path.ScanIndex, path.ScanTarget, path.RelationshipHint, path.PhysicalSourceIndexScan, path.SeekKeyPredicates)
				}
			}
		})
	}
}
