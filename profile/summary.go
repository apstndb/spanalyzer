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
type Summary struct {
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

	Scans     []Scan     `json:"scans"`
	HashJoins []HashJoin `json:"hash_joins,omitempty"`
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
		RowsScanned:                metric(q["rows_scanned"]),
		DeletedRowsScanned:         metric(q["deleted_rows_scanned"]),
		CPUTime:                    metric(q["cpu_time"]),
		ElapsedTime:                metric(q["elapsed_time"]),
		OptimizerVersion:           metric(q["optimizer_version"]),
		OptimizerStatisticsPackage: metric(q["optimizer_statistics_package"]),
		Scans:                      []Scan{},
	}
	// The cache flag is metadata. Booleans are invalid as execution counters.
	cached := q["query_plan_cached"]
	if _, ok := cached.GetKind().(*structpb.Value_BoolValue); ok || cached.GetStringValue() == "true" || cached.GetStringValue() == "false" {
		m.QueryPlanCached = proto.Clone(cached).(*structpb.Value)
	}
	for _, n := range stats.GetQueryPlan().GetPlanNodes() {
		if n.GetKind() != spannerpb.PlanNode_RELATIONAL {
			continue
		}
		values := n.GetExecutionStats().GetFields()
		total := func(k string) *structpb.Value { return metric(values[k].GetStructValue().GetFields()["total"]) }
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
