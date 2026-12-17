package plan

import (
	"sort"
	"strings"
)

// Operator is the normalized operator view used by predefined contracts.
type Operator struct {
	Index               int32          `json:"index" yaml:"index"`
	DisplayName         string         `json:"display_name" yaml:"display_name"`
	Expression          string         `json:"expression,omitempty" yaml:"expression,omitempty"`
	Family              string         `json:"family" yaml:"family"`
	ExecutionMethod     string         `json:"execution_method,omitempty" yaml:"execution_method,omitempty"`
	IteratorType        string         `json:"iterator_type,omitempty" yaml:"iterator_type,omitempty"`
	ScanMethod          string         `json:"scan_method,omitempty" yaml:"scan_method,omitempty"`
	ScanFormat          string         `json:"scan_format,omitempty" yaml:"scan_format,omitempty"`
	ScanType            string         `json:"scan_type,omitempty" yaml:"scan_type,omitempty"`
	ScanTarget          string         `json:"scan_target,omitempty" yaml:"scan_target,omitempty"`
	SeekableKeySize     string         `json:"seekable_key_size,omitempty" yaml:"seekable_key_size,omitempty"`
	JoinType            string         `json:"join_type,omitempty" yaml:"join_type,omitempty"`
	JoinConfiguration   string         `json:"join_configuration,omitempty" yaml:"join_configuration,omitempty"`
	CallType            string         `json:"call_type,omitempty" yaml:"call_type,omitempty"`
	DistributionTable   string         `json:"distribution_table,omitempty" yaml:"distribution_table,omitempty"`
	SubqueryClusterNode string         `json:"subquery_cluster_node,omitempty" yaml:"subquery_cluster_node,omitempty"`
	SpoolName           string         `json:"spool_name,omitempty" yaml:"spool_name,omitempty"`
	TVFName             string         `json:"tvf_name,omitempty" yaml:"tvf_name,omitempty"`
	ScalarAggregate     bool           `json:"scalar_aggregate,omitempty" yaml:"scalar_aggregate,omitempty"`
	FullScan            bool           `json:"full_scan,omitempty" yaml:"full_scan,omitempty"`
	ChildIndexes        []int32        `json:"child_indexes" yaml:"child_indexes"`
	DescendantIndexes   []int32        `json:"descendant_indexes" yaml:"descendant_indexes"`
	SubtreeFamilyCounts map[string]int `json:"subtree_family_counts" yaml:"subtree_family_counts"`
}

// OperatorEdge records a PlanNode parent-child edge.
type OperatorEdge struct {
	ParentIndex int32  `json:"parent_index" yaml:"parent_index"`
	ChildIndex  int32  `json:"child_index" yaml:"child_index"`
	Type        string `json:"type,omitempty" yaml:"type,omitempty"`
	Variable    string `json:"variable,omitempty" yaml:"variable,omitempty"`
	Expression  string `json:"expression,omitempty" yaml:"expression,omitempty"`
}

// Diagnostic records plan normalization or classification warnings.
type Diagnostic struct {
	ID      string `json:"id" yaml:"id"`
	Message string `json:"message" yaml:"message"`
}

func streamBlockingOperatorFamily(family string) bool {
	switch family {
	case "aggregate",
		"bloom_filter_build",
		"blocking_operator",
		"full_sort",
		"hash_aggregate",
		"hash_join",
		"join",
		"push_broadcast_hash_join",
		"spool_build":
		return true
	default:
		return false
	}
}

// IsBlocking reports whether this operator needs its full input before emitting a row.
func (operator Operator) IsBlocking() bool {
	return streamBlockingOperatorFamily(operator.Family) ||
		(operator.Family == "stream_aggregate" && operator.ScalarAggregate)
}

func normalizeOperatorName(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), " "))
}

// OperatorFamilyCounts returns a complete zero-filled operator family count map.
func OperatorFamilyCounts(operators []Operator) map[string]int {
	counts := ZeroOperatorFamilyCounts()
	for _, operator := range operators {
		if operator.Family != "" {
			counts[operator.Family]++
			for _, derived := range DerivedOperatorFamiliesForOperator(operator) {
				counts[derived]++
			}
		}
	}
	return counts
}

// OperatorFamilyCountsOrEmpty returns a complete zero-filled copy of counts.
func OperatorFamilyCountsOrEmpty(counts map[string]int) map[string]int {
	out := ZeroOperatorFamilyCounts()
	for family, count := range counts {
		out[family] = count
	}
	AddDerivedOperatorFamilyCounts(out)
	return out
}

