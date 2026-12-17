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

// joinEliminationDDL has a NOT NULL foreign key from Child to Parent, so a
// join to Parent on that key cannot remove or duplicate Child rows and the
// optimizer may drop the Parent scan.
const joinEliminationDDL = `CREATE TABLE Parent (Id INT64 NOT NULL) PRIMARY KEY (Id);
CREATE TABLE Child (Id INT64 NOT NULL, Pid INT64 NOT NULL, CONSTRAINT FK_ChildParent FOREIGN KEY (Pid) REFERENCES Parent (Id)) PRIMARY KEY (Id);
CREATE TABLE Events (Id INT64 NOT NULL, Seq INT64 NOT NULL, Payload STRING(MAX)) PRIMARY KEY (Id);
CREATE INDEX BySeq ON Events(Seq);
CREATE VIEW ParentView SQL SECURITY INVOKER AS SELECT Parent.Id FROM Parent`

// TestIntegrationPlanReportJoinEliminationOnOmni replays joinEliminationCases.
// With SPANALYZER_SCAN_RELATIONSHIP_EVIDENCE set, it writes the plans there as
// the omni_join_elim_* fixtures.
func TestIntegrationPlanReportJoinEliminationOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	clients := spanemuboost.SetupClients(t, runtime,
		spanemuboost.WithRandomDatabaseID(),
		spanemuboost.ForceSchemaTeardown(),
		spanemuboost.WithSetupDDLs(querygenIntegrationDDLs(t, "join-elimination.sql", joinEliminationDDL)),
	)
	analyzer := &spannerPlanReportAnalyzer{clients: clients}
	for _, tc := range joinEliminationCases {
		t.Run(tc.name, func(t *testing.T) {
			stmt := spanner.Statement{SQL: "@{OPTIMIZER_VERSION=9} " + tc.sql}
			plan, err := analyzer.AnalyzePlan(t.Context(), stmt, false)
			if err != nil {
				t.Fatal(err)
			}
			if dir := os.Getenv("SPANALYZER_SCAN_RELATIONSHIP_EVIDENCE"); dir != "" {
				payload, err := protojson.Marshal(plan)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "omni_join_elim_"+tc.name+"_r4lts3.json"), payload, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if got := joinEliminationRelationships(stmt.SQL, plan, joinEliminationTargets); !slices.Equal(got, tc.want) {
				t.Errorf("declared tables:\n got %q\nwant %q", got, tc.want)
			}
			if got := joinEliminationRelationships(stmt.SQL, plan, nil); !slices.Equal(got, tc.scansOnly) {
				t.Errorf("observed scans only:\n got %q\nwant %q", got, tc.scansOnly)
			}
		})
	}
}
