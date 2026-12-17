package querycli

import (
	"fmt"
	"time"
)

// profileBaselineRecording keeps the baseline captures of one live
// interleaved schema pair, in call order per workload pair, so that later
// candidates with the same prepared baseline compare against them without
// executing the baseline again. Replayed rounds are not interleaved with the
// candidate: their timing belongs to the earlier run.
type profileBaselineRecording struct {
	profiles  [][]*loadedProfile
	cursor    []int
	replaying bool
	// readTimestamp is the live baseline's read-only transaction timestamp.
	readTimestamp *time.Time
}

// start prepares a run over pairs workload pairs. A recording run resets the
// captures; a replay run rewinds to the first capture of every pair.
func (r *profileBaselineRecording) start(pairs int) error {
	if r.replaying {
		if len(r.profiles) != pairs {
			return fmt.Errorf("baseline recording has %d workload pairs, this candidate has %d", len(r.profiles), pairs)
		}
		r.cursor = make([]int, pairs)
		return nil
	}
	r.profiles, r.cursor, r.readTimestamp = make([][]*loadedProfile, pairs), nil, nil
	return nil
}

func (r *profileBaselineRecording) record(pair int, profile *loadedProfile) {
	r.profiles[pair] = append(r.profiles[pair], profile)
}

// next returns the baseline capture for the next round of pair. Rounds
// replay in the order they were recorded, so warmups and measured rounds keep
// their positions.
func (r *profileBaselineRecording) next(pair int) (*loadedProfile, error) {
	n := r.cursor[pair]
	if n >= len(r.profiles[pair]) {
		return nil, fmt.Errorf("baseline recording of workload pair %d has %d captures; this candidate needs more", pair+1, len(r.profiles[pair]))
	}
	r.cursor[pair]++
	return r.profiles[pair][n], nil
}

// finish requires every recorded capture of pair to have been replayed, so a
// replay cannot silently use a different schedule.
func (r *profileBaselineRecording) finish(pair int) error {
	if r.cursor[pair] != len(r.profiles[pair]) {
		return fmt.Errorf("baseline recording of workload pair %d has %d captures; this candidate used %d", pair+1, len(r.profiles[pair]), r.cursor[pair])
	}
	return nil
}
