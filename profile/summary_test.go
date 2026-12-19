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

func TestSummarizeQueryMetricsAndBatches(t *testing.T) {
	var stats spannerpb.ResultSetStats
	err := protojson.Unmarshal([]byte(`{
 "queryStats":{
  "runtime_cached":false,"query_plan_cached":"true","time_to_first_row":"1.5 msecs",
  "server_queue_delay":3,"locking_delay":null,"client_wait_time":"2 usecs",
  "filesystem_delay_seconds":"0.25 msecs","runtime_creation_time":"1 usecs",
  "query_plan_creation_time":"0.125 secs","memory_peak_usage_bytes":"25",
  "total_memory_peak_usage_byte":"50","data_bytes_read":0,"bytes_returned":"0",
  "remote_server_calls":"6/8","Number of Batches":{"total":5}
 },
 "queryPlan":{"planNodes":[
  {"index":3,"kind":"RELATIONAL","displayName":"Distributed Cross Apply",
   "executionStats":{"Number of Batches":{"total":"5","unit":"batches"}}},
  {"index":2,"kind":"RELATIONAL","displayName":"Distributed Cross Apply",
   "executionStats":{"Number of Batches":{"total":0,"unit":"batches"}}},
  {"index":1,"kind":"RELATIONAL","displayName":"Distributed Cross Apply",
   "executionStats":{"Number of Batches":{"mean":"1","unit":"batches"}}},
  {"index":8,"kind":"SCALAR","executionStats":{"Number of Batches":{"total":"99"}}}
 ]}
}`), &stats)
	if err != nil {
		t.Fatal(err)
	}
	before := proto.Clone(&stats)
	s := profile.Summarize(&stats)
	for _, check := range []struct {
		key  string
		got  *structpb.Value
		want *structpb.Value
	}{
		{"runtime_cached", s.RuntimeCached, structpb.NewBoolValue(false)},
		{"query_plan_cached", s.QueryPlanCached, structpb.NewStringValue("true")},
		{"time_to_first_row", s.TimeToFirstRow, structpb.NewStringValue("1.5 msecs")},
		{"server_queue_delay", s.ServerQueueDelay, structpb.NewNumberValue(3)},
		{"locking_delay", s.LockingDelay, nil},
		{"client_wait_time", s.ClientWaitTime, structpb.NewStringValue("2 usecs")},
		{"filesystem_delay_seconds", s.FilesystemDelaySeconds, structpb.NewStringValue("0.25 msecs")},
		{"runtime_creation_time", s.RuntimeCreationTime, structpb.NewStringValue("1 usecs")},
		{"query_plan_creation_time", s.QueryPlanCreationTime, structpb.NewStringValue("0.125 secs")},
		{"memory_peak_usage_bytes", s.MemoryPeakUsageBytes, structpb.NewStringValue("25")},
		{"total_memory_peak_usage_byte", s.TotalMemoryPeakUsageByte, structpb.NewStringValue("50")},
		{"data_bytes_read", s.DataBytesRead, structpb.NewNumberValue(0)},
		{"bytes_returned", s.BytesReturned, structpb.NewStringValue("0")},
		{"remote_server_calls", s.RemoteServerCalls, structpb.NewStringValue("6/8")},
	} {
		if !proto.Equal(check.got, check.want) {
			t.Errorf("%s: got %v, want %v", check.key, check.got, check.want)
		}
	}
	if len(s.BatchCounts) != 2 || s.BatchCounts[0].Index != 3 ||
		s.BatchCounts[0].Batches.GetStringValue() != "5" || s.BatchCounts[1].Index != 2 ||
		!proto.Equal(s.BatchCounts[1].Batches, structpb.NewNumberValue(0)) {
		t.Fatalf("batch counts: %+v", s.BatchCounts)
	}
	s.RuntimeCached.Reset()
	s.DataBytesRead.Reset()
	s.BatchCounts[0].Batches.Reset()
	if !proto.Equal(&stats, before) {
		t.Fatal("summary shares mutable values with original result")
	}
}
