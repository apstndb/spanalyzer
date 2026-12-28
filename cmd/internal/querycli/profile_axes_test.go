package querycli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"
)

func TestCompareAxesFlags(t *testing.T) {
	d := t.TempDir()
	file := filepath.Join(d, "add.sql")
	writeTestFile(t, file, "CREATE INDEX ByVal ON T(Val)")
	for _, tc := range []struct {
		args  []string
		valid bool
	}{
		{nil, false},
		{[]string{"--phase-ddl", ":analyze"}, false},
		{[]string{"--compare-analyze", "--phase-ddl", file}, false},
		{[]string{"--phase-ddl", file, "--phase-ddl", file}, false},
		{[]string{"--phase-ddl", file}, true},
	} {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		var f profilePhaseFlags
		f.bind(fs)
		if err := fs.Parse(append([]string{"--compare-axes"}, tc.args...)); err != nil {
			t.Fatal(err)
		}
		plan, err := f.prepare(fs, 1, "pairs", "work")
		if tc.valid {
			if err != nil || !plan.compareAxes || len(plan.steps) != 2 || len(plan.steps[1].statements) != 1 {
				t.Fatalf("%v: %v", tc.args, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "--compare-axes") {
			t.Fatalf("%v: %v", tc.args, err)
		}
	}
	err := runProfileCompare("profile compare", []string{"--compare-axes", "--phase-ddl", file, "--capture", "missing", "--fixture", "missing", "--database", "external"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--database") {
		t.Fatal(err)
	}
}

func TestAxesReplayPreservesAnchorAndBindings(t *testing.T) {
	anchor := time.Now()
	a, b := new(loadedProfile), new(loadedProfile)
	original := &profileBaselineRecording{profiles: [][]*loadedProfile{{a}, {b}}, readTimestamp: &anchor}
	pairs := []preparedProfilePair{
		{profileWorkloadPair: profileWorkloadPair{CaseID: "first", Baseline: "a", BaselineExecution: "ax", Candidate: "b", CandidateExecution: "bx", Bindings: profileBindings{}}},
		{profileWorkloadPair: profileWorkloadPair{CaseID: "second", Baseline: "c", Candidate: "d"}},
	}
	rows, r, err := expandAxesReplay(pairs, original)
	if err != nil || len(rows) != 4 || !r.replaying || r.readTimestamp != &anchor || original.replaying {
		t.Fatalf("invalid expansion: %+v %v", r, err)
	}
	if err := r.start(len(rows)); err != nil {
		t.Fatal(err)
	}
	for i, p := range rows {
		if p.CaseID != pairs[i/2].CaseID || p.Candidate != []string{"a", "b", "c", "d"}[i] || p.CandidateExecution != []string{"ax", "bx", "", ""}[i] || (i < 2 && p.Bindings == nil) {
			t.Fatalf("slot %d: %+v", i, p)
		}
		got, err := r.next(i)
		if err != nil || got != original.profiles[i/2][0] || r.finish(i) != nil {
			t.Fatalf("slot %d wrong anchor", i)
		}
	}
	if pairs[0].Candidate != "b" || pairs[0].CandidateExecution != "bx" {
		t.Fatal("changed source pair")
	}
	for _, bad := range [][][]*loadedProfile{nil, {{a}, {}}, {{a}, {nil}}, {{a}, {a, b}}} {
		if _, _, err := expandAxesReplay(pairs, &profileBaselineRecording{profiles: bad}); err == nil {
			t.Fatal("accepted incomplete recording")
		}
	}
}

func TestAxesReceiptsAndFailureIndex(t *testing.T) {
	m := profileMetrics{OptimizerVersion: structpb.NewStringValue("9")}
	ctrl := profileComparison{Baseline: m, Candidate: m}
	for phase := 0; phase < 2; phase++ {
		for i := 1; i <= 4; i++ {
			p := profilePhase{Number: phase}
			rows := []profileComparison{ctrl, ctrl, ctrl, ctrl}
			if err := p.labelAxes(rows, nil); err != nil {
				t.Fatal(err)
			}
			pair, axis := i, "sql_only"
			if phase == 1 {
				pair = (i + 1) / 2
				axis = []string{"ddl_only", "sql_and_ddl"}[(i-1)%2]
			}
			if got := rows[i-1]; got.InputPair != pair || got.Axis != axis {
				t.Fatalf("phase %d row %d maps to %d %s", phase, i, got.InputPair, got.Axis)
			}
			labels := comparisonOperators("", rows[i-1])
			if len(labels) != 2 || !strings.Contains(labels[1].target, fmt.Sprintf("pair %d %s candidate", pair, axis)) {
				t.Fatalf("axis labels: %+v", labels)
			}
			cause := context.DeadlineExceeded
			err := p.labelAxes(nil, failedProfilePair(i, false, cause))
			p.fail("comparison_failed", err)
			if p.FailedPair != pair || p.FailedAxis != axis || !errors.Is(err, cause) || p.ErrorCode != "DeadlineExceeded" || p.ComparisonReason != "capture_error" {
				t.Fatalf("unexpected failure: %+v", p)
			}
			excerpt := batchOperators("", profileBatchComparison{DDLPhases: &profilePhaseReport{Phases: []profilePhase{p}}})
			want := fmt.Sprintf("pair %d %s", pair, axis)
			if len(excerpt) != 1 || !strings.HasSuffix(excerpt[0].target, want) || !strings.Contains(excerpt[0].status, "capture_error") {
				t.Fatalf("missing failing pair or axis %q in %+v", want, excerpt)
			}
		}
	}
	for _, tc := range []struct {
		metric profileMetrics
		reason string
	}{
		{profileMetrics{}, "optimizer_mismatch"},
		{profileMetrics{OptimizerVersion: structpb.NewNumberValue(4)}, "optimizer_mismatch"},
		{profileMetrics{OptimizerVersion: structpb.NewNumberValue(9), ServerStatisticsPartial: true}, "partial_statistics"},
	} {
		p := profilePhase{Number: 1}
		rows := []profileComparison{ctrl, ctrl, ctrl, ctrl}
		rows[3].Candidate = tc.metric
		err := p.labelAxes(rows, nil)
		if err == nil {
			t.Fatalf("accepted %s", tc.reason)
		}
		p.fail("comparison_failed", err)
		if p.FailedPair != 2 || p.FailedAxis != "sql_and_ddl" || p.ComparisonReason != tc.reason {
			t.Fatalf("unexpected failure: %+v", p)
		}
	}
}
