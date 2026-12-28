package querycli

import (
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract/plan"
)

// Count physical nodes once, including the local input of each distributed
// wrapper. Keep exact display names even when a family is unknown.
type operatorCounts struct {
	ScanCount                int            `json:"scan_count" yaml:"scan_count"`
	TableScan                int            `json:"table_scan" yaml:"table_scan"`
	IndexScan                int            `json:"index_scan" yaml:"index_scan"`
	BatchScan                int            `json:"batch_scan" yaml:"batch_scan"`
	FullScans                []string       `json:"full_scans" yaml:"full_scans"`
	DistributedCrossApply    int            `json:"distributed_cross_apply" yaml:"distributed_cross_apply"`
	DistributedSemiApply     int            `json:"distributed_semi_apply" yaml:"distributed_semi_apply"`
	DistributedAntiSemiApply int            `json:"distributed_anti_semi_apply" yaml:"distributed_anti_semi_apply"`
	ByDisplayName            map[string]int `json:"by_display_name" yaml:"by_display_name"`
	HashAggregate            int            `json:"hash_aggregate" yaml:"hash_aggregate"`
	StreamAggregate          int            `json:"stream_aggregate" yaml:"stream_aggregate"`
	SpoolBuild               int            `json:"spool_build" yaml:"spool_build"`
	SpoolScan                int            `json:"spool_scan" yaml:"spool_scan"`
	RecursiveSpoolScan       int            `json:"recursive_spool_scan" yaml:"recursive_spool_scan"`
	Sort                     int            `json:"sort" yaml:"sort"`
	MinorSort                int            `json:"minor_sort" yaml:"minor_sort"`
	SortLimit                int            `json:"sort_limit" yaml:"sort_limit"`
	MinorSortLimit           int            `json:"minor_sort_limit" yaml:"minor_sort_limit"`
	HashJoin                 int            `json:"hash_join" yaml:"hash_join"`
	MergeJoin                int            `json:"merge_join" yaml:"merge_join"`
	PushBroadcastHashJoin    int            `json:"push_broadcast_hash_join" yaml:"push_broadcast_hash_join"`
	ApplyJoin                int            `json:"apply_join" yaml:"apply_join"`
	SemiApply                int            `json:"semi_apply" yaml:"semi_apply"`
	AntiSemiApply            int            `json:"anti_semi_apply" yaml:"anti_semi_apply"`
}

func countOperators(qp *spannerpb.QueryPlan) *operatorCounts {
	// Walk the flat node list once. A shared input can have multiple parents.
	var counts *operatorCounts
	for _, n := range qp.GetPlanNodes() {
		if n.GetKind() != spannerpb.PlanNode_RELATIONAL {
			continue
		}
		if counts == nil {
			counts = &operatorCounts{FullScans: []string{}, ByDisplayName: make(map[string]int)}
		}
		counts.ByDisplayName[n.GetDisplayName()]++
		switch physicalOperatorFamily(n) {
		case "table_scan":
			counts.TableScan++
			counts.observeScan(n)
		case "index_scan":
			counts.IndexScan++
			counts.observeScan(n)
		case "batch_scan":
			counts.BatchScan++
		case "distributed_cross_apply":
			counts.DistributedCrossApply++
		case "distributed_semi_apply":
			counts.DistributedSemiApply++
		case "distributed_anti_semi_apply":
			counts.DistributedAntiSemiApply++
		case "hash_aggregate":
			counts.HashAggregate++
		case "stream_aggregate":
			counts.StreamAggregate++
		case "hash_join":
			counts.HashJoin++
		case "merge_join":
			counts.MergeJoin++
		case "push_broadcast_hash_join":
			counts.PushBroadcastHashJoin++
		case "apply_join":
			counts.ApplyJoin++
		case "semi_apply":
			counts.SemiApply++
		case "anti_semi_apply":
			counts.AntiSemiApply++
		case "spool_build":
			counts.SpoolBuild++
		case "spool_scan":
			counts.SpoolScan++
		case "recursive_spool_scan":
			counts.RecursiveSpoolScan++
		case "full_sort":
			counts.Sort++
		case "minor_sort":
			counts.MinorSort++
		case "sort_limit":
			counts.SortLimit++
		case "minor_sort_limit":
			counts.MinorSortLimit++
		}
	}
	return counts
}

