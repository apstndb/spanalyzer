package querycli

import (
	"encoding/json"
	"reflect"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestOperatorCountsAcrossReports(t *testing.T) {
	qp := &spannerpb.QueryPlan{}
	for i, name := range []string{"Hash Join", "Distributed Cross Apply", "Cross Apply", "Aggregate", "Aggregate", "Aggregate", "Aggregate", "Spool·Build", "Spool Scan", "SpoolScan", "Sort", "Minor Sort", "Sort Limit", "Minor Sort Limit", "Future Operator", "Hash Join"} {
		qp.PlanNodes = append(qp.PlanNodes, &spannerpb.PlanNode{Kind: spannerpb.PlanNode_RELATIONAL, Index: int32(i), DisplayName: name})
	}
	// The last entry is a scalar expression and the shared SpoolBuild has
	// two incoming links. Neither should inflate physical node counts.
	qp.PlanNodes[15].Kind = spannerpb.PlanNode_SCALAR
	for _, i := range []int{8, 9} {
		qp.PlanNodes[i].ChildLinks = []*spannerpb.PlanNode_ChildLink{{ChildIndex: 7}}
	}
	for i, iterator := range []string{"Hash", "Stream", "Stream"} {
		qp.PlanNodes[i+3].Metadata = &structpb.Struct{Fields: map[string]*structpb.Value{"iterator_type": structpb.NewStringValue(iterator)}}
	}
	qp.PlanNodes[0].ExecutionStats = &structpb.Struct{Fields: map[string]*structpb.Value{"num_executions": structpb.NewNumberValue(99)}}
	got := countOperators(qp)
	if got == nil || got.HashAggregate != 1 || got.StreamAggregate != 2 || got.SpoolBuild != 1 || got.SpoolScan != 2 || got.Sort != 1 || got.MinorSort != 1 || got.SortLimit != 1 || got.MinorSortLimit != 1 || got.HashJoin != 1 || got.ApplyJoin != 1 {
		t.Fatalf("incorrect operator counts: %+v", got)
	}
	if got.ByDisplayName["Future Operator"] != 1 || got.ByDisplayName["Aggregate"] != 4 || got.ByDisplayName["Distributed Cross Apply"] != 1 {
		t.Fatal(got.ByDisplayName)
	}
	p := &loadedProfile{Decoded: &profilecheck.Decoded{}}
	p.Result.Stats = &spannerpb.ResultSetStats{QueryPlan: qp}
	var planRow, profRow optimizerMatrixRow
	planRow.observePlan(qp)
	profRow.observeProfile(p)
	for _, counts := range []*operatorCounts{planRow.OperatorCounts, profRow.OperatorCounts, p.metrics().OperatorCounts} {
		if !reflect.DeepEqual(got, counts) {
			t.Errorf("counts across reports differ: %+v", counts)
		}
	}
	if *planRow.SpoolBuilds != got.SpoolBuild || *planRow.SpoolScans != got.SpoolScan {
		t.Fatalf("matrix spool totals differ")
	}
	q := planReportQuery{Status: "ok", OperatorCounts: got}
	for _, v := range []any{q, summarizePlanReport(planReport{Queries: []planReportQuery{q}}).Queries[0], p.metrics(), planRow, profRow} {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var report struct {
			Counts *operatorCounts `json:"operator_counts"`
		}
		if err := json.Unmarshal(data, &report); err != nil || !reflect.DeepEqual(report.Counts, got) {
			t.Fatalf("%T lost counts: %v, %s", v, err, data)
		}
	}
}

func TestOperatorFamilyCounts(t *testing.T) {
	for key, names := range map[string][]string{
		"merge_join":                  {"Merge Join", " Merge · JOIN "},
		"push_broadcast_hash_join":    {"Push Broadcast Hash Join", "Push Broadcast Hash Join Outer Apply", "Push Broadcast Hash Join Semi Apply", "Push Broadcast Hash Join Anti-Semi Apply"},
		"distributed_cross_apply":     {"Distributed Outer Apply", "Distributed Cross Apply", "Distributed Apply"},
		"distributed_semi_apply":      {"Distributed Semi Apply"},
		"distributed_anti_semi_apply": {"Distributed Anti-Semi Apply", "Distributed Anti Semi Apply"},
		"semi_apply":                  {"Semi Apply", "Local Semi Apply"},
		"anti_semi_apply":             {"Anti-Semi Apply", "Anti Semi Apply", "Local Anti Semi Apply"},
		"recursive_spool_scan":        {"Recursive Spool Scan"},
		"spool_build":                 {"SpoolBuild", "Spool Build", "Spool·Build"},
		"spool_scan":                  {"SpoolScan", "Spool Scan", "Spool·Scan"},
		"hash_aggregate":              {"Hash Aggregate", "Local Hash Aggregate", "Global·Hash Aggregate"},
		"stream_aggregate":            {"Stream Aggregate", "Local·Stream Aggregate", "Global Stream Aggregate"},
		"sort":                        {"Sort", "Local Sort", "Global Sort"},
		"sort_limit":                  {"Sort Limit", "Global·Sort Limit"},
		"minor_sort":                  {"Minor Sort", "Local·Minor  Sort", "Global Minor Sort"},
		"minor_sort_limit":            {"Minor Sort Limit", "Local Minor·Sort Limit", "Global Minor Sort Limit"},
	} {
		for _, name := range names {
			n := &spannerpb.PlanNode{Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: name}
			got := countOperators(&spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{n}})
			if got.ByDisplayName[name] != 1 {
				t.Errorf("lost raw name %q: %+v", name, got)
			}
			data, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			if fields[key] != float64(1) {
				t.Errorf("%q did not count as %s: %s", name, key, data)
			}
			for k, v := range fields {
				if count, ok := v.(float64); ok && k != key && count != 0 {
					t.Errorf("%q also counted as %s", name, k)
				}
			}
		}
	}
}

