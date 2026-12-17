package profile_test

import (
	"fmt"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/profile"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

func ExampleSummarize() {
	stats := &spannerpb.ResultSetStats{QueryStats: &structpb.Struct{Fields: map[string]*structpb.Value{
		"rows_scanned": structpb.NewStringValue("0"),
	}}}
	result := profile.Summarize(stats)
	fmt.Println(result.RowsScanned.GetStringValue(), result.CPUTime == nil)
	// Output: 0 true
}

func TestSummarize(t *testing.T) {
	var stats spannerpb.ResultSetStats
	err := protojson.Unmarshal([]byte(`{
 "queryStats":{"rows_scanned":"0","deleted_rows_scanned":null,"optimizer_statistics_package":"   ","query_plan_cached":false,"optimizer_version":"9","cpu_time":"0.4 msecs","elapsed_time":"1 msecs"},
 "queryPlan":{"planNodes":[
 {"kind":"SCALAR","metadata":{"scan_target":"ignore"}},
 {"kind":"RELATIONAL","index":9,"metadata":{"scan_target":"T","scan_type":"TableScan"},"executionStats":{"scanned_rows":{"total":0},"Seek Count":{"total":false},"execution_summary":{"num_executions":"1"}}},
 {"kind":"RELATIONAL","index":3,"metadata":{"scan_target":"I"}},
 {"kind":"RELATIONAL","index":2,"displayName":"Hash Join","executionStats":{"HashJoin Extra Build Passes":{"total":"1"},"Rows Spilled":{"total":0},"Disk Usage (KBytes)":{"total":"2"}}}
 ]}
}`), &stats)
	if err != nil {
		t.Fatal(err)
	}
	before := proto.Clone(&stats)
	s := profile.Summarize(&stats)
	if !proto.Equal(&stats, before) || s.RowsScanned.GetStringValue() != "0" || s.DeletedRowsScanned != nil || s.OptimizerStatisticsPackage != nil || s.OptimizerVersion.GetStringValue() != "9" || s.CPUTime.GetStringValue() != "0.4 msecs" || s.ElapsedTime.GetStringValue() != "1 msecs" || !proto.Equal(s.QueryPlanCached, structpb.NewBoolValue(false)) {
		t.Fatalf("summary: %+v", s)
	}
	if len(s.Scans) != 2 || s.Scans[0].Index != 9 || s.Scans[0].Target != "T" || !proto.Equal(s.Scans[0].ScannedRows, structpb.NewNumberValue(0)) || s.Scans[0].Executions.GetStringValue() != "1" || s.Scans[0].SeekCount != nil || s.Scans[1].Index != 3 || s.Scans[1].ScannedRows != nil {
		t.Fatalf("scans: %+v", s.Scans)
	}
	if len(s.HashJoins) != 1 || s.HashJoins[0].Index != 2 || s.HashJoins[0].ExtraBuildPasses.GetStringValue() != "1" || s.HashJoins[0].RowsSpooled != nil || s.HashJoins[0].RowsSpilled == nil || s.HashJoins[0].DiskUsage.GetStringValue() != "2" {
		t.Fatalf("joins: %+v", s.HashJoins)
	}
	s.RowsScanned.Reset()
	s.QueryPlanCached.Reset()
	s.Scans[0].Executions.Reset()
	s.HashJoins[0].ExtraBuildPasses.Reset()
	if !proto.Equal(&stats, before) {
		t.Fatal("summary shares mutable values with original result")
	}
}

func TestNoMeasurements(t *testing.T) {
	for _, v := range []*spannerpb.ResultSetStats{nil, {}, {QueryPlan: &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{nil, {}}}}} {
		if s := profile.Summarize(v); s.RowsScanned != nil || s.Scans == nil || len(s.Scans) != 0 || len(s.HashJoins) != 0 {
			t.Fatalf("empty plan: %+v", s)
		}
	}
}