func (counts *operatorCounts) observeScan(n *spannerpb.PlanNode) {
	counts.ScanCount++
	if plan.OperatorMetadataString(n, "Full scan") == "true" {
		// Keep repeated targets and reserve a slot for unnamed scans.
		target := n.GetMetadata().GetFields()["scan_target"].GetStringValue()
		counts.FullScans = append(counts.FullScans, target)
	}
}

func physicalOperatorFamily(n *spannerpb.PlanNode) string {
	name := strings.ReplaceAll(n.GetDisplayName(), "·", " ")
	name = strings.ToLower(strings.Join(strings.Fields(name), " "))
	name = strings.ReplaceAll(name, "anti-semi", "anti semi")
	if scope, base, ok := strings.Cut(name, " "); ok && (scope == "local" || scope == "global") {
		switch base {
		case "aggregate", "hash aggregate", "stream aggregate", "sort", "minor sort", "sort limit", "minor sort limit":
			name = base
		case "semi apply", "anti semi apply", "cross apply", "outer apply", "apply join":
			if scope == "local" {
				name = base
			}
		}
	}

	switch name {
	case "scan", "table scan", "index scan", "batch scan", "tablescan", "indexscan", "batchscan":
		return physicalScanType(n, name)
	case "sort limit", "minor sort limit":
		// The contract families combine sorts with and without a limit.
		return strings.ReplaceAll(name, " ", "_")
	case "spool build", "spool scan":
		name = strings.ReplaceAll(name, " ", "")
	}

	// OperatorFamily also infers families from substrings and descriptions.
	// Only pass known physical names through so a future wrapper cannot
	// silently inflate the local Hash Join count.
	switch name {
	case "aggregate", "hash aggregate", "stream aggregate", "sort", "minor sort",
		"spoolbuild", "spoolscan", "recursive spool scan",
		"hash join", "merge join", "push broadcast hash join", "push broadcast hash join outer apply",
		"push broadcast hash join semi apply", "push broadcast hash join anti semi apply",
		"apply join", "cross apply", "outer apply", "semi apply", "anti semi apply",
		"distributed apply", "distributed cross apply", "distributed outer apply",
		"distributed semi apply", "distributed anti semi apply":
		return plan.OperatorFamily(&spannerpb.PlanNode{DisplayName: name, Metadata: n.GetMetadata()})
	}
	return ""
}

func physicalScanType(n *spannerpb.PlanNode, name string) string {
	// Use the same scan_type normalization as NormalizeAccessPaths.
	// An explicit type takes precedence over a typed display name.
	typ := plan.OperatorMetadataString(n, "scan_type")
	if typ == "" {
		typ = name
	}
	switch typ {
	case "table_scan", "table scan", "tablescan":
		return "table_scan"
	case "index_scan", "index scan", "indexscan":
		return "index_scan"
	case "batch_scan", "batch scan", "batchscan":
		return "batch_scan"
	}
	return ""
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
	for _, key := range []string{"merge_join", "push_broadcast_hash_join", "semi_apply", "anti_semi_apply", "distributed_semi_apply", "distributed_anti_semi_apply", "recursive_spool_scan"} {
		props[key] = nonNegativeIntegerSchema("Physical node count, independent of execution statistics.")
	}
	props["scan_count"] = nonNegativeIntegerSchema("Number of physical table and index scans (table_scan + index_scan).")
	props["table_scan"] = nonNegativeIntegerSchema("Number of table scans.")
	props["index_scan"] = nonNegativeIntegerSchema("Number of secondary index scans.")
	props["batch_scan"] = nonNegativeIntegerSchema("Number of batch scans, excluded from scan_count.")
	props["distributed_cross_apply"] = nonNegativeIntegerSchema("Number of Distributed Cross Apply, Distributed Outer Apply and Distributed Apply wrappers.")
	props["full_scans"] = map[string]any{
		"type": "array", "items": map[string]any{"type": "string"},
		"description": "Table and index targets marked Full scan in plan node order. Empty strings represent absent names.",
	}
	return objectSchema(required, props)
}
