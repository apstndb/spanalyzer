package querycli

import (
	"errors"
	"fmt"
	"slices"
)

var errPartialAxes = errors.New("controlled comparison requires complete server statistics")

// Phase zero executes both SQL statements against one snapshot, recording the
// first as the common reference. Phase one needs two comparisons per input
// pair in a single new snapshot. Give those comparisons independent cursors
// into the same immutable recording rather than re-executing the reference.
func expandAxesReplay(pairs []preparedProfilePair, original *profileBaselineRecording) ([]preparedProfilePair, *profileBaselineRecording, error) {
	if len(original.profiles) != len(pairs) {
		return nil, nil, errors.New("missing phase-zero baseline")
	}
	replay := &profileBaselineRecording{replaying: true, readTimestamp: original.readTimestamp}
	expanded := make([]preparedProfilePair, 0, 2*len(pairs))
	controls := phaseWorkload(pairs, true)
	for i, pair := range pairs {
		profile := original.profiles[i]
		if len(profile) == 0 || len(profile) != len(original.profiles[0]) || slices.Contains(profile, nil) {
			return nil, nil, fmt.Errorf("missing phase-zero capture for pair %d", i+1)
		}
		expanded = append(expanded, controls[i], pair)
		replay.profiles = append(replay.profiles, profile, profile)
	}
	return expanded, replay, nil
}

// Ordinals in the public report always refer to the user's input, including
// when a capture or result check failed inside the expanded phase.
func axisPosition(phase, ordinal int) (int, string) {
	if phase == 0 {
		return ordinal, "sql_only"
	}
	if ordinal%2 == 1 {
		return (ordinal + 1) / 2, "ddl_only"
	}
	return ordinal / 2, "sql_and_ddl"
}

func (p *profilePhase) labelAxes(rows []profileComparison, err error) error {
	if err != nil {
		if f, ok := errors.AsType[*profilePairFailure](err); ok {
			pair, axis := axisPosition(p.Number, f.pair)
			p.FailedAxis = axis
			return &profilePairFailure{pair: pair, reason: f.reason, cause: err}
		}
		return err
	}
	for i := range rows {
		c := &rows[i]
		c.InputPair, c.Axis = axisPosition(p.Number, i+1)
		// The observer has already checked each package against its own
		// phase. Every cell must also match the version of its reference.
		a, b := matrixText(c.Baseline.OptimizerVersion), matrixText(c.Candidate.OptimizerVersion)
		var reason string
		switch {
		case a == nil || b == nil || *a != *b:
			reason = "optimizer_mismatch"
		case c.Baseline.ServerStatisticsPartial || c.Candidate.ServerStatisticsPartial:
			reason = "partial_statistics"
		default:
			continue
		}
		p.FailedAxis = c.Axis
		return &profilePairFailure{pair: c.InputPair, reason: reason, cause: errors.New(reason)}
	}
	return nil
}
