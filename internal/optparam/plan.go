package optparam

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"

	"github.com/apstndb/spanalyzer/internal/workload"
)

// PlanQueryVariant is the per-variant plan-contract entry. It is shaped to be
// emitted into QueryCodegenPlanQuery.Variants so downstream tools (e.g.
// spanner-query-plan-shape) can produce one execution plan per SQL variant.
type PlanQueryVariant = workload.Variant

// BuildPlanVariants turns a VerifyResult into plan-contract entries. It does
// not interpret the row type; that is shared across every variant and lives
// at the parent QueryCodegenPlanQuery level.
func BuildPlanVariants(result *VerifyResult) []PlanQueryVariant {
	if result == nil {
		return nil
	}
	out := make([]PlanQueryVariant, 0, len(result.Variants))
	for _, v := range result.Variants {
		var choices map[string]string
		if len(v.ChoiceAssignments) > 0 {
			choices = maps.Clone(v.ChoiceAssignments)
		}
		out = append(out, PlanQueryVariant{
			ChoiceAssignments: choices,
			Label:             v.Key(),
			SQL:               v.SQL,
			SQLSHA256:         sha256Hex(v.SQL),
			PresentParams:     append([]string(nil), v.PresentParams...),
			AbsentParams:      append([]string(nil), v.AbsentParams...),
		})
	}
	return out
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// FormatPlanVariants renders a human-readable summary of the plan-contract
// entries; useful for test output and for confirming what lands in the plan
// contract.
func FormatPlanVariants(entries []PlanQueryVariant) string {
	var s string
	for i, e := range entries {
		digest := e.SQLSHA256
		if len(digest) > 12 {
			digest = digest[:12]
		}
		s += fmt.Sprintf("variant[%d] %s (sha256=%s)\n  present=%v\n  absent=%v\n  sql=%q\n",
			i, e.Label, digest, e.PresentParams, e.AbsentParams, e.SQL)
	}
	return s
}
