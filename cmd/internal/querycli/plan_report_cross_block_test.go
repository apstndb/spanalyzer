package querycli

import (
	"os"
	"strconv"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/protobuf/encoding/protojson"
)

// crossBlockLookups run over mapLookupDDL plus crossBlockViewDDL. The
// testdata/scan_relationships/omni_cross_* fixtures are raw PLAN captures from
// Spanner Omni 2026.r4-lts.3 (linux/arm64 digest
// sha256:e1ee15b1b1f9e2f32ce9b9935998ce96f584ef60d3abe550d67dbc2a5eca521b),
// optimizer 9, written by TestIntegrationPlanReportCrossBlockLookupsOnOmni.
// want maps each base-table scan carrying a physical source or a hint to
// "<physical source> <hint>"; -1 means no physical source.
var crossBlockLookups = []struct {
	name, sql string
	want      map[int32]string
	refs      int
}{
	// One Logs reference, in a derived table or a correlated subquery: the
	// lookup is that reference's back join.
	{"derived", "SELECT d.Note FROM (SELECT Shard, Id, Note FROM Logs@{FORCE_INDEX=LogsById} WHERE Id=@id) AS d",
		map[int32]string{23: "6 index_back_join_candidate"}, 1},
	{"exists_corr", "SELECT h.HistUuid FROM HistTbl h WHERE EXISTS (SELECT 1 FROM Logs@{FORCE_INDEX=LogsById} l WHERE l.Id=h.SeqId AND l.Tag='b')",
		map[int32]string{52: "24 index_back_join_candidate"}, 1},
	// One reference, two physical index and lookup pairs.
	{"or_single", "SELECT Tag FROM Logs WHERE Id=@id OR Note=@note",
		map[int32]string{29: "10 index_back_join_candidate", 85: "61 index_back_join_candidate"}, 1},
	// Two references in different blocks keep only the physical source.
	{"repro", "SELECT Note FROM Logs WHERE Id = (SELECT MAX(Id) FROM Logs WHERE Note = @note)",
		map[int32]string{50: "31 "}, 2},
	// The outer lookup is fed by the subquery reference's index scan: the
	// physical shape of a back join across references.
	{"semi_join_struct", "SELECT Tag FROM Logs WHERE STRUCT(Shard, Id) IN (SELECT AS STRUCT Shard, Id FROM Logs@{FORCE_INDEX=LogsByNote} WHERE Note=@note)",
		map[int32]string{31: "6 "}, 2},
	{"union_siblings", "SELECT Tag FROM Logs@{FORCE_INDEX=LogsById} WHERE Id=@id UNION ALL SELECT Tag FROM Logs@{FORCE_INDEX=LogsByNote} WHERE Note=@note",
		map[int32]string{25: "9 ", 79: "55 "}, 2},
	// A repeated reference in one nested block is a self-join input.
	{"self_join_in_derived", "SELECT x.t FROM (SELECT a.Tag AS t FROM Logs@{FORCE_INDEX=LogsById} a JOIN Logs b ON a.Shard=b.Shard AND a.Id=b.Id WHERE a.Id=@id AND b.Tag='a') x",
		map[int32]string{23: "6 self_join_input"}, 2},
	// The view hides a second Logs reference; the optimizer merged both into
	// one lookup.
	{"view_hides", "SELECT l.Tag, v.Tag FROM Logs@{FORCE_INDEX=LogsById} l JOIN LogsView v ON l.Shard=v.Shard AND l.Id=v.Id WHERE l.Id=@id",
		map[int32]string{23: "6 "}, 0},
}

func crossBlockRelationships(t *testing.T, sql string, plan *spannerpb.QueryPlan, wantRefs int) map[int32]string {
	t.Helper()
	paths := planReportAccessPaths(plan, mapLookupTargets)
	annotateScanRelationships(sql, plan, paths, mapLookupTargets)
	got := map[int32]string{}
	for _, path := range paths {
		if path.ScanTargetKind == "table" && path.BaseTable == "Logs" {
			gotRefs := 0
			if path.LogicalTableReferenceCount != nil {
				gotRefs = *path.LogicalTableReferenceCount
			}
			if gotRefs != wantRefs {
				t.Errorf("scan %d: references = %d, want %d", path.ScanIndex, gotRefs, wantRefs)
			}
		}
		if (path.SourceIndexScan != nil) != (path.RelationshipHint == "index_back_join_candidate") ||
			path.SourceIndexScan != nil && *path.SourceIndexScan != *path.PhysicalSourceIndexScan {
			t.Errorf("scan %d: source_index_scan %v does not pair with hint %q", path.ScanIndex, path.SourceIndexScan, path.RelationshipHint)
		}
		if path.ScanTargetKind != "table" || path.PhysicalSourceIndexScan == nil && path.RelationshipHint == "" {
			continue
		}
		source := "-1"
		if path.PhysicalSourceIndexScan != nil {
			source = strconv.Itoa(int(*path.PhysicalSourceIndexScan))
		}
		got[path.ScanIndex] = source + " " + path.RelationshipHint
	}
	return got
}

func TestPlanReportCrossBlockLookups(t *testing.T) {
	for _, tc := range crossBlockLookups {
		t.Run(tc.name, func(t *testing.T) {
			data, err := os.ReadFile("../../spanner-query-gen/testdata/scan_relationships/omni_cross_" + tc.name + "_r4lts3.json")
			if err != nil {
				t.Fatal(err)
			}
			plan := &spannerpb.QueryPlan{}
			if err := protojson.Unmarshal(data, plan); err != nil {
				t.Fatal(err)
			}
			got := crossBlockRelationships(t, "@{OPTIMIZER_VERSION=9} "+tc.sql, plan, tc.refs)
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
