// Package profile reads selected execution statistics from a Spanner result.
// It needs no connection, SQL parser or execution plan evaluator.
package profile

import (
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// Summary keeps query-level statistics separate from individual operators.
// Each metric preserves its reported scalar type and units. A nil value means
// that no usable measurement was supplied. Zero is a measurement.
// JSON omits absent QueryMetrics fields and empty BatchCounts.
type Summary struct {
	PlanNodesSHA256 string          `json:"plan_nodes_sha256,omitempty"`
	RowsScanned     *structpb.Value `json:"rows_scanned"`
	QueryPlanCached *structpb.Value `json:"query_plan_cached"`
	// DeletedRowsScanned is query_stats.deleted_rows_scanned, null when
	// absent; an explicit 0 stays.
	DeletedRowsScanned *structpb.Value `json:"deleted_rows_scanned"`
	CPUTime            *structpb.Value `json:"cpu_time"`
	ElapsedTime        *structpb.Value `json:"elapsed_time"`
	// OptimizerVersion and OptimizerStatisticsPackage are what this capture
	// reported in query_stats, recorded or live; null when absent or, for
	// the package, empty.
	OptimizerVersion           *structpb.Value `json:"optimizer_version"`
	OptimizerStatisticsPackage *structpb.Value `json:"optimizer_statistics_package"`

	QueryMetrics
	Scans       []Scan       `json:"scans"`
	HashJoins   []HashJoin   `json:"hash_joins,omitempty"`
	BatchCounts []BatchCount `json:"batch_counts,omitempty"`
}

// QueryMetrics holds additional query-level statistics reported by the server.
// Values retain their original scalar type and units when present.
type QueryMetrics struct {
	// StatisticsSinceLastRestart marks counters scoped to the last part
	// of a restarted query. Keep the flag absent when it wasn't reported.
	// https://docs.cloud.google.com/spanner/docs/query-plan-visualizer-overview#query-restarts
	StatisticsSinceLastRestart *structpb.Value `json:"statistics_since_last_restart,omitempty"`
	// RowsReturned is the server counter. The client can receive more rows.
	RowsReturned *structpb.Value `json:"rows_returned,omitempty"`

	TimeToFirstRow   *structpb.Value `json:"time_to_first_row,omitempty"`
	ServerQueueDelay *structpb.Value `json:"server_queue_delay,omitempty"`
	LockingDelay     *structpb.Value `json:"locking_delay,omitempty"`
	ClientWaitTime   *structpb.Value `json:"client_wait_time,omitempty"`
	// FilesystemDelaySeconds uses the server's field name. The value can carry
	// other units, such as milliseconds, as part of the reported string.
	FilesystemDelaySeconds   *structpb.Value `json:"filesystem_delay_seconds,omitempty"`
	RuntimeCached            *structpb.Value `json:"runtime_cached,omitempty"`
	RuntimeCreationTime      *structpb.Value `json:"runtime_creation_time,omitempty"`
	QueryPlanCreationTime    *structpb.Value `json:"query_plan_creation_time,omitempty"`
	MemoryPeakUsageBytes     *structpb.Value `json:"memory_peak_usage_bytes,omitempty"`
	TotalMemoryPeakUsageByte *structpb.Value `json:"total_memory_peak_usage_byte,omitempty"`
	DataBytesRead            *structpb.Value `json:"data_bytes_read,omitempty"`
	BytesReturned            *structpb.Value `json:"bytes_returned,omitempty"`
	// RemoteServerCalls preserves the server's scalar, including "A/B" strings.
	RemoteServerCalls *structpb.Value `json:"remote_server_calls,omitempty"`
}

// BatchCount holds the reported Number of Batches total for one relational
// plan node. Index identifies that node within this capture.
type BatchCount struct {
	Index   int32           `json:"index"`
	Batches *structpb.Value `json:"batches"`
}

// Scan holds totals for one relational node with a scan target. Index is
// the plan node index within this capture, independent of slice position.
type Scan struct {
	Index       int32           `json:"index"`
	Target      string          `json:"target"`
	ScanType    string          `json:"scan_type,omitempty"`
	ScannedRows *structpb.Value `json:"scanned_rows"`
	SeekCount   *structpb.Value `json:"seek_count"`
	Executions  *structpb.Value `json:"executions"`
	// DeletedRows is the scan's deleted_rows total: deleted rows it read
	// past. Null when the capture did not report it; an explicit 0 stays.
	DeletedRows *structpb.Value `json:"deleted_rows"`
}

// HashJoin keeps totals local to their plan node. Spooling
// and spilling have distinct counter names and are never inferred from disk use.
type HashJoin struct {
	Index            int32           `json:"index"`
	ExtraBuildPasses *structpb.Value `json:"extra_build_passes"`
	DiskUsage        *structpb.Value `json:"disk_usage"`
	RowsSpooled      *structpb.Value `json:"rows_spooled"`
	RowsSpilled      *structpb.Value `json:"rows_spilled"`
}

// Summarize returns independent copies of metrics in plan order. A nil
// input, a statement without a plan or a partial capture is allowed. The
// presence of a node alone does not establish that it ran.
func Summarize(stats *spannerpb.ResultSetStats) Summary {
	q := stats.GetQueryStats().GetFields()
	m := Summary{
		PlanNodesSHA256:            PlanNodesSHA256(stats.GetQueryPlan()),
		RowsScanned:                metric(q["rows_scanned"]),
		DeletedRowsScanned:         metric(q["deleted_rows_scanned"]),
		CPUTime:                    metric(q["cpu_time"]),
		ElapsedTime:                metric(q["elapsed_time"]),
		OptimizerVersion:           metric(q["optimizer_version"]),
		OptimizerStatisticsPackage: metric(q["optimizer_statistics_package"]),
		QueryPlanCached:            flagValue(q["query_plan_cached"]),
		QueryMetrics: QueryMetrics{
			StatisticsSinceLastRestart: flagValue(q["statistics_since_last_restart"]),
			RowsReturned:               metric(q["rows_returned"]),
			TimeToFirstRow:             metric(q["time_to_first_row"]),
			ServerQueueDelay:           metric(q["server_queue_delay"]),
			LockingDelay:               metric(q["locking_delay"]),
			ClientWaitTime:             metric(q["client_wait_time"]),
			FilesystemDelaySeconds:     metric(q["filesystem_delay_seconds"]),
			RuntimeCached:              flagValue(q["runtime_cached"]),
			RuntimeCreationTime:        metric(q["runtime_creation_time"]),
			QueryPlanCreationTime:      metric(q["query_plan_creation_time"]),
			MemoryPeakUsageBytes:       metric(q["memory_peak_usage_bytes"]),
			TotalMemoryPeakUsageByte:   metric(q["total_memory_peak_usage_byte"]),
			DataBytesRead:              metric(q["data_bytes_read"]),
			BytesReturned:              metric(q["bytes_returned"]),
			RemoteServerCalls:          metric(q["remote_server_calls"]),
		},
		Scans: []Scan{},
	}
	for _, n := range stats.GetQueryPlan().GetPlanNodes() {
		if n.GetKind() != spannerpb.PlanNode_RELATIONAL {
			continue
		}
		values := n.GetExecutionStats().GetFields()
		total := func(k string) *structpb.Value { return metric(values[k].GetStructValue().GetFields()["total"]) }
		if batches := total("Number of Batches"); batches != nil {
			m.BatchCounts = append(m.BatchCounts, BatchCount{Index: n.Index, Batches: batches})
		}
		if n.GetDisplayName() == "Hash Join" {
			m.HashJoins = append(m.HashJoins, HashJoin{
				Index: n.Index, ExtraBuildPasses: total("HashJoin Extra Build Passes"),
				DiskUsage: total("Disk Usage (KBytes)"), RowsSpooled: total("Rows Spooled"), RowsSpilled: total("Rows Spilled"),
			})
		}
		meta := n.GetMetadata().GetFields()
		if meta["scan_target"].GetStringValue() == "" {
			continue
		}
		m.Scans = append(m.Scans, Scan{
			Index: n.Index, Target: meta["scan_target"].GetStringValue(), ScanType: meta["scan_type"].GetStringValue(),
			ScannedRows: total("scanned_rows"), SeekCount: total("Seek Count"), DeletedRows: total("deleted_rows"),
			Executions: metric(values["execution_summary"].GetStructValue().GetFields()["num_executions"]),
		})
	}
	return m
}

// Query flags accept both booleans and the server's string equivalents.
func flagValue(v *structpb.Value) *structpb.Value {
	if _, ok := v.GetKind().(*structpb.Value_BoolValue); ok || v.GetStringValue() == "true" || v.GetStringValue() == "false" {
		return proto.Clone(v).(*structpb.Value)
	}
	return nil
}

// Statistics are open-ended protobuf Structs. Only scalar metric values
// establish that a measurement exists; ignore nulls, booleans, containers and blank strings.
func metric(v *structpb.Value) *structpb.Value {
	switch x := v.GetKind().(type) {
	case *structpb.Value_NumberValue:
		return proto.Clone(v).(*structpb.Value)
	case *structpb.Value_StringValue:
		if strings.TrimSpace(x.StringValue) != "" {
			return proto.Clone(v).(*structpb.Value)
		}
	}
	return nil
}
