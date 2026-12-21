package querycli

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const profileFixtureMatrixMode = "fixture_matrix"

// profileFixtureMatrixBoundary states what a fixture matrix lets a reader
// compare: each fixture is its own data set.
const profileFixtureMatrixBoundary = "Each fixture runs the workload in its own freshly seeded databases. " +
	"Result equivalence is checked within each fixture. " +
	"Read scan counts across fixtures in the context of their different data sets and interpret timings using each report's capture schedule."

// profileFixtureMatrixReport is the output of a repeated --fixture: one
// report per fixture, in flag order, all captured on one owned runtime.
type profileFixtureMatrixReport struct {
	Extraction  *extractionEvidence `json:"extraction,omitempty"`
	Measurement *profileMeasurement `json:"measurement,omitempty"`
	Version     string              `json:"version"`
	Mode        string              `json:"mode"`
	// Runtime identifies the one owned runtime every fixture ran on;
	// RuntimeStarts is always 1.
	Runtime            *planReportBackendIdentity  `json:"runtime"`
	RuntimeStarts      int                         `json:"runtime_starts"`
	ComparisonBoundary string                      `json:"comparison_boundary"`
	Fixtures           []profileFixtureMatrixEntry `json:"fixtures"`
}

// profileFixtureMatrixEntry is one fixture's ordinary report. Ordinal is the
// fixture's one-based position in --fixture order; the file path is never
// reported. Report keeps the single-fixture shape: a capture or schema_pair
// comparison, or a schema_matrix.
type profileFixtureMatrixEntry struct {
	Ordinal       int    `json:"ordinal"`
	FixtureSHA256 string `json:"fixture_sha256"`
	Report        any    `json:"report"`
}

// profileFixtureRun is one fixture whose local inputs are prepared. run
// captures it on the shared runtime; it opens fresh databases and drops them
// before it returns, so baseline reuse and probe caching stay inside it.
type profileFixtureRun struct {
	digest string
	run    func(context.Context, planReportRuntimeSelection, *profileFixtureTrial) (any, error)
}

// All fixture inputs are checked before boot. Workers own separate databases,
// observations and result slots. Only the runtime is shared. Never overlap
// rounds, candidates or rollback probes within a fixture.
func captureProfileFixtureMatrix(ctx context.Context, deps profileSeededDeps, runtimeTargets string, fixtures []string, prepare func(string) (profileFixtureRun, error)) (result any, err error) {
	if err := checkNoEmulatorHost(); err != nil {
		return nil, err
	}
	m := deps.measurement
	if m == nil {
		m = newProfileMeasurement(measurementFlags{jobs: 1, purpose: "work"}, len(fixtures))
	}
	runs := make([]profileFixtureRun, len(fixtures))
	for i, f := range fixtures {
		if runs[i], err = prepare(f); err != nil {
			m.Fixtures[i].Status = "preflight_failed"
			return nil, fmt.Errorf("fixture %d: %w", i+1, err)
		}
		m.Fixtures[i].SHA256 = runs[i].digest
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	selected, err := startOwnedProfileRuntime(deps, runtimeTargets)
	if err != nil {
		return nil, err
	}
	defer func() {
		t := time.Now()
		closeErr := closePlanReportRuntime(selected.Runtime)
		m.RuntimeCloseUS = new(time.Since(t).Microseconds())
		m.RuntimeClosed = new(closeErr == nil)
		if closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close Omni runtime: %w", closeErr))
		}
		if err != nil {
			result = nil
		}
	}()
	if err = m.startOmni(ctx, selected.Runtime); err != nil {
		return nil, fmt.Errorf("start Omni: %w", err)
	}
	entries, err := m.runFixtures(ctx, selected, runs)
	if err != nil {
		return nil, err
	}
	if len(entries) == 1 {
		return entries[0].Report, nil
	}
	if m.Environment.PeakFixtures > 1 {
		for _, entry := range entries {
			switch r := entry.Report.(type) {
			case profileBatchComparison:
				omitLoadedTiming(r)
			case profileSchemaMatrixReport:
				for _, candidate := range r.Candidates {
					omitLoadedTiming(candidate)
				}
			}
		}
	}
	matrix := profileFixtureMatrixReport{Version: "v1alpha1", Mode: profileFixtureMatrixMode, Runtime: &selected.Identity, RuntimeStarts: 1, ComparisonBoundary: profileFixtureMatrixBoundary, Fixtures: entries}
	matrix.collectExtraction()
	return matrix, nil
}

