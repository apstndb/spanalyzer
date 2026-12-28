package querycli

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"google.golang.org/grpc/status"
)

func (versions optimizerVersions) preflight(pairs []preparedProfilePair, r profileOptimizerRequest) error {
	if versions == nil {
		return r.checkHints(pairs)
	}
	analyze := r.StatisticsPackageSource == profileOptimizerSourceFixtureAnalyze
	for i, pair := range pairs {
		if pair.dml != "" {
			return errors.New("--optimizer-versions requires read-only PROFILE pairs")
		}
		for _, sql := range []string{profileExecutedSQL(pair.Baseline, pair.BaselineExecution), profileExecutedSQL(pair.Candidate, pair.CandidateExecution)} {
			if reason := matrixHintError(sql, r.StatisticsPackage, analyze); reason != "" {
				return fmt.Errorf("--optimizer-versions: PROFILE pair %d cannot use the requested optimizer options (%s)", i+1, reason)
			}
		}
	}
	return nil
}

func executeSingleProfileTarget(ctx context.Context, target profileCaptureTarget, pairs []preparedProfilePair, schedule *profileSchedule, tree bool, versions optimizerVersions, rewrites *profileRewrites) (profileBatchComparison, error) {
	if rewrites != nil {
		return rewrites.run(ctx, target, tree)
	}
	if versions == nil {
		return executeProfileWorkload(ctx, [2]profileCaptureTarget{target, target}, pairs, schedule, tree)
	}
	return captureVersionMatrix(ctx, target, pairs, versions, profileMatrixRun{tree: tree})
}

// Use a single snapshot across all pairs and requested versions. In axes
// mode the caller opens one such snapshot per phase on the same database.
func captureVersionMatrix(ctx context.Context, target profileCaptureTarget, pairs []preparedProfilePair, versions optimizerVersions, run profileMatrixRun) (profileBatchComparison, error) {
	tx := target.client.ReadOnlyTransaction()
	defer tx.Close()
	m := newOptimizerMatrix(versions)
	pkg := cmp.Or(target.statisticsPackage, target.optimizer.request.StatisticsPackage)
	for i, pair := range pairs {
		err := m.capturePair(ctx, i+1, pair, pkg, func(sql, execution string, options *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error) {
			p, err := captureReadProfile(ctx, tx, pair, sql, execution, options)
			if err != nil {
				return nil, err
			}
			p.Capture.FixtureSHA256 = target.fixtureDigest
			p.scanTargets = target.scanTargets
			return p, nil
		}, target.optimizer, run)
		if err != nil {
			return profileBatchComparison{}, err
		}
	}
	report := profileBatchComparison{Version: "v1alpha1", Mode: optimizerMatrixMode, OptimizerMatrix: m, Comparisons: []profileComparison{}}
	if ts, err := tx.Timestamp(); err == nil {
		report.ReadTimestamp = &ts
	}
	return report, nil
}

type versionCapture func(string, string, *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error)

// Capture both sides in execution order but always emit baseline first.
// The first measured round anchors samples, and the first requested
// version anchors each side independently across the version list.
func (m *optimizerMatrix) capturePair(ctx context.Context, number int, pair preparedProfilePair, pkg string, capture versionCapture, observer *profileOptimizerObserver, run profileMatrixRun) error {
	m.RowPolicy = pair.rowPolicy
	var first [2]*loadedProfile
	for i, v := range m.Versions {
		rows, profiles, err := run.measure(ctx, number, pair, pkg, v, capture, observer)
		if err != nil {
			return err
		}
		for side, p := range profiles {
			row := &rows[side]
			if p != nil && run.axes != nil {
				run.axes.check(row, p)
			}
			if row.Status == "ok" {
				if i == 0 {
					first[side] = p
				} else if first[side] != nil {
					row.VersusFirst = compareMatrixResults(first[side], p)
				}
				if side == 1 && profiles[0] != nil {
					row.VersusBaseline = compareMatrixResults(profiles[0], p)
				}
				for _, check := range row.checks() {
					if check != nil && check.Reason != "" {
						row.Status = "result_mismatch"
					}
				}
			}
			m.add(*row)
		}
	}
	return nil
}

type profileMatrixRun struct {
	axes     *profileMatrixAxes
	schedule *profileSchedule
	tree     bool
}

type profileMatrixSample struct {
	Round   int            `json:"round"`
	First   string         `json:"first,omitempty"`
	Metrics profileMetrics `json:"metrics"`
}

type matrixStatement struct{ label, sql, execution string }

