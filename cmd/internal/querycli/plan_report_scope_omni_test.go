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

// scopeDDL has a noncovering index, so a read of Payload through HistBySeq
// needs a back join to HistTbl.
const scopeDDL = `CREATE TABLE HistTbl (HistUuid STRING(36) NOT NULL, SeqId INT64 NOT NULL, Payload STRING(MAX)) PRIMARY KEY (HistUuid);
CREATE INDEX HistBySeq ON HistTbl(SeqId);
CREATE VIEW HistView SQL SECURITY INVOKER AS SELECT HistTbl.HistUuid, HistTbl.Payload FROM HistTbl`

// TestIntegrationPlanReportScopeOnOmni replays scopeCases. With
// SPANALYZER_SCAN_RELATIONSHIP_EVIDENCE set, it writes the plans there as the
// omni_scope_* fixtures. The seeded row must be unchanged afterwards.
func TestIntegrationPlanReportScopeOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	clients := spanemuboost.SetupClients(t, runtime,
		spanemuboost.WithRandomDatabaseID(),
		spanemuboost.ForceSchemaTeardown(),
		spanemuboost.WithSetupDDLs(querygenIntegrationDDLs(t, "scope.sql", scopeDDL)),
	)
	if _, err := clients.Client.Apply(t.Context(), []*spanner.Mutation{
		spanner.Insert("HistTbl", []string{"HistUuid", "SeqId", "Payload"}, []any{"h1", int64(1), "before"}),
	}); err != nil {
		t.Fatal(err)
	}
	analyzer := &spannerPlanReportAnalyzer{clients: clients}
	for _, tc := range scopeCases {
		t.Run(tc.name, func(t *testing.T) {
			stmt := spanner.Statement{SQL: "@{OPTIMIZER_VERSION=9} " + tc.sql, Params: map[string]any{"id": int64(1)}}
			plan, err := analyzer.AnalyzePlan(t.Context(), stmt, tc.dml)
			if err != nil {
				t.Fatal(err)
			}
			if dir := os.Getenv("SPANALYZER_SCAN_RELATIONSHIP_EVIDENCE"); dir != "" {
				payload, err := protojson.Marshal(plan)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "omni_scope_"+tc.name+"_r4lts3.json"), payload, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if got := scopeRelationships(stmt.SQL, plan); !slices.Equal(got, tc.want) {
				t.Errorf("got %q\nwant %q", got, tc.want)
			}
		})
	}
	row, err := clients.Client.Single().ReadRow(t.Context(), "HistTbl", spanner.Key{"h1"}, []string{"Payload"})
	if err != nil {
		t.Fatal(err)
	}
	var payload string
	if err := row.Column(0, &payload); err != nil || payload != "before" {
		t.Fatalf("PLAN changed the seeded row: %q, %v", payload, err)
	}
}
