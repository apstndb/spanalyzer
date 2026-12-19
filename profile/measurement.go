package profile

import (
	"crypto/sha256"
	"encoding/hex"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/protobuf/proto"
)

// PlanNodesSHA256 fingerprints the ordered PlanNodes with execution_stats
// removed. It includes node indexes, predicates and metadata. It excludes
// plan-level advice. It detects changes to the observed projection, not SQL
// equivalence. Compare fingerprints produced by the same implementation.
func PlanNodesSHA256(plan *spannerpb.QueryPlan) string {
	if len(plan.GetPlanNodes()) == 0 {
		return ""
	}
	nodes := make([]*spannerpb.PlanNode, len(plan.PlanNodes))
	for i, n := range plan.PlanNodes {
		if n == nil {
			return ""
		}
		nodes[i] = proto.CloneOf(n)
		nodes[i].ExecutionStats = nil
	}
	data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(&spannerpb.QueryPlan{PlanNodes: nodes})
	if err != nil {
		return ""
	}
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// Environment describes one observed measurement window. Nil means unknown.
// The caller supplies machine observations for the full window, including
// warmup and setup overlapping the measurements. Client CPU counts and
// machine-wide free memory do not establish container limits.
type Environment struct {
	OwnedRuntime bool `json:"owned_runtime"`
	PeakFixtures int  `json:"peak_fixtures"`
	// A lease covers the client and server together (or both machines).
	ExclusiveMachine *bool `json:"exclusive_machine"`
	// Number of workloads outside the experiment observed at peak overlap.
	OtherWorkloads *int `json:"other_workloads"`
	// Effective budgets, including limits imposed by parent cgroups.
	CPUQuotaMilli    *int64 `json:"cpu_quota_milli"`
	MemoryLimitBytes *int64 `json:"memory_limit_bytes"`
	// Deltas or maxima within this window. A missing counter is not zero.
	ThrottledUS *int64 `json:"throttled_us"`
	OOMKills    *int64 `json:"oom_kills"`
	// PeakSwapBytes includes pages already swapped out at window start.
	// A positive peak is a signal even if no new pages were swapped out.
	PeakSwapBytes    *int64 `json:"peak_swap_bytes"`
	MemoryHighEvents *int64 `json:"memory_high_events"`
	MemoryMaxEvents  *int64 `json:"memory_max_events"`
	// Optional cgroup PSI "some" total deltas over the same window.
	CPUSomeUS    *int64 `json:"cpu_some_us,omitempty"`
	MemorySomeUS *int64 `json:"memory_some_us,omitempty"`
}

// Assessment reports isolation and pressure separately. Isolation requires
// known budgets and complete core counters. Their values can still show
// pressure on a machine dedicated to a single workload.
type Assessment struct {
	Isolation string   `json:"isolation"`
	Pressure  string   `json:"pressure"`
	Reasons   []string `json:"reasons,omitempty"`
	// Positive counters are evidence of activity, not severity or causality.
	PressureSignals []string `json:"pressure_signals,omitempty"`
}

// Assess classifies the evidence supplied by a runner, without inferring
// performance equivalence or certifying the underlying host. "isolated"
// applies only at the leased machine (VM) boundary. It requires a single
// fixture on an owned runtime, an exclusive lease, continuous workload
// accounting, known CPU and memory budgets and the five core pressure
// counters. Optional CPU and memory stall times can provide extra positive
// evidence. A positive value does not imply a performance regression.
func (e Environment) Assess() Assessment {
	a := Assessment{Isolation: "unknown", Pressure: "unknown"}
	if e.OwnedRuntime && e.PeakFixtures == 1 {
		a.Isolation = "runtime_only"
	}
	if !e.OwnedRuntime {
		a.Reasons = append(a.Reasons, "runtime_not_owned")
	}
	if e.PeakFixtures < 1 {
		a.Reasons = append(a.Reasons, "fixture_activity_unknown")
	}
	if e.PeakFixtures > 1 {
		a.Isolation = "shared"
		a.Reasons = append(a.Reasons, "concurrent_fixtures")
	}
	if e.ExclusiveMachine == nil {
		a.Reasons = append(a.Reasons, "machine_lease_unknown")
	} else if !*e.ExclusiveMachine {
		a.Isolation = "shared"
		a.Reasons = append(a.Reasons, "nonexclusive_machine")
	}
	if e.OtherWorkloads == nil || *e.OtherWorkloads < 0 {
		a.Reasons = append(a.Reasons, "other_workloads_unknown")
	} else if *e.OtherWorkloads > 0 {
		a.Isolation = "shared"
		a.Reasons = append(a.Reasons, "other_workloads_observed")
	}
	if e.CPUQuotaMilli == nil || *e.CPUQuotaMilli <= 0 || e.MemoryLimitBytes == nil || *e.MemoryLimitBytes <= 0 {
		a.Reasons = append(a.Reasons, "resource_budget_unknown")
	}
	complete := true
	for _, counter := range []struct {
		name     string
		value    *int64
		optional bool
	}{
		{"throttled_us", e.ThrottledUS, false},
		{"oom_kills", e.OOMKills, false},
		{"peak_swap_bytes", e.PeakSwapBytes, false},
		{"memory_high_events", e.MemoryHighEvents, false},
		{"memory_max_events", e.MemoryMaxEvents, false},
		{"cpu_some_us", e.CPUSomeUS, true},
		{"memory_some_us", e.MemorySomeUS, true},
	} {
		if counter.value == nil && counter.optional {
			continue
		}
		if counter.value == nil || *counter.value < 0 {
			complete = false
		} else if *counter.value > 0 {
			a.Pressure = "observed"
			a.PressureSignals = append(a.PressureSignals, counter.name)
		}
	}
	if !complete {
		a.Reasons = append(a.Reasons, "pressure_counters_incomplete")
	} else if a.Pressure == "unknown" {
		a.Pressure = "none_observed"
	}
	if len(a.Reasons) == 0 {
		a.Isolation = "isolated"
	}
	return a
}
