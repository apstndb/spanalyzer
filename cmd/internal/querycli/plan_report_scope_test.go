package querycli

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract"
	"google.golang.org/protobuf/encoding/protojson"
)

var scopeTargets = []plancontract.ScanTarget{
	{Name: "HistTbl", Kind: "table", BaseTable: "HistTbl", KeyColumns: []string{"HistUuid"}},
	{Name: "HistBySeq", Kind: "secondary_index", BaseTable: "HistTbl", KeyColumns: []string{"SeqId"}},
}

// The testdata/scan_relationships/omni_scope_* fixtures are raw PLAN captures
// from Spanner Omni 2026.r4-lts.3 (linux/arm64 digest
// sha256:e1ee15b1b1f9e2f32ce9b9935998ce96f584ef60d3abe550d67dbc2a5eca521b),
// optimizer 9, over scopeDDL, written by TestIntegrationPlanReportScopeOnOmni.
// UPDATE and DELETE were planned in a read-write transaction that was rolled
// back. want lists every base-table scan as in joinEliminationRelationships.
var scopeCases = []struct {
	name, sql string
	dml       bool
	want      []string
}{
	// A scalar CTE, a CTE used once and a chain of single uses carry the
	// reference. Omni plans the reused CTE once, yet the reference has two
	// syntactic uses, and the unused definition one with none: both withhold
	// the count. The body's HistTbl inside the shadowing CTE is the table.
	{"scalar_cte", "WITH t AS (SELECT 1 AS x) SELECT h.Payload FROM HistTbl@{FORCE_INDEX=HistBySeq} AS h JOIN t ON h.SeqId=t.x", false, []string{"HistTbl refs=1 src=13 hint=index_back_join_candidate logical=13"}},
	{"single_use_cte", "WITH picked AS (SELECT Payload FROM HistTbl@{FORCE_INDEX=HistBySeq} WHERE SeqId=@id) SELECT Payload FROM picked", false, []string{"HistTbl refs=1 src=6 hint=index_back_join_candidate logical=6"}},
	{"chained_cte", "WITH picked AS (SELECT Payload FROM HistTbl@{FORCE_INDEX=HistBySeq} WHERE SeqId=@id), outer_pick AS (SELECT Payload FROM picked) SELECT Payload FROM outer_pick", false, []string{"HistTbl refs=1 src=6 hint=index_back_join_candidate logical=6"}},
	{"reused_cte", "WITH picked AS (SELECT Payload FROM HistTbl@{FORCE_INDEX=HistBySeq} WHERE SeqId=@id) SELECT Payload FROM picked UNION ALL SELECT Payload FROM picked", false, []string{"HistTbl refs=0 src=9 hint="}},
	{"unused_cte", "WITH ignored AS (SELECT Payload FROM HistTbl) SELECT Payload FROM HistTbl@{FORCE_INDEX=HistBySeq} WHERE SeqId=@id", false, []string{"HistTbl refs=0 src=6 hint="}},
	{"shadowed_cte", "WITH HistTbl AS (SELECT Payload, SeqId FROM HistTbl@{FORCE_INDEX=HistBySeq} WHERE SeqId=@id) SELECT Payload FROM HistTbl", false, []string{"HistTbl refs=1 src=6 hint=index_back_join_candidate logical=6"}},
	// A view can hide references, so the statement stays opaque.
	{"view", "SELECT h.Payload FROM HistTbl@{FORCE_INDEX=HistBySeq} h JOIN HistView v ON h.HistUuid=v.HistUuid WHERE h.SeqId=@id", false, []string{"HistTbl refs=0 src=6 hint="}},
	{"pipe", "SELECT SeqId, Payload FROM HistTbl@{FORCE_INDEX=HistBySeq} |> WHERE SeqId=@id |> SELECT Payload", false, []string{"HistTbl refs=1 src=6 hint=index_back_join_candidate logical=6"}},
	{"pipe_from", "FROM HistTbl@{FORCE_INDEX=HistBySeq} |> WHERE SeqId=@id |> SELECT Payload", false, []string{"HistTbl refs=1 src=6 hint=index_back_join_candidate logical=6"}},
	// Pipe forms without a new relation, UPDATE and DELETE THEN RETURN carry
	// one reference. A plain DELETE reads the index alone. A same-table
	// subquery is a second reference: the physical source stays, the
	// ownership hint does not.
	{"update", "UPDATE HistTbl@{FORCE_INDEX=HistBySeq} SET Payload=CONCAT(Payload,'_x') WHERE SeqId=@id", true, []string{"HistTbl refs=1 src=8 hint=index_back_join_candidate logical=8"}},
	{"delete", "DELETE FROM HistTbl@{FORCE_INDEX=HistBySeq} WHERE SeqId=@id", true, nil},
	{"delete_return", "DELETE FROM HistTbl@{FORCE_INDEX=HistBySeq} WHERE SeqId=@id THEN RETURN Payload", true, []string{"HistTbl refs=1 src=8 hint=index_back_join_candidate logical=8"}},
	{"update_subquery", "UPDATE HistTbl@{FORCE_INDEX=HistBySeq} SET Payload=CONCAT(Payload,'_x') WHERE SeqId=@id AND HistUuid IN (SELECT HistUuid FROM HistTbl WHERE SeqId=@id)", true, []string{"HistTbl refs=2 src=8 hint="}},
}

func scopeRelationships(sql string, plan *spannerpb.QueryPlan) []string {
	paths := planReportAccessPaths(plan, scopeTargets)
	annotateScanRelationships(sql, plan, paths, scopeTargets)
	var got []string
	for _, path := range paths {
		if path.ScanTargetKind != "table" {
			continue
		}
		refs, src := 0, "-"
		if path.LogicalTableReferenceCount != nil {
			refs = *path.LogicalTableReferenceCount
		}
		if path.PhysicalSourceIndexScan != nil {
			src = fmt.Sprint(*path.PhysicalSourceIndexScan)
		}
		item := fmt.Sprintf("%s refs=%d src=%s hint=%s", path.BaseTable, refs, src, path.RelationshipHint)
		if path.SourceIndexScan != nil {
			item += fmt.Sprintf(" logical=%d", *path.SourceIndexScan)
		}
		got = append(got, item)
	}
	slices.Sort(got)
	return got
}

func TestPlanReportScope(t *testing.T) {
	for _, tc := range scopeCases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := os.ReadFile("../../spanner-query-gen/testdata/scan_relationships/omni_scope_" + tc.name + "_r4lts3.json")
			if err != nil {
				t.Fatal(err)
			}
			plan := &spannerpb.QueryPlan{}
			if err := protojson.Unmarshal(data, plan); err != nil {
				t.Fatal(err)
			}
			if got := scopeRelationships("@{OPTIMIZER_VERSION=9} "+tc.sql, plan); !slices.Equal(got, tc.want) {
				t.Errorf("got %q\nwant %q", got, tc.want)
			}
		})
	}
}
