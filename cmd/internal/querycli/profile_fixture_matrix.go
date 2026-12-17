package querycli

import (
	"context"
	"errors"
	"fmt"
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
	Version string `json:"version"`
	Mode    string `json:"mode"`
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
	run    func(context.Context, planReportRuntimeSelection) (any, error)
}

// captureProfileFixtureMatrix prepares every fixture before it starts the
// runtime, then runs them in order on that one runtime. Any failure, including
// a cleanup failure, returns no report.
func captureProfileFixtureMatrix(ctx context.Context, deps profileSeededDeps, runtimeTargets string, fixtures []string, prepare func(fixture string) (profileFixtureRun, error)) (result any, err error) {
	if err := checkNoEmulatorHost(); err != nil {
		return nil, err
	}
	runs := make([]profileFixtureRun, len(fixtures))
	for i, fixture := range fixtures {
		if runs[i], err = prepare(fixture); err != nil {
			return nil, fmt.Errorf("fixture %d: %w", i+1, err)
		}
	}
	selected, err := startOwnedProfileRuntime(deps, runtimeTargets)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := closePlanReportRuntime(selected.Runtime); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close Omni runtime: %w", closeErr))
		}
		if err != nil {
			result = nil
		}
	}()
	identity := selected.Identity
	report := profileFixtureMatrixReport{Version: "v1alpha1", Mode: profileFixtureMatrixMode, Runtime: &identity, RuntimeStarts: 1,
		ComparisonBoundary: profileFixtureMatrixBoundary, Fixtures: make([]profileFixtureMatrixEntry, 0, len(runs))}
	for i, run := range runs {
		captured, err := run.run(ctx, selected)
		if err != nil {
			return nil, fmt.Errorf("fixture %d: %w", i+1, err)
		}
		report.Fixtures = append(report.Fixtures, profileFixtureMatrixEntry{Ordinal: i + 1, FixtureSHA256: run.digest, Report: captured})
	}
	return report, nil
}

// prepareSeededFixtureRun prepares one fixture of a same-schema capture.
func prepareSeededFixtureRun(opts profileSeededOptions, deps profileSeededDeps) func(string) (profileFixtureRun, error) {
	return func(fixture string) (profileFixtureRun, error) {
		opts.FixturePath = fixture
		prepared, err := prepareSeededProfiles(opts)
		if err != nil {
			return profileFixtureRun{}, err
		}
		return profileFixtureRun{digest: prepared.fixture.digest, run: func(ctx context.Context, selected planReportRuntimeSelection) (any, error) {
			report, err := runSeededProfiles(ctx, prepared, deps, selected)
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
		return profileFixtureRun{digest: pairs[0].fixture.digest, run: func(ctx context.Context, selected planReportRuntimeSelection) (any, error) {
			return runSchemaProfileComparisons(ctx, pairs, deps, selected, false)
		}}, nil
	}
}
