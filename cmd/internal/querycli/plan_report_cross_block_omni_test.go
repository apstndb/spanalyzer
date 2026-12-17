//go:build integration && omni

package querycli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/protobuf/encoding/protojson"
)

// TestIntegrationPlanReportCrossBlockLookupsOnOmni replays crossBlockLookups.
// With SPANALYZER_SCAN_RELATIONSHIP_EVIDENCE set, it writes the plans there as
// the omni_cross_* fixtures.
const crossBlockViewDDL = "CREATE VIEW LogsView SQL SECURITY INVOKER AS SELECT Logs.Shard, Logs.Id, Logs.Tag FROM Logs"

func TestIntegrationPlanReportCrossBlockLookupsOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	clients := spanemuboost.SetupClients(t, runtime,
		spanemuboost.WithRandomDatabaseID(),
		spanemuboost.ForceSchemaTeardown(),
		spanemuboost.WithSetupDDLs(querygenIntegrationDDLs(t, "cross-block.sql", mapLookupDDL+";\n"+crossBlockViewDDL)),
	)
	if _, err := clients.Client.Apply(t.Context(), []*spanner.Mutation{
		spanner.Insert("Logs", []string{"Shard", "Id", "Note", "Tag"}, []any{int64(1), int64(10), "n", "b"}),
		spanner.Insert("Logs", []string{"Shard", "Id", "Note", "Tag"}, []any{int64(2), int64(10), "n", "a"}),
	}); err != nil {
		t.Fatal(err)
	}
	analyzer := &spannerPlanReportAnalyzer{clients: clients}
	for _, tc := range crossBlockLookups {
		t.Run(tc.name, func(t *testing.T) {
			stmt := spanner.Statement{SQL: "@{OPTIMIZER_VERSION=9} " + tc.sql, Params: map[string]any{}}
			for name, value := range map[string]any{"note": "n", "id": int64(10)} {
				if strings.Contains(tc.sql, "@"+name) {
					stmt.Params[name] = value
				}
			}
			plan, err := analyzer.AnalyzePlan(t.Context(), stmt, false)
			if err != nil {
				t.Fatal(err)
			}
			if dir := os.Getenv("SPANALYZER_SCAN_RELATIONSHIP_EVIDENCE"); dir != "" {
				payload, err := protojson.Marshal(plan)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "omni_cross_"+tc.name+"_r4lts3.json"), payload, 0600); err != nil {
					t.Fatal(err)
				}
			}
			got := crossBlockRelationships(t, stmt.SQL, plan, tc.refs)
			if len(got) != len(tc.want) {
				t.Errorf("relationships = %v, want %v", got, tc.want)
			}
			for scan, want := range tc.want {
				if got[scan] != want {
					t.Errorf("scan %d = %q, want %q (all %v)", scan, got[scan], want, got)
				}
			}
		})
	}
}
