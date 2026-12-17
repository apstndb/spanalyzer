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

// chainedLookupDDL is a four-table chain. A forced CustomersByStatus scan on
// the second table needs a base-table back join; OrdersByTotal covers the
// third table's join keys and serves as a control without a back join.
// TestGroups and Entries hold the correlated and apply guard controls.
const chainedLookupDDL = `CREATE TABLE Regions (RegionId INT64 NOT NULL, Name STRING(20)) PRIMARY KEY (RegionId);
CREATE TABLE Customers (
 Tenant INT64 NOT NULL,
 CustomerId INT64 NOT NULL,
 RegionId INT64,
 Status STRING(20),
 Name STRING(MAX)
) PRIMARY KEY (Tenant, CustomerId);
CREATE INDEX CustomersByStatus ON Customers (Status);
CREATE TABLE Orders (Tenant INT64 NOT NULL, CustomerId INT64 NOT NULL, OrderId INT64 NOT NULL, Total INT64) PRIMARY KEY (Tenant, CustomerId, OrderId);
CREATE INDEX OrdersByTotal ON Orders (Total);
CREATE TABLE Shipments (Tenant INT64 NOT NULL, OrderId INT64 NOT NULL, Carrier STRING(20)) PRIMARY KEY (Tenant, OrderId);
CREATE TABLE TestGroups (G STRING(MAX) NOT NULL, Kind STRING(MAX) NOT NULL, Token STRING(MAX), Flag STRING(MAX)) PRIMARY KEY (G);
CREATE TABLE Entries (G STRING(MAX) NOT NULL, Kind STRING(MAX) NOT NULL, Item STRING(MAX) NOT NULL, Seq INT64 NOT NULL) PRIMARY KEY (G, Kind, Item, Seq);`

func TestIntegrationPlanReportChainedLookupsOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	clients := spanemuboost.SetupClients(t, runtime,
		spanemuboost.WithRandomDatabaseID(),
		spanemuboost.ForceSchemaTeardown(),
		spanemuboost.WithSetupDDLs(querygenIntegrationDDLs(t, "chained-lookups.sql", chainedLookupDDL)),
	)
	_, err := clients.Client.Apply(t.Context(), []*spanner.Mutation{
		spanner.Insert("Regions", []string{"RegionId", "Name"}, []any{int64(1), "west"}),
		spanner.Insert("Regions", []string{"RegionId", "Name"}, []any{int64(2), "east"}),
		spanner.Insert("Customers", []string{"Tenant", "CustomerId", "RegionId", "Status", "Name"}, []any{int64(1), int64(10), int64(1), "open", "Ann"}),
		spanner.Insert("Customers", []string{"Tenant", "CustomerId", "RegionId", "Status", "Name"}, []any{int64(1), int64(11), int64(2), "open", "Bob"}),
		spanner.Insert("Customers", []string{"Tenant", "CustomerId", "RegionId", "Status", "Name"}, []any{int64(1), int64(12), int64(1), "closed", "Cy"}),
		spanner.Insert("Orders", []string{"Tenant", "CustomerId", "OrderId", "Total"}, []any{int64(1), int64(10), int64(100), int64(5)}),
		spanner.Insert("Orders", []string{"Tenant", "CustomerId", "OrderId", "Total"}, []any{int64(1), int64(12), int64(101), int64(7)}),
		spanner.Insert("Shipments", []string{"Tenant", "OrderId", "Carrier"}, []any{int64(1), int64(100), "ship"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"status": "open", "region": "west", "hi": int64(10), "skip": int64(3), "g": "x"}

	// The chain is realistic only if it returns the joined row.
	read := spanner.Statement{SQL: "@{OPTIMIZER_VERSION=9} " + chainedLookupBatch, Params: map[string]any{"status": "open", "region": "west"}}
	var rows []string
	err = clients.Client.Single().Query(t.Context(), read).Do(func(row *spanner.Row) error {
		var name, carrier string
		var total int64
		if err := row.Columns(&name, &total, &carrier); err != nil {
			return err
		}
		rows = append(rows, name+"/"+carrier)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rows, []string{"Ann/ship"}) {
		t.Fatalf("chain rows = %v", rows)
	}

	analyzer := &spannerPlanReportAnalyzer{clients: clients}
	wrap := func(sql string) string {
		return strings.Replace(sql, "SELECT c.Name, o.Total, s.Carrier", "SELECT c.Name", 1)
	}
	// lookups counts complete Customers primary-key lookups; proven counts those
	// whose physical source is the CustomersByStatus scan.
	type lookups struct {
		total, proven int
		hint          string
	}
	type seek struct {
		target string
		prefix int64
		kinds  []string
	}
	for _, tc := range []struct {
		name, sql string
		customers lookups
		seeks     []seek
	}{
		{"chain4_batch", chainedLookupBatch, lookups{1, 1, "index_back_join_candidate"}, nil},
		{"Chain4NoBatch", strings.ReplaceAll(chainedLookupBatch, "BATCH_MODE=TRUE", "BATCH_MODE=FALSE"), lookups{1, 1, "index_back_join_candidate"}, nil},
		{"chain4_selfjoin", chainedLookupSelfJoin, lookups{1, 1, "self_join_input"}, nil},
		{"chain4_mixed_source", chainedLookupMixedSource, lookups{2, 1, "self_join_input"}, nil},
		{"Chain4CTE", "WITH d AS (" + chainedLookupBatch + ") SELECT d.Name FROM d", lookups{1, 1, "index_back_join_candidate"}, nil},
		{"Chain4Derived", "SELECT d.Name FROM (" + chainedLookupBatch + ") d", lookups{1, 1, "index_back_join_candidate"}, nil},
		{"Chain4Scalar", "SELECT (" + wrap(chainedLookupBatch) + " LIMIT 1) AS Name", lookups{1, 1, "index_back_join_candidate"}, nil},
		{"Chain4Union", wrap(chainedLookupBatch) + " UNION ALL SELECT Name FROM Customers WHERE Tenant=1 AND CustomerId=2", lookups{2, 1, ""}, nil},
		// A forced covering index at the third table needs no back join.
		{"Chain4CoveringThird", strings.Replace(strings.Replace(chainedLookupBatch, "FORCE_INDEX=CustomersByStatus", "FORCE_INDEX=_BASE_TABLE", 1),
			"Orders o", "Orders@{FORCE_INDEX=OrdersByTotal} o", 1), lookups{0, 0, ""}, nil},
		// Guards, a range and an exclusion on the chained Orders seek do not
		// break the Customers lookup proof.
		{"Chain4SeekShapes", strings.Replace(chainedLookupBatch, "o.CustomerId=c.CustomerId", "o.CustomerId=c.CustomerId AND c.Name IS NOT NULL AND o.OrderId<=@hi AND o.OrderId!=@skip", 1),
			lookups{1, 1, "index_back_join_candidate"}, []seek{{"Orders", 2, []string{"equality", "equality", "range", "exclusion"}}}},
		{"CorrelatedGuardPrefix1", "SELECT grp.G, ARRAY(SELECT e.Seq FROM Entries e WHERE e.G=grp.G AND grp.Kind='a') AS entries FROM TestGroups grp WHERE grp.G=@g",
			lookups{}, []seek{{"Entries", 1, []string{"equality", "outer_guard"}}}},
		{"CorrelatedGuardPrefix2", "SELECT grp.G, ARRAY(SELECT e.Seq FROM Entries e WHERE e.G=grp.G AND e.Kind=grp.Kind AND grp.Token='a' AND grp.Flag='b') AS entries FROM TestGroups grp WHERE grp.G=@g",
			lookups{}, []seek{{"Entries", 2, []string{"equality", "equality", "outer_guard", "outer_guard"}}}},
		// The parameter guard on the outer row stays out of the batched seek.
		{"MixedApplyGuard", "SELECT e.Seq FROM TestGroups grp JOIN@{JOIN_METHOD=APPLY_JOIN,FORCE_JOIN_ORDER=TRUE,BATCH_MODE=TRUE} Entries e ON e.G=grp.G AND e.Kind=grp.Kind AND grp.Token=@status WHERE grp.G=@g",
			lookups{}, []seek{{"Entries", 2, []string{"equality", "equality"}}}},
		// A disjunction of a key comparison and an outer guard is not a seek.
		{"MixedApplyDisjunction", "SELECT e.Seq FROM TestGroups grp JOIN@{JOIN_METHOD=APPLY_JOIN,FORCE_JOIN_ORDER=TRUE,BATCH_MODE=FALSE} Entries e ON e.G=grp.G AND (e.Kind=grp.Kind OR grp.Flag IS NULL) WHERE grp.G=@g",
			lookups{}, []seek{{"Entries", 1, []string{"equality"}}}},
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
			if dir := os.Getenv("SPANALYZER_SCAN_RELATIONSHIP_EVIDENCE"); dir != "" && strings.HasPrefix(tc.name, "chain4_") {
				payload, err := protojson.Marshal(plan)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "omni_"+tc.name+"_r4lts3.json"), payload, 0600); err != nil {
					t.Fatal(err)
				}
			}
			paths := planReportAccessPaths(plan, chainedLookupTargets)
			annotateScanRelationships(stmt.SQL, plan, paths, chainedLookupTargets)
			var got lookups
			for _, path := range paths {
				if path.PhysicalSourceIndexScan != nil && path.BaseTable != "Customers" {
					t.Errorf("scan %d (%s) has physical source %d", path.ScanIndex, path.ScanTarget, *path.PhysicalSourceIndexScan)
				}
				if path.ScanTargetKind != "table" || path.BaseTable != "Customers" ||
					path.LeadingEqualityPrefix == nil || *path.LeadingEqualityPrefix != 2 {
					continue
				}
				got.total++
				if path.PhysicalSourceIndexScan == nil {
					continue
				}
				got.proven++
				got.hint = path.RelationshipHint
				if !slices.ContainsFunc(paths, func(p planReportAccessPath) bool {
					return p.ScanIndex == *path.PhysicalSourceIndexScan && p.ScanTarget == "CustomersByStatus"
				}) {
					t.Errorf("scan %d points to unexpected source %d", path.ScanIndex, *path.PhysicalSourceIndexScan)
				}
			}
			if got != tc.customers {
				t.Errorf("Customers lookups = %+v, want %+v", got, tc.customers)
			}
			for _, want := range tc.seeks {
				i := slices.IndexFunc(paths, func(p planReportAccessPath) bool {
					return p.ScanTargetKind == "table" && p.ScanTarget == want.target
				})
				if i < 0 {
					t.Fatalf("no %s scan", want.target)
				}
				path := paths[i]
				kinds := make([]string, 0, len(path.SeekKeyPredicates))
				for _, predicate := range path.SeekKeyPredicates {
					kinds = append(kinds, predicate.Kind)
				}
				if path.LeadingEqualityPrefix == nil || *path.LeadingEqualityPrefix != want.prefix || !slices.Equal(kinds, want.kinds) {
					t.Errorf("%s seek = prefix %v kinds %v, want %d %v", want.target, path.LeadingEqualityPrefix, kinds, want.prefix, want.kinds)
				}
			}
			if t.Failed() {
				for _, path := range paths {
					t.Logf("%d %s: hint %q, physical %v, predicates %+v", path.ScanIndex, path.ScanTarget, path.RelationshipHint, path.PhysicalSourceIndexScan, path.SeekKeyPredicates)
				}
			}
		})
	}
}
