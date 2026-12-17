package querycli

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/cloudspannerecosystem/memefish"
	"google.golang.org/protobuf/encoding/protojson"
)

var joinEliminationTargets = []plancontract.ScanTarget{
	{Name: "Parent", Kind: "table", BaseTable: "Parent", KeyColumns: []string{"Id"}},
	{Name: "Child", Kind: "table", BaseTable: "Child", KeyColumns: []string{"Id"}},
	{Name: "Events", Kind: "table", BaseTable: "Events", KeyColumns: []string{"Id"}},
	{Name: "BySeq", Kind: "secondary_index", BaseTable: "Events", KeyColumns: []string{"Seq"}},
	// A builtin system table never resolves a user table reference.
	{Name: "INFORMATION_SCHEMA.TABLES", Kind: "table", BaseTable: "INFORMATION_SCHEMA.TABLES"},
}

// The testdata/scan_relationships/omni_join_elim_* fixtures are raw PLAN
// captures from Spanner Omni 2026.r4-lts.3 (linux/arm64 digest
// sha256:e1ee15b1b1f9e2f32ce9b9935998ce96f584ef60d3abe550d67dbc2a5eca521b),
// optimizer 9, over joinEliminationDDL, written by
// TestIntegrationPlanReportJoinEliminationOnOmni. want lists every base-table
// scan as "<table> refs=<count> src=<physical source> hint=<hint> logical=<logical source> when present", sorted;
// scansOnly is the same with only observed scans (the earlier behavior).
var joinEliminationCases = []struct {
	name, sql       string
	want, scansOnly []string
}{
	// Parent is eliminated: no Parent scan. Observed scans alone made it
	// look like an unknown source and dropped the hint.
	{"self", "SELECT c1.Id AS a, c2.Id AS b FROM Child c1 JOIN Child c2 ON c1.Pid=c2.Pid JOIN Parent p ON p.Id=c1.Pid", []string{"Child refs=2 src=- hint=self_join_input"}, []string{"Child refs=0 src=- hint="}},
	{"self_noparent", "SELECT c1.Id AS a, c2.Id AS b FROM Child c1 JOIN Child c2 ON c1.Pid=c2.Pid", []string{"Child refs=2 src=- hint=self_join_input"}, []string{"Child refs=2 src=- hint=self_join_input"}},
	// A view can hide references, so it stays opaque.
	{"self_view", "SELECT c1.Id AS a, c2.Id AS b FROM Child c1 JOIN Child c2 ON c1.Pid=c2.Pid JOIN ParentView p ON p.Id=c1.Pid", []string{"Child refs=0 src=- hint="}, []string{"Child refs=0 src=- hint="}},
	{"index", "SELECT c.Id, e.Payload FROM Child c JOIN Parent p ON p.Id=c.Pid JOIN Events@{FORCE_INDEX=BySeq} e ON e.Seq=c.Id", []string{"Child refs=1 src=- hint=", "Events refs=1 src=9 hint=index_back_join_candidate logical=9"}, []string{"Child refs=0 src=- hint=", "Events refs=0 src=9 hint="}},
	{"index_noparent", "SELECT c.Id, e.Payload FROM Child c JOIN Events@{FORCE_INDEX=BySeq} e ON e.Seq=c.Id", []string{"Child refs=1 src=- hint=", "Events refs=1 src=9 hint=index_back_join_candidate logical=9"}, []string{"Child refs=1 src=- hint=", "Events refs=1 src=9 hint=index_back_join_candidate logical=9"}},
	{"index_view", "SELECT c.Id, e.Payload FROM Child c JOIN ParentView p ON p.Id=c.Pid JOIN Events@{FORCE_INDEX=BySeq} e ON e.Seq=c.Id", []string{"Child refs=0 src=- hint=", "Events refs=0 src=9 hint="}, []string{"Child refs=0 src=- hint=", "Events refs=0 src=9 hint="}},
}