// AddDerivedOperatorFamilyCounts updates count-only umbrella families in counts.
func AddDerivedOperatorFamilyCounts(counts map[string]int) {
	counts["explicit_sort"] = counts["full_sort"] + counts["minor_sort"]
	metadataAwareBlockingCount := counts["blocking_operator"]
	blockingCount := 0
	for family, count := range counts {
		if family == "blocking_operator" {
			continue
		}
		if streamBlockingOperatorFamily(family) {
			blockingCount += count
		}
	}
	if metadataAwareBlockingCount > blockingCount {
		blockingCount = metadataAwareBlockingCount
	}
	counts["blocking_operator"] = blockingCount
}

// DerivedOperatorFamilies returns the count-only umbrella families that a
// concrete operator family contributes to, in lexicographic order — the same
// canonical order [ObservedOperatorFamilies] uses, since umbrella families
// are mutually incomparable and have no semantic order. Concrete
// classification stays single-valued per operator; umbrella membership is
// overlapping (full_sort belongs to both umbrellas, minor_sort only to
// explicit_sort, hash_join only to blocking_operator), so the overall family
// vocabulary forms a DAG rather than a tree. This must stay consistent with
// [AddDerivedOperatorFamilyCounts], which is pinned by a test.
func DerivedOperatorFamilies(family string) []string {
	return DerivedOperatorFamiliesForOperator(Operator{Family: family})
}

// DerivedOperatorFamiliesForOperator returns the count-only umbrella families
// that operator contributes to. Unlike [DerivedOperatorFamilies], this helper
// can account for normalized metadata: a scalar stream aggregate must consume
// its complete input before producing its single output row and is therefore a
// blocking operator even though grouped stream aggregates can emit rows as
// their ordered groups complete.
func DerivedOperatorFamiliesForOperator(operator Operator) []string {
	var out []string
	if operator.Family == "full_sort" || operator.Family == "minor_sort" {
		out = append(out, "explicit_sort")
	}
	if operator.Family != "blocking_operator" && operator.IsBlocking() {
		out = append(out, "blocking_operator")
	}
	sort.Strings(out)
	return out
}

// ZeroOperatorFamilyCounts returns a complete zero-filled operator family map.
func ZeroOperatorFamilyCounts() map[string]int {
	counts := make(map[string]int, len(KnownOperatorFamilies()))
	for _, family := range KnownOperatorFamilies() {
		counts[family] = 0
	}
	return counts
}

// KnownOperatorFamilies returns all normalized operator families.
func KnownOperatorFamilies() []string {
	return []string{
		"aggregate",
		"anti_semi_apply",
		"apply_mutations",
		"array_subquery",
		"array_unnest",
		"bloom_filter_build",
		"blocking_operator",
		"change_stream_tvf",
		"compute",
		"compute_struct",
		"create_batch",
		"crowd",
		"data_block_to_row",
		"apply_join",
		"distributed_anti_semi_apply",
		"distributed_anti_semi_apply_internal_apply",
		"distributed_merge_union",
		"distributed_cross_apply",
		"distributed_cross_apply_internal_apply",
		"distributed_semi_apply",
		"distributed_semi_apply_internal_apply",
		"distributed_union",
		"empty_relation",
		"explicit_sort",
		"filter",
		"filter_scan",
		"full_sort",
		"generate_relation",
		"hash_aggregate",
		"hash_join",
		"join",
		"key_range_accumulator",
		"limit",
		"local_split_union",
		"merge_join",
		"mini_batch_assign",
		"mini_batch_key_order",
		"minor_sort",
		"push_broadcast_hash_join",
		"push_broadcast_hash_join_internal_hash_join",
		"recursive_spool_scan",
		"random_id_assign",
		"recursive_union",
		"row_count",
		"row_to_data_block",
		"scalar",
		"scan",
		"scalar_subquery",
		"search_predicate",
		"search_query_conversion_tvf",
		"serialize_result",
		"semi_apply",
		"spool_build",
		"spool_scan",
		"stream_aggregate",
		"tvf",
		"union_all",
		"union_input",
		"unit_relation",
		"verify_determinism",
		"unknown",
	}
}

// ConcreteOperatorFamilies returns operator families that can appear directly
// in normalized_operators[].family. Derived umbrella families such as
// explicit_sort and blocking_operator are intentionally omitted.
func ConcreteOperatorFamilies() []string {
	out := make([]string, 0, len(KnownOperatorFamilies()))
	for _, family := range KnownOperatorFamilies() {
		if family == "explicit_sort" || family == "blocking_operator" {
			continue
		}
		out = append(out, family)
	}
	return out
}

// KnownOperatorFamily reports whether family is a supported normalized family.
func KnownOperatorFamily(family string) bool {
	for _, known := range KnownOperatorFamilies() {
		if family == known {
			return true
		}
	}
	return false
}
