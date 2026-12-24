package querycli

import (
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

// These counts describe physical nodes, not logical operators, executions,
// or the derived families used by PLAN contracts. A distributed wrapper and
// its local input are separate nodes. Keep the raw names for newer operators.
type operatorCounts struct {
	ByDisplayName   map[string]int `json:"by_display_name" yaml:"by_display_name"`
	HashAggregate   int            `json:"hash_aggregate" yaml:"hash_aggregate"`
	StreamAggregate int            `json:"stream_aggregate" yaml:"stream_aggregate"`
	SpoolBuild      int            `json:"spool_build" yaml:"spool_build"`
	SpoolScan       int            `json:"spool_scan" yaml:"spool_scan"`
	Sort            int            `json:"sort" yaml:"sort"`
	MinorSort       int            `json:"minor_sort" yaml:"minor_sort"`
	SortLimit       int            `json:"sort_limit" yaml:"sort_limit"`
	MinorSortLimit  int            `json:"minor_sort_limit" yaml:"minor_sort_limit"`
	HashJoin        int            `json:"hash_join" yaml:"hash_join"`
	ApplyJoin       int            `json:"apply_join" yaml:"apply_join"`
}

func countOperators(plan *spannerpb.QueryPlan) *operatorCounts {
	// Walk the flat node list once. A shared input can have multiple parents.
	var counts *operatorCounts
	for _, n := range plan.GetPlanNodes() {
		if n.GetKind() != spannerpb.PlanNode_RELATIONAL {
			continue
		}
		if counts == nil {
			counts = &operatorCounts{ByDisplayName: make(map[string]int)}
		}
		counts.ByDisplayName[n.GetDisplayName()]++
		// Use the same metadata rules as plan-report, but without suppressing
		// internal physical nodes under distributed joins.
		switch planReportOperatorFamily(n) {
		case "hash_aggregate":
			counts.HashAggregate++
		case "stream_aggregate":
			counts.StreamAggregate++
		case "hash_join":
			counts.HashJoin++
		case "apply_join":
			counts.ApplyJoin++
		case "spool_build":
			counts.SpoolBuild++
		case "spool_scan":
			counts.SpoolScan++
		default:
			name := strings.ToLower(strings.Join(strings.Fields(n.GetDisplayName()), " "))
			switch name {
			case "hash aggregate":
				counts.HashAggregate++
			case "stream aggregate":
				counts.StreamAggregate++
			case "spool build":
				counts.SpoolBuild++
			case "spool scan":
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
	return objectSchema(required, props)
}
