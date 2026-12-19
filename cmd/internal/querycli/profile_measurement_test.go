package querycli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/apstndb/spanalyzer/profile"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestProfileMeasurementFlags(t *testing.T) {
	for _, tc := range []struct{ args, substr string }{
		{"--fixture-jobs 2", "requires --fixture"},
		{"--fixture-jobs 0 --fixture a", "between 1 and 8"},
		{"--fixture-jobs 9 --fixture a", "between 1 and 8"},
		{"--fixture-jobs 2 --fixture a", "requires repeated"},
		{"--fixture a --fixture b --fixture-jobs 2 --measurement-purpose performance", "performance requires"},
		{"--candidate-ddl a --candidate-ddl b --fixture c --measurement-purpose performance", "performance requires"},
		{"--measurement-purpose isolated --fixture c", "must be correctness"},
		{"--fixture c --fixture-timeout -1s", "nonnegative"},
		{"--measurement-purpose work --baseline a --candidate b", "requires a live capture"},
		{"--measurement-out scratch --batch b", "requires a live capture"},
	} {
		t.Run(tc.args, func(t *testing.T) {
			var out bytes.Buffer
			err := runProfileCompare("profile compare", strings.Fields(tc.args), &out, &out)
			if err == nil || !strings.Contains(err.Error(), tc.substr) {
				t.Fatalf("%v, want %q", err, tc.substr)
			}
		})
	}
}

func TestProfileFixtureParallelOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newProfileMeasurement(measurementFlags{jobs: 2, purpose: "work"}, 4)
		var mu sync.Mutex
		var finished []int
		runs := make([]profileFixtureRun, 4)
		for i := range runs {
			runs[i] = profileFixtureRun{digest: fmt.Sprint(i), run: func(ctx context.Context, _ planReportRuntimeSelection, trial *profileFixtureTrial) (any, error) {
				if trial.Ordinal != i+1 {
					return nil, errors.New("fixture observation leaked")
				}
				if i == 0 {
					time.Sleep(4 * time.Second)
				} else {
					time.Sleep(time.Second)
				}
				mu.Lock()
				finished = append(finished, i)
				mu.Unlock()
				return i, ctx.Err()
			}}
		}
		entries, err := m.runFixtures(t.Context(), planReportRuntimeSelection{}, runs)
		if err != nil || len(entries) != 4 || m.Environment.PeakFixtures != 2 || !slices.Equal(finished, []int{1, 2, 3, 0}) {
			t.Fatalf("results %+v, peak %d, order %v, %v", entries, m.Environment.PeakFixtures, finished, err)
		}
		for i, e := range entries {
			r := m.Fixtures[i]
			if e.Report != i || e.Ordinal != i+1 || e.FixtureSHA256 != fmt.Sprint(i) || r.Status != "completed" || r.WallUS == nil || r.StartUS == nil {
				t.Errorf("entry %+v receipt %+v", e, r)
			}
		}
	})
}

func TestProfileFixtureParallelFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newProfileMeasurement(measurementFlags{jobs: 2, purpose: "work"}, 3)
		defer func() {
			if m.Environment.PeakFixtures != 2 {
				t.Error("did not overlap")
			}
		}()
		cleaned := false
		started := make(chan struct{})
		result, err := m.capture("", func() (any, error) {
			return m.runFixtures(t.Context(), planReportRuntimeSelection{}, []profileFixtureRun{
				{run: func(ctx context.Context, _ planReportRuntimeSelection, _ *profileFixtureTrial) (any, error) {
					close(started)
					<-ctx.Done()
					time.Sleep(time.Second)
					cleaned = true
					return nil, ctx.Err()
				}},
				{run: func(context.Context, planReportRuntimeSelection, *profileFixtureTrial) (any, error) {
					<-started
					return nil, errors.New("seed check failed")
				}},
				{run: func(context.Context, planReportRuntimeSelection, *profileFixtureTrial) (any, error) {
					return nil, errors.New("queued work started")
				}},
			})
		})
		if result != nil || err == nil || !strings.Contains(err.Error(), "fixture 2: seed check failed") || !cleaned || m.Status != "failed" || m.TimingUse != "incomplete" {
			t.Fatalf("%v %v cleaned=%v measurement=%+v", result, err, cleaned, m)
		}
		for i, want := range []string{"cancelled", "failed", "skipped"} {
			if m.Fixtures[i].Status != want {
				t.Fatalf("%+v", m.Fixtures)
			}
		}
	})
}

