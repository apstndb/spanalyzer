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
			return p, nil
		}, target.optimizer)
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

// The first requested version anchors each side independently. Never
// substitute a later version after a failed capture. Keep at most the first
// and current pair of results in memory.
func (m *optimizerMatrix) capturePair(ctx context.Context, number int, pair preparedProfilePair, pkg string, capture versionCapture, observer *profileOptimizerObserver) error {
	m.RowPolicy = pair.rowPolicy
	var first [2]*loadedProfile
	for i, v := range m.Versions {
		var baseline *loadedProfile
		for side, label := range []string{"baseline", "candidate"} {
			if err := ctx.Err(); err != nil {
				return err
			}
			sql, execution := pair.Baseline, pair.BaselineExecution
			if side == 1 {
				sql, execution = pair.Candidate, pair.CandidateExecution
			}
			row := optimizerMatrixRow{Target: pair.CaseID, PairNumber: number, Side: label, Requested: v, Package: pkg, Status: "ok", SQLSHA256: planReportDigest(sql)}
			if execution != "" {
				row.ExecutionSQLSHA256 = planReportDigest(execution)
			}
			p, err := capture(sql, execution, &spannerpb.ExecuteSqlRequest_QueryOptions{OptimizerVersion: v, OptimizerStatisticsPackage: pkg})
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				row.Status = "capture_error"
				row.ErrorCode = "profile_unavailable"
				if rpc, ok := status.FromError(err); ok {
					row.ErrorCode = rpc.Code().String()
				}
				m.add(row)
				continue
			}
			row.observeProfile(p)
			// Version drift is itself an observation in this mode. Retain
			// the normal checks for any requested statistics package.
			if err := observer.observeOn(p, pkg); err != nil {
				row.Status = "statistics_package_mismatch"
				m.add(row)
				continue
			}
			p, err = pair.rowPolicy.project(p)
			if err != nil {
				row.Status = "comparison_error"
				row.ErrorCode = rowPolicyCode(err)
				m.add(row)
				continue
			}
			if i == 0 {
				first[side] = p
			} else if first[side] != nil {
				row.VersusFirst = compareMatrixResults(first[side], p)
			}
			if side == 0 {
				baseline = p
			} else if baseline != nil {
				row.VersusBaseline = compareMatrixResults(baseline, p)
			}
			for _, check := range []*optimizerResultCheck{row.VersusFirst, row.VersusBaseline} {
				if check != nil && check.Reason != "" {
					row.Status = "result_mismatch"
				}
			}
			m.add(row)
		}
	}
	return nil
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