// An incomplete side has no sample distribution. Keep a bounded diagnostic
// for that side and continue collecting independent cells. A later success
// must never replace a missing first round or first-version reference.
func (run profileMatrixRun) measure(ctx context.Context, number int, pair preparedProfilePair, pkg, version string, capture versionCapture, observer *profileOptimizerObserver) ([2]optimizerMatrixRow, [2]*loadedProfile, error) {
	statements := [2]matrixStatement{
		{"baseline", pair.Baseline, pair.BaselineExecution},
		{"candidate", pair.Candidate, pair.CandidateExecution},
	}
	var requests [2]optimizerMatrixRow
	var refs [2]*loadedProfile
	for i, s := range statements {
		requests[i] = optimizerMatrixRow{
			Axis: run.axes.axis(i), Target: pair.CaseID, Variant: pair.variant,
			PairNumber: number, Side: s.label, Requested: version, Package: pkg,
			Status: "ok", SQLSHA256: planReportDigest(s.sql), Schedule: run.schedule,
		}
		if s.execution != "" {
			requests[i].ExecutionSQLSHA256 = planReportDigest(s.execution)
		}
	}
	rows := requests
	warmup, repeat := 0, 1
	if run.schedule != nil {
		warmup, repeat = run.schedule.Warmup, run.schedule.Repeat
	}
	var samples []profileSample
	for round := -warmup; round < repeat; round++ {
		first := 0
		if round > 0 {
			first = round % 2
		}
		var current [2]*loadedProfile
		sample := profileSample{Round: round + 1}
		// An earlier failure can leave just one side to capture. Record
		// execution order only when we actually attempted both statements.
		if rows[0].Status == "ok" && rows[1].Status == "ok" {
			sample.First = statements[first].label
		}
		for _, i := range [2]int{first, 1 - first} {
			if err := ctx.Err(); err != nil {
				return rows, refs, err
			}
			if rows[i].Status != "ok" {
				continue
			}
			// Start from the request identity. Discard earlier observations on
			// failure rather than attaching them to a different failed RPC.
			row := requests[i]
			p := run.readCell(&row, statements[i], round, refs[i], pair.rowPolicy, capture, observer)
			if err := ctx.Err(); err != nil {
				return rows, refs, err
			}
			if row.Status != "ok" {
				rows[i], refs[i] = row, nil
				continue
			}
			current[i] = p
			if round < 0 {
				continue
			}
			if round == 0 {
				rows[i], refs[i] = row, p
			}
			if run.schedule != nil {
				metrics := p.metrics()
				metrics.RenderedTree = row.RenderedTree
				if i == 0 {
					sample.Baseline = metrics
				} else {
					sample.Candidate = metrics
				}
				rows[i].Samples = append(rows[i].Samples, profileMatrixSample{Round: round + 1, First: sample.First, Metrics: metrics})
			}
		}
		if round < 0 && current[0] != nil && current[1] != nil {
			if check := compareMatrixResults(current[0], current[1]); check.Reason != "" {
				rows[1].Status, rows[1].ErrorCode = "comparison_error", check.Reason
			}
		}
		if round >= 0 && run.schedule != nil {
			samples = append(samples, sample)
		}
	}
	if len(samples) > 0 {
		summary := summarizeProfileSamples(samples)
		if refs[0] != nil {
			rows[0].Summary = &summary.Baseline
		}
		if refs[1] != nil {
			rows[1].Summary = &summary.Candidate
		}
	}
	return rows, refs, nil
}

// Validate even unreported warmups. Only the measured phase-zero baseline
// enters the cross-schema anchors, after every repetition has succeeded.
func (run profileMatrixRun) readCell(row *optimizerMatrixRow, stmt matrixStatement, round int, reference *loadedProfile, policy *profileRowPolicy, capture versionCapture, observer *profileOptimizerObserver) *loadedProfile {
	p, err := capture(stmt.sql, stmt.execution, &spannerpb.ExecuteSqlRequest_QueryOptions{OptimizerVersion: row.Requested, OptimizerStatisticsPackage: row.Package})
	if err != nil {
		row.Status, row.ErrorCode = "capture_error", "profile_unavailable"
		if rpc, ok := status.FromError(err); ok {
			row.ErrorCode = rpc.Code().String()
		}
		return nil
	}
	row.observeProfile(p)
	if err := observer.observeOn(p, row.Package); err != nil {
		row.Status = "statistics_package_mismatch"
		return nil
	}
	p, err = policy.project(p)
	if err != nil {
		row.Status, row.ErrorCode = "comparison_error", rowPolicyCode(err)
		return nil
	}
	if run.axes != nil && !row.validAxisCapture() {
		return nil
	}
	if round > 0 {
		if check := compareMatrixResults(reference, p); check.Reason != "" {
			row.Status, row.ErrorCode = "comparison_error", check.Reason
			return nil
		}
	}
	if run.tree && round >= 0 {
		row.RenderedTree, err = renderProfileTree(p.Result.GetStats())
		if err != nil {
			row.Status, row.ErrorCode = "render_error", "tree_unavailable"
			return nil
		}
	}
	return p
}

func compareMatrixResults(a, b *loadedProfile) *optimizerResultCheck {
	if err := compatibleRowPolicy(a, b); err != nil {
		return &optimizerResultCheck{Reason: err.reason}
	}
	evidence, err := profilecheck.Compare(a.Decoded, b.Decoded)
	if err == nil {
		check := &optimizerResultCheck{Equal: evidence.ResultMultisetEqual, Ordered: evidence.OrderedEqual, Names: evidence.ColumnNamesEqual}
		if a.rowPolicy.ordered() && !*evidence.OrderedEqual {
			check.Reason = "result_order"
		}
		return check
	}
	check := &optimizerResultCheck{Reason: "comparison_error"}
	var mismatch *profilecheck.Mismatch
	if errors.As(err, &mismatch) {
		check.Reason = mismatch.Reason
		if mismatch.Reason == "result_multiset" {
			check.Equal = new(false)
			check.Ordered = new(false)
		}
	}
	return check
}
