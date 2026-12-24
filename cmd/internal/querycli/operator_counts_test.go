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
	for i, name := range []string{"Hash Join", "Distributed Cross Apply", "Cross Apply", "Aggregate", "Aggregate", "Aggregate", "Aggregate", "SpoolBuild", "Spool Scan", "SpoolScan", "Sort", "Minor Sort", "Sort Limit", "Minor Sort Limit", "Future Operator", "Hash Join"} {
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

func TestOperatorCountsAbsentVersusZero(t *testing.T) {
	for _, qp := range []*spannerpb.QueryPlan{nil, {}, {PlanNodes: []*spannerpb.PlanNode{nil, {Kind: spannerpb.PlanNode_SCALAR, DisplayName: "Sort"}}}} {
		if countOperators(qp) != nil {
			t.Fatal("missing relational nodes yielded counts")
		}
	}
	counts := countOperators(&spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{{Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan"}}})
	if counts == nil || counts.ByDisplayName["Scan"] != 1 || counts.Sort != 0 {
		t.Fatal("expected observed zeros")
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
		got.HashAggregate != 0 || got.SpoolScan != 0 || got.ByDisplayName["Distributed Anti-Semi Apply"] != 1 {
		t.Fatalf("wrapper names leaked into physical counters: %+v", got)
	}
}
