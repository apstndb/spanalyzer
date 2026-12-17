package querycli

import (
	"strconv"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// mapLookupTargets describe mapLookupDDL (plan_report_map_lookups_omni_test.go).
// The omni_map_* and omni_invariant_* fixtures are raw PLAN captures from Spanner
// Omni 2026.r4-lts.3 (linux/arm64 digest
// sha256:e1ee15b1b1f9e2f32ce9b9935998ce96f584ef60d3abe550d67dbc2a5eca521b),
// optimizer 9, written by TestIntegrationPlanReportMapLookupsOnOmni.
var mapLookupTargets = []plancontract.ScanTarget{
	{Name: "Logs", Kind: "table", BaseTable: "Logs", KeyColumns: []string{"Shard", "Id"}},
	{Name: "LogsByNote", Kind: "secondary_index", BaseTable: "Logs", KeyColumns: []string{"Note"}},
	{Name: "LogsById", Kind: "secondary_index", BaseTable: "Logs", KeyColumns: []string{"Id"}},
	{Name: "HistTbl", Kind: "table", BaseTable: "HistTbl", KeyColumns: []string{"HistUuid"}},
	{Name: "HistBySeq", Kind: "secondary_index", BaseTable: "HistTbl", KeyColumns: []string{"SeqId"}},
}

const (
	mapLookupSortLimit = "SELECT Shard, Id, Tag FROM Logs@{FORCE_INDEX=LogsByNote} WHERE Note=@note ORDER BY Tag LIMIT 10"
	mapLookupAggregate = "SELECT SeqId, COUNT(HistUuid) AS cnt FROM HistTbl@{FORCE_INDEX=HistBySeq} WHERE SeqId>=@id AND Payload!='' GROUP BY SeqId"
	invariantParam     = "SELECT * FROM Logs@{FORCE_INDEX=LogsById} WHERE Id=@id"
	invariantLiteral   = "SELECT * FROM Logs@{FORCE_INDEX=LogsById} WHERE Id=10"
	// Both key components are bound to parameters; no binding reaches an index.
	invariantOnly = "SELECT * FROM Logs@{FORCE_INDEX=LogsById} WHERE Id=@id AND Shard=@shard"
)

// mapLookupSources returns "<physical source> <hint>" for every complete
// base-table primary-key lookup, keyed by scan index; -1 means unproven.
func mapLookupSources(t *testing.T, sql string, plan *spannerpb.QueryPlan) map[int32]string {
	t.Helper()
	paths := planReportAccessPaths(plan, mapLookupTargets)
	annotateScanRelationships(sql, plan, paths, mapLookupTargets)
	got := map[int32]string{}
	for _, path := range paths {
		if path.ScanTargetKind != "table" {
			if path.PhysicalSourceIndexScan != nil {
				t.Errorf("scan %d (%s) has physical source %d", path.ScanIndex, path.ScanTarget, *path.PhysicalSourceIndexScan)
			}
			continue
		}
		if path.LeadingEqualityPrefix == nil || *path.LeadingEqualityPrefix != int64(len(path.KeyColumns)) {
			t.Fatalf("%s scan %d must be a complete primary-key lookup: %+v", path.ScanTarget, path.ScanIndex, path.SeekKeyPredicates)
		}
		source := "-1"
		if path.PhysicalSourceIndexScan != nil {
			source = strconv.Itoa(int(*path.PhysicalSourceIndexScan))
		}
		got[path.ScanIndex] = source + " " + path.RelationshipHint
	}
	return got
}

func setPlanMetadata(t *testing.T, plan *spannerpb.QueryPlan, index int32, key, value string) {
	t.Helper()
	chainedPlanNode(t, plan, index).GetMetadata().GetFields()[key] = structpb.NewStringValue(value)
}

func TestPlanReportMapBranchAndInvariantLookups(t *testing.T) {
	for _, tc := range []struct {
		name, fixture, sql string
		edit               func(*testing.T, *spannerpb.QueryPlan)
		want               map[int32]string
	}{
		// Scan 35 sits under a Local Sort Limit in the Distributed Cross
		// Apply's Map branch; its keys come from index scan 9 via batch $v2.
		{"sort_limit", "map_sort_limit", mapLookupSortLimit, nil, map[int32]string{35: "9 index_back_join_candidate"}},
		{"global_sort_limit", "map_sort_limit", mapLookupSortLimit, func(t *testing.T, plan *spannerpb.QueryPlan) {
			setPlanMetadata(t, plan, 23, "call_type", "Global")
		}, map[int32]string{35: "-1 "}},
		// Scan 32 sits under a Local Hash Aggregate in the Map branch.
		{"aggregate", "map_aggregate", mapLookupAggregate, nil, map[int32]string{32: "9 index_back_join_candidate"}},
		{"stream_aggregate", "map_aggregate", mapLookupAggregate, func(t *testing.T, plan *spannerpb.QueryPlan) {
			setPlanMetadata(t, plan, 19, "iterator_type", "Stream")
		}, map[int32]string{32: "9 index_back_join_candidate"}},
		{"unknown_aggregate", "map_aggregate", mapLookupAggregate, func(t *testing.T, plan *spannerpb.QueryPlan) {
			setPlanMetadata(t, plan, 19, "iterator_type", "Window")
		}, map[int32]string{32: "-1 "}},
		{"global_aggregate", "map_aggregate", mapLookupAggregate, func(t *testing.T, plan *spannerpb.QueryPlan) {
			setPlanMetadata(t, plan, 19, "call_type", "Global")
		}, map[int32]string{32: "-1 "}},
		// The lookup binds Shard from index scan 6 and Id to @id, which the
		// index scan also seeks on.
		{"invariant_param", "invariant_param", invariantParam, nil, map[int32]string{23: "6 index_back_join_candidate"}},
		{"different_param", "invariant_param", invariantParam, func(t *testing.T, plan *spannerpb.QueryPlan) {
			value := chainedPlanNode(t, plan, 11)
			value.ShortRepresentation.Description = "@other"
			value.GetMetadata().GetFields()["name"] = structpb.NewStringValue("other")
		}, map[int32]string{23: "-1 "}},
		{"index_param_expression", "invariant_param", invariantParam, func(t *testing.T, plan *spannerpb.QueryPlan) {
			// The index side's operand is no longer a leaf parameter.
			value := chainedPlanNode(t, plan, 11)
			value.DisplayName = "Function"
			value.ChildLinks = []*spannerpb.PlanNode_ChildLink{{ChildIndex: 10}}
		}, map[int32]string{23: "-1 "}},
		{"index_range", "invariant_param", invariantParam, func(t *testing.T, plan *spannerpb.QueryPlan) {
			// The index no longer pins Id, so @id need not equal its rows' Id.
			chainedPlanNode(t, plan, 9).ShortRepresentation.Description = "($Id >= @id)"
			chainedPlanNode(t, plan, 12).ShortRepresentation.Description = "($Id >= @id)"
		}, map[int32]string{23: "-1 "}},
		{"invariant_literal", "invariant_literal", invariantLiteral, nil, map[int32]string{23: "6 index_back_join_candidate"}},
		{"different_literal", "invariant_literal", invariantLiteral, func(t *testing.T, plan *spannerpb.QueryPlan) {
			chainedPlanNode(t, plan, 11).ShortRepresentation.Description = "11"
		}, map[int32]string{23: "-1 "}},
		{"typed_null_literal", "invariant_literal", invariantLiteral, func(t *testing.T, plan *spannerpb.QueryPlan) {
			// Omni renders a typed NULL literal as this exact description.
			// Plan normalization already rejects it on the lookup side.
			chainedPlanNode(t, plan, 11).ShortRepresentation.Description = "<typed null>"
		}, map[int32]string{23: "-1 "}},
		{"invariant_only", "invariant_only", invariantOnly, nil, map[int32]string{19: "-1 "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := proto.CloneOf(loadChainedLookupFixture(t, tc.fixture))
			if tc.edit != nil {
				tc.edit(t, plan)
			}
			got := mapLookupSources(t, tc.sql, plan)
			if len(got) != len(tc.want) {
				t.Fatalf("lookups = %v, want %v", got, tc.want)
			}
			for scan, want := range tc.want {
				if got[scan] != want {
					t.Errorf("scan %d = %q, want %q", scan, got[scan], want)
				}
			}
		})
	}
}