func TestScanCountMetadata(t *testing.T) {
	qp := &spannerpb.QueryPlan{}
	for _, tc := range []struct{ name, typ string }{
		{"Scan", "TableScan"}, {"Scan", " index_scan "}, {"Scan", "BatchScan"},
		{"Table Scan", ""}, {"Index·Scan", ""}, {"Batch Scan", ""},
		{"Scan", ""}, {"Scan", "FutureScan"}, {"Scan", "FilterScan"},
		{"Scan", "SearchIndexScan"}, {"Scan", "VectorIndexRootScan"}, {"Scan", "VectorIndexLeafScan"},
		{"Filter Scan", "TableScan"}, {"Recursive Spool Scan", "IndexScan"},
		{"Table Scan", "BatchScan"}, {"Index Scan", "FutureScan"},
	} {
		md := &structpb.Struct{Fields: map[string]*structpb.Value{"Full scan": structpb.NewBoolValue(true)}}
		if tc.typ != "" {
			md.Fields["scan_type"] = structpb.NewStringValue(tc.typ)
		}
		qp.PlanNodes = append(qp.PlanNodes, &spannerpb.PlanNode{
			Index: int32(len(qp.PlanNodes)), Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: tc.name, Metadata: md,
		})
	}
	// A physical batch input can feed two operators.
	for _, i := range []int{0, 1} {
		qp.PlanNodes[i].ChildLinks = []*spannerpb.PlanNode_ChildLink{{ChildIndex: 2}}
	}
	var row optimizerMatrixRow
	row.observePlan(qp)
	c := row.OperatorCounts
	if c.TableScan != 2 || c.IndexScan != 2 || c.BatchScan != 3 || c.ScanCount != 4 ||
		len(c.FullScans) != 4 || *row.FullScans != 4 || c.RecursiveSpoolScan != 1 || c.ByDisplayName["Scan"] != 9 {
		t.Fatalf("wrong physical scan counts: %+v, matrix full scans %v", c, row.FullScans)
	}
}

func TestOperatorCountsAbsentVersusZero(t *testing.T) {
	for _, qp := range []*spannerpb.QueryPlan{nil, {}, {PlanNodes: []*spannerpb.PlanNode{nil, {Kind: spannerpb.PlanNode_SCALAR, DisplayName: "Sort"}}}} {
		if countOperators(qp) != nil {
			t.Fatal("missing relational nodes yielded counts")
		}
	}
	counts := countOperators(&spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{{Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan"}}})
	if counts == nil || counts.ByDisplayName["Scan"] != 1 || counts.ScanCount != 0 || counts.Sort != 0 {
		t.Fatal("expected observed zeros")
	}
	var row optimizerMatrixRow
	row.observeOperators(&spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{{Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Sort"}}})
	if row.FullScans == nil || *row.FullScans != 0 {
		t.Fatal("missing observed matrix zero")
	}
	row.observeOperators(nil)
	if row.FullScans != nil || row.SpoolBuilds != nil || row.SpoolScans != nil {
		t.Fatal("missing relational nodes retained matrix counts")
	}
}

func TestOperatorCountsKeepUnfamiliarWrappersSeparate(t *testing.T) {
	plan := &spannerpb.QueryPlan{}
	for _, name := range []string{
		"Distributed Anti-Semi Apply", "Future Hash Join", "Future Hash Aggregate", "Recursive Spool Scan",
		"Push Broadcast Hash Join", "Hash Join", "Distributed Cross Apply", " Cross   APPLY ",
	} {
		plan.PlanNodes = append(plan.PlanNodes, &spannerpb.PlanNode{Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: name})
	}
	plan.PlanNodes[0].ShortRepresentation = &spannerpb.PlanNode_ShortRepresentation{Description: "Hash Aggregate"}
	got := countOperators(plan)
	if got == nil || len(got.ByDisplayName) != 8 || got.HashJoin != 1 || got.ApplyJoin != 1 ||
		got.HashAggregate != 0 || got.SpoolScan != 0 || got.PushBroadcastHashJoin != 1 || got.RecursiveSpoolScan != 1 ||
		got.DistributedAntiSemiApply != 1 || got.ByDisplayName["Distributed Anti-Semi Apply"] != 1 {
		t.Fatalf("wrapper names leaked into physical counters: %+v", got)
	}
}