func TestProfileRejectsUnrecognizedReportBeforeRecordingSuccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	m := newProfileMeasurement(measurementFlags{purpose: "work"}, 0)
	result, err := m.capture(path, func() (any, error) { return struct{}{}, nil })
	if err == nil || result != nil {
		t.Fatalf("unexpected result %v, error %v", result, err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var recorded profileMeasurement
	if err := json.Unmarshal(b, &recorded); err != nil {
		t.Fatal(err)
	}
	if recorded.Status != "failed" || recorded.TimingUse != "incomplete" {
		t.Fatalf("unexpected measurement: %s", b)
	}
}

func TestProfileFixtureTimeoutAndReceipt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "status.json")
	var starts, closes int
	deps := fakeFixtureMatrixDeps(t, &starts, &closes, nil)
	m := newProfileMeasurement(measurementFlags{jobs: 1, timeout: 5 * time.Millisecond, purpose: "work"}, 2)
	deps.measurement = m
	result, err := m.capture(path, func() (any, error) {
		return captureProfileFixtureMatrix(t.Context(), deps, "", []string{"private1", "private2"}, func(f string) (profileFixtureRun, error) {
			return profileFixtureRun{digest: planReportDigest(f), run: func(ctx context.Context, _ planReportRuntimeSelection, _ *profileFixtureTrial) (any, error) {
				<-ctx.Done()
				return nil, fmt.Errorf("sensitive: %w", ctx.Err())
			}}, nil
		})
	})
	if result != nil || !errors.Is(err, context.DeadlineExceeded) || starts != 1 || closes != 1 || m.Status != "timeout" {
		t.Fatalf("result %v starts=%d closes=%d status=%s error=%v", result, starts, closes, m.Status, err)
	}
	data, err := os.ReadFile(path)
	var got profileMeasurement
	if err != nil || json.Unmarshal(data, &got) != nil || got.Status != "timeout" || got.Fixtures[0].Status != "timeout" || got.Fixtures[1].Status != "skipped" || got.Fixtures[1].StartUS != nil || bytes.Contains(data, []byte("private")) || bytes.Contains(data, []byte("sensitive")) {
		t.Fatalf("receipt: %s, error: %v", data, err)
	}
	_, err = m.capture(path, func() (any, error) { t.Fatal("ran with an existing output"); return nil, nil })
	if !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
}

func TestProfilePlanVariants(t *testing.T) {
	samples := []profileSample{
		{Baseline: profileMetrics{PlanNodesSHA256: "a", QueryPlanCached: structpb.NewBoolValue(true)}},
		{Baseline: profileMetrics{PlanNodesSHA256: "b", QueryMetrics: profile.QueryMetrics{RuntimeCached: structpb.NewStringValue("false")}}},
		{Baseline: profileMetrics{PlanNodesSHA256: "a"}},
		{},
	}
	s := summarizeProfileSamples(samples)
	b := s.Baseline
	if b.PlanNodeVariants.Counts["a"] != 2 || b.PlanNodeVariants.Counts["b"] != 1 || b.PlanNodeVariants.Missing != 1 || b.QueryPlanCached.True != 1 || b.QueryPlanCached.Missing != 3 || b.QueryMetrics.RuntimeCached.False != 1 || s.Candidate.PlanNodeVariants != nil {
		t.Fatalf("%+v", s)
	}
}

// The single-fixture tests exercise the same runtime lifecycle as the CLI.
func captureSeededProfiles(ctx context.Context, opts profileSeededOptions, deps profileSeededDeps) (profileBatchComparison, error) {
	r, err := captureProfileFixtureMatrix(ctx, deps, opts.RuntimeTargets, []string{opts.FixturePath}, prepareSeededFixtureRun(opts, deps))
	if err != nil {
		return profileBatchComparison{}, err
	}
	return r.(profileBatchComparison), nil
}

func captureSchemaPairProfiles(ctx context.Context, opts profileSchemaPairOptions, deps profileSeededDeps) (profileBatchComparison, error) {
	r, err := captureSchemaProfileComparisons(ctx, opts, []string{opts.CandidateDDL}, deps)
	if err != nil {
		return profileBatchComparison{}, err
	}
	return r.(profileBatchComparison), nil
}

func captureSchemaProfileComparisons(ctx context.Context, opts profileSchemaPairOptions, candidates []string, deps profileSeededDeps) (any, error) {
	return captureProfileFixtureMatrix(ctx, deps, opts.RuntimeTargets, []string{opts.FixturePath}, prepareSchemaFixtureRun(opts, candidates, deps))
}

func TestProfileUnderLoadTimings(t *testing.T) {
	fresh := &profileSampleSummary{TimingOverlap: profileTimingOverlap{ElapsedTimeMS: new(true), CPUTimeMS: new(false)}}
	replay := &profileSampleSummary{TimingOverlapOmitted: "reused_baseline"}
	omitLoadedTiming(profileBatchComparison{Comparisons: []profileComparison{{SampleSummary: fresh}, {SampleSummary: replay}, {}}})
	if fresh.TimingOverlapOmitted != "concurrent_fixtures" || fresh.TimingOverlap != (profileTimingOverlap{}) || replay.TimingOverlapOmitted != "reused_baseline" {
		t.Fatalf("fresh=%+v replay=%+v", fresh, replay)
	}
}
