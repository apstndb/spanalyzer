package profile_test

import (
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/profile"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestPlanNodesSHA256(t *testing.T) {
	if profile.PlanNodesSHA256(nil) != "" || profile.PlanNodesSHA256(&spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{nil}}) != "" {
		t.Fatal("no nodes")
	}
	n := &spannerpb.PlanNode{DisplayName: "Parameter", Index: 12}
	plan := &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{n}}
	first := profile.PlanNodesSHA256(plan)
	n.ExecutionStats = &structpb.Struct{Fields: map[string]*structpb.Value{"rows": structpb.NewNumberValue(2)}}
	if first == "" || profile.PlanNodesSHA256(plan) != first || n.ExecutionStats == nil {
		t.Fatal("stats changed digest or input was modified")
	}
	n.DisplayName = "Constant"
	if profile.PlanNodesSHA256(plan) == first {
		t.Fatal("scalar change lost")
	}
}

func TestPartialPressureSignals(t *testing.T) {
	e := profile.Environment{OwnedRuntime: true, PeakFixtures: 1, MemorySomeUS: new(int64(211)), ThrottledUS: new(int64(0))}
	got := e.Assess()
	if got.Pressure != "observed" || len(got.PressureSignals) != 1 || got.PressureSignals[0] != "memory_some_us" || got.Isolation != "runtime_only" {
		t.Fatal(got)
	}
}

func TestAssessEnvironment(t *testing.T) {
	e := profile.Environment{OwnedRuntime: true, PeakFixtures: 1, ExclusiveMachine: new(true), OtherWorkloads: new(0), CPUQuotaMilli: new(int64(4000)), MemoryLimitBytes: new(int64(4 << 30)), ThrottledUS: new(int64(0)), OOMKills: new(int64(0)), PeakSwapBytes: new(int64(0)), MemoryHighEvents: new(int64(0)), MemoryMaxEvents: new(int64(0))}
	for _, tc := range []struct {
		name, scope, pressure string
		change                func(*profile.Environment)
	}{
		{"all observed", "isolated", "none_observed", func(*profile.Environment) {}},
		{"pressure", "isolated", "observed", func(x *profile.Environment) { x.ThrottledUS = new(int64(8)) }},
		{"negative stall counter", "runtime_only", "unknown", func(x *profile.Environment) { x.MemorySomeUS = new(int64(-8)) }},
		{"cpu stalls", "isolated", "observed", func(x *profile.Environment) { x.CPUSomeUS = new(int64(1)) }},
		{"unknown budget", "runtime_only", "none_observed", func(x *profile.Environment) { x.CPUQuotaMilli = nil }},
		{"no host coverage", "runtime_only", "none_observed", func(x *profile.Environment) { x.OtherWorkloads = nil }},
		{"no swap data", "runtime_only", "unknown", func(x *profile.Environment) { x.PeakSwapBytes = nil }},
		{"limit hit", "isolated", "observed", func(x *profile.Environment) { x.MemoryMaxEvents = new(int64(2)) }},
		{"missing high events", "runtime_only", "unknown", func(x *profile.Environment) { x.MemoryHighEvents = nil }},
		{"partial positive", "runtime_only", "observed", func(x *profile.Environment) { x.PeakSwapBytes = nil; x.OOMKills = new(int64(1)) }},
		{"parallel", "shared", "none_observed", func(x *profile.Environment) { x.PeakFixtures = 2 }},
		{"not dedicated", "shared", "none_observed", func(x *profile.Environment) { x.ExclusiveMachine = new(false) }},
		{"stray load", "shared", "none_observed", func(x *profile.Environment) { x.OtherWorkloads = new(1) }},
		{"unknown", "unknown", "unknown", func(x *profile.Environment) { *x = profile.Environment{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := e
			tc.change(&x)
			a := x.Assess()
			if a.Isolation != tc.scope || a.Pressure != tc.pressure || (len(a.Reasons) == 0) != (tc.scope == "isolated") {
				t.Fatalf("%+v", a)
			}
		})
	}
}
