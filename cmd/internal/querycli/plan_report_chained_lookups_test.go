package querycli

import (
	"os"
	"strconv"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

var chainedLookupTargets = []plancontract.ScanTarget{
	{Name: "Regions", Kind: "table", BaseTable: "Regions", KeyColumns: []string{"RegionId"}},
	{Name: "Customers", Kind: "table", BaseTable: "Customers", KeyColumns: []string{"Tenant", "CustomerId"}},
	{Name: "CustomersByStatus", Kind: "secondary_index", BaseTable: "Customers", KeyColumns: []string{"Status"}},
	{Name: "Orders", Kind: "table", BaseTable: "Orders", KeyColumns: []string{"Tenant", "CustomerId", "OrderId"}},
	{Name: "OrdersByTotal", Kind: "secondary_index", BaseTable: "Orders", KeyColumns: []string{"Total"}},
	{Name: "Shipments", Kind: "table", BaseTable: "Shipments", KeyColumns: []string{"Tenant", "OrderId"}},
	{Name: "TestGroups", Kind: "table", BaseTable: "TestGroups", KeyColumns: []string{"G"}},
	{Name: "Entries", Kind: "table", BaseTable: "Entries", KeyColumns: []string{"G", "Kind", "Item", "Seq"}},
}

// chainedLookupSQL joins Regions, Customers, Orders and Shipments with apply
// joins in that order. The Customers index scan runs on the Map side of a
// Cross Apply whose input is the preceding unrelated Regions batch, under the
// Create Batch that feeds the Customers base-table lookup.
func chainedLookupSQL(batch, customers, fourth, on, projection string) string {
	join := "JOIN@{JOIN_METHOD=APPLY_JOIN,FORCE_JOIN_ORDER=TRUE,BATCH_MODE=" + batch + "}"
	return "SELECT " + projection + " FROM Regions r " +
		join + " Customers@{FORCE_INDEX=" + customers + "} c ON c.RegionId=r.RegionId " +
		join + " Orders o ON o.Tenant=c.Tenant AND o.CustomerId=c.CustomerId " +
		join + " " + fourth + " ON " + on +
		" WHERE c.Status=@status AND r.Name=@region"
}

var (
	chainedLookupBatch = chainedLookupSQL("TRUE", "CustomersByStatus", "Shipments s",
		"s.Tenant=o.Tenant AND s.OrderId=o.OrderId", "c.Name, o.Total, s.Carrier")
	// The second Customers occurrence is keyed by the index scan's primary key.
	chainedLookupSelfJoin = chainedLookupSQL("TRUE", "CustomersByStatus", "Customers@{FORCE_INDEX=_BASE_TABLE} c2",
		"c2.Tenant=c.Tenant AND c2.CustomerId=c.CustomerId", "c2.Name")
	// The second Customers occurrence is keyed by Orders values: negative control.
	chainedLookupMixedSource = chainedLookupSQL("TRUE", "CustomersByStatus", "Customers@{FORCE_INDEX=_BASE_TABLE} c2",
		"c2.Tenant=o.Tenant AND c2.CustomerId=o.OrderId", "c2.Name")
)

// Raw PLAN captures from Spanner Omni 2026.r4-lts.3 (linux/arm64 digest
// sha256:e1ee15b1b1f9e2f32ce9b9935998ce96f584ef60d3abe550d67dbc2a5eca521b),
// optimizer 9, using chainedLookupDDL and TestIntegrationPlanReportChainedLookupsOnOmni.
func loadChainedLookupFixture(t *testing.T, name string) *spannerpb.QueryPlan {
	t.Helper()
	data, err := os.ReadFile("../../spanner-query-gen/testdata/scan_relationships/omni_" + name + "_r4lts3.json")
	if err != nil {
		t.Fatal(err)
	}
	plan := &spannerpb.QueryPlan{}
	if err := protojson.Unmarshal(data, plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

func chainedPlanNode(t *testing.T, plan *spannerpb.QueryPlan, index int32) *spannerpb.PlanNode {
	t.Helper()
	for _, node := range plan.GetPlanNodes() {
		if node.GetIndex() == index {
			return node
		}
	}
	t.Fatalf("missing plan node %d", index)
	return nil
}

// chainedLookupSources returns the physical source and hint of every
// Customers base-table scan, keyed by scan index; -1 means unproven.
func chainedLookupSources(t *testing.T, sql string, plan *spannerpb.QueryPlan) map[int32]string {
	t.Helper()
	paths := planReportAccessPaths(plan, chainedLookupTargets)
	annotateScanRelationships(sql, plan, paths, chainedLookupTargets)
	got := map[int32]string{}
	for _, path := range paths {
		if path.ScanTargetKind != "table" || path.BaseTable != "Customers" {
			if path.PhysicalSourceIndexScan != nil {
				t.Errorf("scan %d (%s) has physical source %d", path.ScanIndex, path.ScanTarget, *path.PhysicalSourceIndexScan)
			}
			continue
		}
		if path.LeadingEqualityPrefix == nil || *path.LeadingEqualityPrefix != 2 {
			t.Fatalf("Customers scan %d must be a complete primary-key lookup: %+v", path.ScanIndex, path.SeekKeyPredicates)
		}
		source := "-1"
		if path.PhysicalSourceIndexScan != nil {
			source = strconv.Itoa(int(*path.PhysicalSourceIndexScan))
		}
		if (path.SourceIndexScan != nil) != (path.RelationshipHint == "index_back_join_candidate") {
			t.Errorf("scan %d: source_index_scan and candidate hint disagree", path.ScanIndex)
		}
		got[path.ScanIndex] = source + " " + path.RelationshipHint
	}
	return got
}

func TestPlanReportChainedLookupSources(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		edit      func(*testing.T, *spannerpb.QueryPlan)
		want      map[int32]string
	}{
		// Lookup scan 59 consumes the Create Batch over a Cross Apply whose
		// Map side holds index scan 32 and whose input is the Regions batch.
		{"chain4_batch", chainedLookupBatch, nil, map[int32]string{59: "32 index_back_join_candidate"}},
		// Scan 100 receives the index keys through Batch- and Map-typed
		// outputs of two Distributed Cross Applies.
		{"chain4_selfjoin", chainedLookupSelfJoin, nil, map[int32]string{100: "27 self_join_input"}},
		{"chain4_mixed_source", chainedLookupMixedSource, nil, map[int32]string{58: "31 self_join_input", 128: "-1 self_join_input"}},
		{"chain4_batch", chainedLookupBatch, func(t *testing.T, plan *spannerpb.QueryPlan) {
			// A second producer of the Tenant slot makes the apply side ambiguous.
			scan := chainedPlanNode(t, plan, 13)
			scan.ChildLinks = append(scan.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: 14, Variable: "Tenant"})
		}, map[int32]string{59: "-1 "}},
		{"chain4_batch", chainedLookupBatch, func(t *testing.T, plan *spannerpb.QueryPlan) {
			// An outer apply is not a recognized pass-through.
			chainedPlanNode(t, plan, 25).DisplayName = "Outer Apply"
		}, map[int32]string{59: "-1 "}},
		{"chain4_batch", chainedLookupBatch, func(t *testing.T, plan *spannerpb.QueryPlan) {
			// The producer is no longer below either apply input.
			apply := chainedPlanNode(t, plan, 25)
			for _, link := range apply.ChildLinks {
				if link.GetType() == "Map" {
					link.ChildIndex = 27
				}
			}
		}, map[int32]string{59: "-1 "}},
		{"chain4_batch", chainedLookupBatch, func(t *testing.T, plan *spannerpb.QueryPlan) {
			// The Map branch root is also the apply's input, so the producer
			// is reachable from both sides.
			for _, link := range chainedPlanNode(t, plan, 25).ChildLinks {
				if link.GetType() == "" {
					link.ChildIndex = 30
				}
			}
		}, map[int32]string{59: "-1 "}},
		{"chain4_batch", chainedLookupBatch, func(t *testing.T, plan *spannerpb.QueryPlan) {
			// The Map branch root is shared with another relational parent.
			reader := chainedPlanNode(t, plan, 13)
			reader.ChildLinks = append(reader.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: 30})
		}, map[int32]string{59: "-1 "}},
		{"chain4_selfjoin", chainedLookupSelfJoin, func(t *testing.T, plan *spannerpb.QueryPlan) {
			// Only Batch and Map outputs are followed through an apply.
			for _, link := range chainedPlanNode(t, plan, 2).ChildLinks {
				if link.GetVariable() == "Tenant'3" {
					link.Type = "Residual"
				}
			}
		}, map[int32]string{100: "-1 self_join_input"}},
		{"chain4_selfjoin", chainedLookupSelfJoin, func(t *testing.T, plan *spannerpb.QueryPlan) {
			// A typed output must rename one bare slot.
			chainedPlanNode(t, plan, 82).DisplayName = "Function"
		}, map[int32]string{100: "-1 self_join_input"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := proto.CloneOf(loadChainedLookupFixture(t, tc.name))
			if tc.edit != nil {
				tc.edit(t, plan)
			}
			got := chainedLookupSources(t, tc.sql, plan)
			if len(got) != len(tc.want) {
				t.Fatalf("Customers lookups = %v, want %v", got, tc.want)
			}
			for scan, want := range tc.want {
				if got[scan] != want {
					t.Errorf("scan %d = %q, want %q", scan, got[scan], want)
				}
			}
		})
	}
}
