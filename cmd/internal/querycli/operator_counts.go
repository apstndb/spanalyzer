package querycli

import (
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

// These counts describe physical nodes, not logical operators, executions,
// or the derived families used by PLAN contracts. A distributed wrapper and
// its local input are separate nodes. Keep the raw names for newer operators.
type operatorCounts struct {
	ScanCount             int            `json:"scan_count" yaml:"scan_count"`
	FullScans             []string       `json:"full_scans" yaml:"full_scans"`
	DistributedCrossApply int            `json:"distributed_cross_apply" yaml:"distributed_cross_apply"`
	ByDisplayName         map[string]int `json:"by_display_name" yaml:"by_display_name"`
	HashAggregate         int            `json:"hash_aggregate" yaml:"hash_aggregate"`
	StreamAggregate       int            `json:"stream_aggregate" yaml:"stream_aggregate"`
	SpoolBuild            int            `json:"spool_build" yaml:"spool_build"`
	SpoolScan             int            `json:"spool_scan" yaml:"spool_scan"`
	Sort                  int            `json:"sort" yaml:"sort"`
	MinorSort             int            `json:"minor_sort" yaml:"minor_sort"`
	SortLimit             int            `json:"sort_limit" yaml:"sort_limit"`
	MinorSortLimit        int            `json:"minor_sort_limit" yaml:"minor_sort_limit"`
	HashJoin              int            `json:"hash_join" yaml:"hash_join"`
	ApplyJoin             int            `json:"apply_join" yaml:"apply_join"`
}

func countOperators(plan *spannerpb.QueryPlan) *operatorCounts {
	// Walk the flat node list once. A shared input can have multiple parents.
	var counts *operatorCounts
	for _, n := range plan.GetPlanNodes() {
		if n.GetKind() != spannerpb.PlanNode_RELATIONAL {
			continue
		}
		if counts == nil {
			counts = &operatorCounts{FullScans: []string{}, ByDisplayName: make(map[string]int)}
		}
		counts.ByDisplayName[n.GetDisplayName()]++
		// Match exact names here. The broader contract classifier infers
		// families from substrings, including new distributed wrappers.
		name := strings.ToLower(strings.Join(strings.Fields(n.GetDisplayName()), " "))
		switch name {
		case "scan":
			counts.ScanCount++
			if planReportOperatorMetadataString(n, "Full scan") == "true" {
				// A self-join can scan the same target twice. Keep names
				// as reported and reserve a slot even for an unnamed scan.
				target := n.GetMetadata().GetFields()["scan_target"].GetStringValue()
				counts.FullScans = append(counts.FullScans, target)
			}
		case "distributed cross apply":
			counts.DistributedCrossApply++
		case "aggregate":
			switch planReportOperatorMetadataString(n, "iterator_type") {
			case "hash":
				counts.HashAggregate++
			case "stream":
				counts.StreamAggregate++
			}
		case "hash aggregate":
			counts.HashAggregate++
		case "stream aggregate":
			counts.StreamAggregate++
		case "hash join":
			counts.HashJoin++
		case "apply join", "cross apply", "outer apply":
			counts.ApplyJoin++
		case "spoolbuild", "spool build":
			counts.SpoolBuild++
		case "spoolscan", "spool scan":
			counts.SpoolScan++
		case "sort", "local sort", "global sort":
			counts.Sort++
		case "minor sort", "local minor sort", "global minor sort":
			counts.MinorSort++
		case "sort limit", "local sort limit", "global sort limit":
			counts.SortLimit++
		case "minor sort limit", "local minor sort limit", "global minor sort limit":
			counts.MinorSortLimit++
		}
	}
	return counts
}

func operatorCountsSchema() map[string]any {
	keys := []string{"hash_aggregate", "stream_aggregate", "spool_build", "spool_scan", "sort", "minor_sort", "sort_limit", "minor_sort_limit", "hash_join", "apply_join"}
	props := map[string]any{
		"by_display_name": map[string]any{"type": "object", "additionalProperties": nonNegativeIntegerSchema("Number of relational nodes with this display name.")},
	}
	required := []any{"by_display_name"}
	for _, key := range keys {
		required = append(required, key)
		props[key] = nonNegativeIntegerSchema("Physical node count, independent of execution statistics.")
	}
	// Older v1alpha reports predate these fields.
	props["scan_count"] = nonNegativeIntegerSchema("Number of Scan nodes, including batch scans.")
	props["distributed_cross_apply"] = nonNegativeIntegerSchema("Number of Distributed Cross Apply wrappers.")
	props["full_scans"] = map[string]any{
		"type": "array", "items": map[string]any{"type": "string"},
		"description": "Targets marked Full scan in plan node order. Empty strings represent absent names.",
	}
	return objectSchema(required, props)
}
