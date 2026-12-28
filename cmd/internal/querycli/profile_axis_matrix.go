package querycli

import "errors"

// A matrix on each of the two schemas uses the usual version and SQL
// checks. Bridge the snapshots with the projected phase-zero baseline for
// the same input ordinal and requested version. Case IDs can repeat.
type profileMatrixAxes struct {
	phase   int
	anchors map[axisAnchor]*loadedProfile
}

type axisAnchor struct {
	pair    int
	version string
}

func (a *profileMatrixAxes) axis(side int) string {
	if a == nil {
		return ""
	}
	if a.phase == 0 {
		if side == 0 {
			return "baseline"
		}
		return "sql_only"
	}
	if side == 0 {
		return "ddl_only"
	}
	return "sql_and_ddl"
}

// A regular optimizer matrix reports version drift as an observation. A
// controlled four-cell comparison cannot substitute another version or
// combine counters collected on opposite sides of a query restart.
func (row *optimizerMatrixRow) validAxisCapture() bool {
	switch {
	case row.VersionMatches == nil || !*row.VersionMatches:
		row.Status = "optimizer_mismatch"
		return false
	case row.ServerStatisticsPartial:
		row.Status = "partial_statistics"
		return false
	}
	return true
}

func (a *profileMatrixAxes) check(row *optimizerMatrixRow, p *loadedProfile) {
	key := axisAnchor{row.PairNumber, row.Requested}
	if a.phase == 0 {
		if row.Side == "baseline" {
			a.anchors[key] = p
		}
		return
	}
	ref := a.anchors[key]
	if ref == nil {
		row.Status = "missing_baseline"
		return
	}
	row.VersusPhaseZero = compareMatrixResults(ref, p)
	if row.Side == "candidate" {
		delete(a.anchors, key)
	}
}

func (p *profilePhase) acceptMatrix(batch profileBatchComparison) error {
	p.OptimizerMatrix = batch.OptimizerMatrix
	p.ReadTimestamp = batch.ReadTimestamp
	for _, row := range p.OptimizerMatrix.Rows {
		if row.Status == "ok" {
			continue
		}
		p.FailedAxis, p.FailedVersion = row.Axis, row.Requested
		reason := row.Status
		// Projection failures store the bounded row-policy reason in
		// ErrorCode. Capture failures use the same field for RPC codes.
		if row.Status == "comparison_error" && row.ErrorCode != "" {
			reason = row.ErrorCode
		}
		for _, check := range row.checks() {
			if check != nil && check.Reason != "" {
				reason = check.Reason
				break
			}
		}
		return &profilePairFailure{pair: row.PairNumber, reason: reason, cause: errors.New(reason)}
	}
	return nil
}
