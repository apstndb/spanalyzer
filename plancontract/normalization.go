package plancontract

import (
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract/plan"
)

// Existing contract callers can pass normalized values without converting them.
// Import plan directly when no CEL evaluation is needed.
type (
	Operator         = plan.Operator
	OperatorEdge     = plan.OperatorEdge
	Diagnostic       = plan.Diagnostic
	ScanTarget       = plan.ScanTarget
	ScanCondition    = plan.ScanCondition
	AccessPath       = plan.AccessPath
	SeekKeyPredicate = plan.SeekKeyPredicate
)

const (
	AccessPathNormalizationVersion = plan.AccessPathNormalizationVersion
	SeekKeyPredicateEquality       = plan.SeekKeyPredicateEquality
	SeekKeyPredicateRange          = plan.SeekKeyPredicateRange
	SeekKeyPredicateInList         = plan.SeekKeyPredicateInList
	SeekKeyPredicatePrefix         = plan.SeekKeyPredicatePrefix
	SeekKeyPredicateNullPoint      = plan.SeekKeyPredicateNullPoint
	SeekKeyPredicateNotNull        = plan.SeekKeyPredicateNotNull
	SeekKeyPredicateExclusion      = plan.SeekKeyPredicateExclusion
	SeekKeyPredicateGuard          = plan.SeekKeyPredicateGuard
	SeekKeyPredicateOuterGuard     = plan.SeekKeyPredicateOuterGuard
	SeekKeyPredicateUnknown        = plan.SeekKeyPredicateUnknown
)

// OperatorFamilyCounts delegates to [plan.OperatorFamilyCounts].
func OperatorFamilyCounts(operators []Operator) map[string]int {
	return plan.OperatorFamilyCounts(operators)
}

// OperatorFamilyCountsOrEmpty delegates to [plan.OperatorFamilyCountsOrEmpty].
func OperatorFamilyCountsOrEmpty(counts map[string]int) map[string]int {
	return plan.OperatorFamilyCountsOrEmpty(counts)
}

// AddDerivedOperatorFamilyCounts delegates to [plan.AddDerivedOperatorFamilyCounts].
func AddDerivedOperatorFamilyCounts(counts map[string]int) {
	plan.AddDerivedOperatorFamilyCounts(counts)
}

// DerivedOperatorFamilies delegates to [plan.DerivedOperatorFamilies].
func DerivedOperatorFamilies(family string) []string {
	return plan.DerivedOperatorFamilies(family)
}

// DerivedOperatorFamiliesForOperator delegates to [plan.DerivedOperatorFamiliesForOperator].
func DerivedOperatorFamiliesForOperator(operator Operator) []string {
	return plan.DerivedOperatorFamiliesForOperator(operator)
}

// ZeroOperatorFamilyCounts delegates to [plan.ZeroOperatorFamilyCounts].
func ZeroOperatorFamilyCounts() map[string]int {
	return plan.ZeroOperatorFamilyCounts()
}

// KnownOperatorFamilies delegates to [plan.KnownOperatorFamilies].
func KnownOperatorFamilies() []string {
	return plan.KnownOperatorFamilies()
}

// ConcreteOperatorFamilies delegates to [plan.ConcreteOperatorFamilies].
func ConcreteOperatorFamilies() []string {
	return plan.ConcreteOperatorFamilies()
}

// KnownOperatorFamily delegates to [plan.KnownOperatorFamily].
func KnownOperatorFamily(family string) bool {
	return plan.KnownOperatorFamily(family)
}

// NormalizeOperators delegates to [plan.NormalizeOperators].
func NormalizeOperators(queryPlan *spannerpb.QueryPlan) []Operator {
	return plan.NormalizeOperators(queryPlan)
}

// NormalizeOperatorEdges delegates to [plan.NormalizeOperatorEdges].
func NormalizeOperatorEdges(queryPlan *spannerpb.QueryPlan) []OperatorEdge {
	return plan.NormalizeOperatorEdges(queryPlan)
}

// ClassificationWarnings delegates to [plan.ClassificationWarnings].
func ClassificationWarnings(operators []Operator) []Diagnostic {
	return plan.ClassificationWarnings(operators)
}

// ObservedOperatorFamilies delegates to [plan.ObservedOperatorFamilies].
func ObservedOperatorFamilies(operators []Operator) []string {
	return plan.ObservedOperatorFamilies(operators)
}

// OperatorTreeDigest delegates to [plan.OperatorTreeDigest].
func OperatorTreeDigest(queryPlan *spannerpb.QueryPlan) string {
	return plan.OperatorTreeDigest(queryPlan)
}

// OperatorFamily delegates to [plan.OperatorFamily].
func OperatorFamily(node *spannerpb.PlanNode) string {
	return plan.OperatorFamily(node)
}

// OperatorMetadataString delegates to [plan.OperatorMetadataString].
func OperatorMetadataString(node *spannerpb.PlanNode, key string) string {
	return plan.OperatorMetadataString(node, key)
}

// NormalizeAccessPaths delegates to [plan.NormalizeAccessPaths].
func NormalizeAccessPaths(queryPlan *spannerpb.QueryPlan, targets []ScanTarget) []AccessPath {
	return plan.NormalizeAccessPaths(queryPlan, targets)
}