// Nested schema matrices already own their shared manifest. Wait for all
// fixtures before moving it to the outermost envelope.
func (m *profileFixtureMatrixReport) collectExtraction() {
	var shared *extractionEvidence
	for _, f := range m.Fixtures {
		var current *extractionEvidence
		switch r := f.Report.(type) {
		case profileBatchComparison:
			current = r.Extraction
		case profileSchemaMatrixReport:
			current = r.Extraction
		}
		if current == nil || (shared != nil && current != shared) {
			return
		}
		shared = current
	}
	m.Extraction = shared
	for i, f := range m.Fixtures {
		switch r := f.Report.(type) {
		case profileBatchComparison:
			r.Extraction = nil
			m.Fixtures[i].Report = r
		case profileSchemaMatrixReport:
			r.Extraction = nil
			m.Fixtures[i].Report = r
		}
	}
}

func (m *profileMeasurement) runFixtures(parent context.Context, selected planReportRuntimeSelection, runs []profileFixtureRun) ([]profileFixtureMatrixEntry, error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	entries := make([]profileFixtureMatrixEntry, len(runs))
	failures := make([]error, len(runs))
	var mu sync.Mutex
	var next, active int
	worker := func() {
		for {
			mu.Lock()
			if next == len(runs) || ctx.Err() != nil {
				mu.Unlock()
				return
			}
			i := next
			next++
			active++
			m.Environment.PeakFixtures = max(active, m.Environment.PeakFixtures)
			mu.Unlock()

			trial := &m.Fixtures[i]
			work := ctx
			var stop context.CancelFunc
			if m.timeout > 0 {
				work, stop = context.WithTimeout(ctx, m.timeout)
			}
			t := time.Now()
			trial.StartUS = new(t.Sub(m.start).Microseconds())
			captured, err := runs[i].run(work, selected, trial)
			trial.WallUS = new(time.Since(t).Microseconds())
			if err == nil {
				err = work.Err()
			}
			if stop != nil {
				stop()
			}
			trial.Status = runStatus(err)
			mu.Lock()
			active--
			if err != nil {
				failures[i] = fmt.Errorf("fixture %d: %w", i+1, err)
				cancel()
			} else {
				entries[i] = profileFixtureMatrixEntry{Ordinal: i + 1, FixtureSHA256: runs[i].digest, Report: captured}
			}
			mu.Unlock()
		}
	}
	var wg sync.WaitGroup
	for i := 1; i < min(m.Jobs, len(runs)); i++ {
		wg.Go(worker)
	}
	worker()
	wg.Wait()
	if err := errors.Join(failures...); err != nil {
		return nil, err
	}
	return entries, parent.Err()
}

// prepareSeededFixtureRun prepares one fixture of a same-schema capture.
func prepareSeededFixtureRun(opts profileSeededOptions, deps profileSeededDeps) func(string) (profileFixtureRun, error) {
	return func(fixture string) (profileFixtureRun, error) {
		opts.FixturePath = fixture
		prepared, err := prepareSeededProfiles(opts)
		if err != nil {
			return profileFixtureRun{}, err
		}
		return profileFixtureRun{digest: prepared.fixture.digest, run: func(ctx context.Context, selected planReportRuntimeSelection, trial *profileFixtureTrial) (any, error) {
			local := deps
			local.trial = trial
			report, err := runSeededProfiles(ctx, prepared, local, selected)
			if err != nil {
				return nil, err
			}
			return report, nil
		}}, nil
	}
}

// prepareSchemaFixtureRun prepares one fixture of a schema pair or matrix.
func prepareSchemaFixtureRun(opts profileSchemaPairOptions, candidates []string, deps profileSeededDeps) func(string) (profileFixtureRun, error) {
	return func(fixture string) (profileFixtureRun, error) {
		opts.FixturePath = fixture
		pairs, err := prepareSchemaProfileComparisons(opts, candidates)
		if err != nil {
			return profileFixtureRun{}, err
		}
		return profileFixtureRun{digest: pairs[0].fixture.digest, run: func(ctx context.Context, selected planReportRuntimeSelection, trial *profileFixtureTrial) (any, error) {
			local := deps
			local.trial = trial
			return runSchemaProfileComparisons(ctx, pairs, local, selected, !trial.nested)
		}}, nil
	}
}

// Elapsed and CPU ranges are still descriptive under concurrent fixture load.
// Do not compare them as paired isolated samples. Keep replay provenance.
func omitLoadedTiming(batch profileBatchComparison) {
	for _, c := range batch.Comparisons {
		if s := c.SampleSummary; s != nil && s.TimingOverlapOmitted == "" {
			s.TimingOverlap = profileTimingOverlap{}
			s.TimingOverlapOmitted = "concurrent_fixtures"
		}
	}
}