func joinEliminationRelationships(sql string, plan *spannerpb.QueryPlan, declared []plancontract.ScanTarget) []string {
	paths := planReportAccessPaths(plan, joinEliminationTargets)
	annotateScanRelationships(sql, plan, paths, declared)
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

func TestPlanReportJoinElimination(t *testing.T) {
	for _, tc := range joinEliminationCases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := os.ReadFile("../../spanner-query-gen/testdata/scan_relationships/omni_join_elim_" + tc.name + "_r4lts3.json")
			if err != nil {
				t.Fatal(err)
			}
			plan := &spannerpb.QueryPlan{}
			if err := protojson.Unmarshal(data, plan); err != nil {
				t.Fatal(err)
			}
			sql := "@{OPTIMIZER_VERSION=9} " + tc.sql
			if got := joinEliminationRelationships(sql, plan, joinEliminationTargets); !slices.Equal(got, tc.want) {
				t.Errorf("declared tables:\n got %q\nwant %q", got, tc.want)
			}
			if got := joinEliminationRelationships(sql, plan, nil); !slices.Equal(got, tc.scansOnly) {
				t.Errorf("observed scans only:\n got %q\nwant %q", got, tc.scansOnly)
			}
		})
	}
}

// Declared tables resolve references; range variables that could make a
// two-part path a correlated array path fail closed.
func TestScanRelationshipDeclaredNames(t *testing.T) {
	visible := map[string]bool{"child": true, "parent": true, "sch.t": true, "sch.u": true, "s.arr": true, "c.arr": true,
		"app.records": true, "records.arr": true, "child.arr": true}
	for _, tc := range []struct {
		sql  string
		want map[string]int
	}{
		{"SELECT c.Id FROM Child c JOIN Parent p ON p.Id=c.Pid", map[string]int{"child": 1, "parent": 1}},
		{"SELECT x FROM sch.T", map[string]int{"sch.t": 1}},
		{"SELECT t.x FROM sch.T AS t JOIN Child c ON c.Id=t.x", map[string]int{"sch.t": 1, "child": 1}},
		// A select-list alias cannot qualify a FROM path.
		{"SELECT x AS sch FROM sch.T", map[string]int{"sch.t": 1}},
		// Independent named-schema tables in one statement.
		{"SELECT 1 FROM sch.T JOIN sch.U ON TRUE", map[string]int{"sch.t": 1, "sch.u": 1}},
		{"SELECT 1 FROM app.Records r JOIN sch.T ON TRUE", map[string]int{"app.records": 1, "sch.t": 1}},
		// s and c are range variables, so s.Arr and c.Arr may be array paths.
		{"SELECT 1 FROM sch.T AS s, s.Arr", nil},
		{"SELECT 1 FROM Child c, c.Arr", nil},
		// Implicit range variables: a table's name and a path's last part.
		{"SELECT 1 FROM Child, Child.Arr", nil},
		{"SELECT 1 FROM app.Records, Records.Arr", nil},
		// WITH OFFSET marks an array path.
		{"SELECT 1 FROM Child c, c.Arr WITH OFFSET", nil},
		{"SELECT 1 FROM sch.T WITH OFFSET", nil},
		{"SELECT 1 FROM Child c, c.Arr WITH OFFSET AS sch JOIN sch.T ON TRUE", nil},
		{"SELECT 1 FROM Child c WHERE EXISTS (SELECT 1 FROM c.Arr)", nil},
		{"SELECT 1 FROM Child c JOIN (SELECT 1 AS y FROM sch.T) AS sch ON TRUE", nil},
		{"WITH sch AS (SELECT 1 AS x) SELECT 1 FROM sch.T", nil},
		// Undeclared or system names stay opaque.
		{"SELECT 1 FROM Child c JOIN ParentView p ON p.Id=c.Pid", nil},
		{"SELECT 1 FROM Child c JOIN other.T o ON TRUE", nil},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			// An opaque result must come from the guard, not a parse failure.
			if _, err := memefish.ParseStatements("", tc.sql); err != nil {
				t.Fatal(err)
			}
			counts, _ := scanRelationshipOccurrences(tc.sql, visible)
			if len(counts) != len(tc.want) {
				t.Fatalf("counts = %v, want %v", counts, tc.want)
			}
			for name, want := range tc.want {
				if counts[name] != want {
					t.Fatalf("counts = %v, want %v", counts, tc.want)
				}
			}
		})
	}
	// System tables are not declared user tables.
	paths := []planReportAccessPath{{AccessPath: plancontract.AccessPath{BaseTable: "Child", ScanTargetKind: "table"}}}
	annotateScanRelationships("SELECT 1 FROM Child c JOIN INFORMATION_SCHEMA.TABLES t ON TRUE", &spannerpb.QueryPlan{}, paths, joinEliminationTargets)
	if paths[0].LogicalTableReferenceCount != nil {
		t.Errorf("system table resolved: %v", *paths[0].LogicalTableReferenceCount)
	}
}
