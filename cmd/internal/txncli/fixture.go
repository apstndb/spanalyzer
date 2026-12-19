package txncli

import (
	"context"
	"errors"
	"fmt"

	"cloud.google.com/go/spanner"
	spannerapi "cloud.google.com/go/spanner/apiv1"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

type contestSpec struct {
	name, holder, assignment string
	id                       int
	profile                  bool
}

const (
	indexRead   = "@{OPTIMIZER_VERSION=9} SELECT SongName FROM Songs@{FORCE_INDEX=SongsBySongName}"
	ascRead     = indexRead + " ORDER BY SongName LIMIT 1"
	boundedRead = indexRead + " WHERE SongName < '0010' ORDER BY SongName LIMIT 1"
	pointRead   = "SELECT Duration FROM Songs WHERE SingerId=1 AND AlbumId=1 AND TrackId=1"
	payload     = "Duration = Duration + 1"
	outside     = "SongName = 'other-row'"
	enter       = "SongName = '0000'"
)

var orderLimitCases = []contestSpec{
	{"no-holder", "", outside, 80, false},
	{"point-overlap", pointRead, payload, 1, false},
	{"point-disjoint", pointRead, payload, 50, false},
	{"asc-index-other-after", ascRead, outside, 80, false},
	{"asc-index-other-before", ascRead, enter, 80, false},
	{"asc-bounded-index-outside", boundedRead, outside, 80, false},
	{"asc-bounded-index-enter", boundedRead, enter, 80, false},
	{"asc-profile-index-other-after", ascRead, outside, 80, true},
	{"asc-profile-index-other-before", ascRead, enter, 80, true},
	{"asc-profile-bounded-index-outside", boundedRead, outside, 80, true},
	{"asc-profile-bounded-index-enter", boundedRead, enter, 80, true},
	{"asc-payload-80", ascRead, payload, 80, false},
	{"asc-bounded-payload-80", boundedRead, payload, 80, false},
	{"asc-profile-payload-80", ascRead, payload, 80, true},
	{"asc-profile-bounded-payload-80", boundedRead, payload, 80, true},
}

func exercise(ctx context.Context, api *spannerapi.Client, client *spanner.Client, db, layout string, rounds int, m *measurement) ([]contestCase, error) {
	seed := make([]*spanner.Mutation, 0, seedRows)
	for i := 1; i <= seedRows; i++ {
		seed = append(seed, restore(i))
	}
	if _, err := client.Apply(ctx, seed); err != nil {
		return nil, err
	}
	newSession := func() (string, error) {
		s, err := api.CreateSession(ctx, &spannerpb.CreateSessionRequest{Database: db, Session: &spannerpb.Session{Multiplexed: true}})
		if err != nil {
			return "", err
		}
		if s.GetName() == "" {
			return "", errors.New("empty multiplexed session name")
		}
		return s.GetName(), nil
	}
	holder, err := newSession()
	if err != nil {
		return nil, err
	}
	writer, err := newSession()
	if err != nil {
		return nil, err
	}
	sessions := contestSessions{api, holder, writer}
	cases := make([]contestCase, len(orderLimitCases))
	for round := 1; round <= rounds; round++ {
		for i, spec := range orderLimitCases {
			sample, proof, err := runRound(ctx, sessions, client, layout, spec, round)
			if err != nil {
				return nil, fmt.Errorf("%s/%s round %d: %w", layout, spec.name, round, err)
			}
			if round == 1 {
				cases[i] = sample
			} else {
				// The historical projection can only keep one readback and
				// PROFILE count per case. Check before dropping repetitions.
				current := &cases[i]
				if current.Value != sample.Value || current.RowsScanned != sample.RowsScanned ||
					current.Key != sample.Key || current.Duration != sample.Duration {
					return nil, fmt.Errorf("%s/%s round %d: observations cannot be represented by one case readback", layout, spec.name, round)
				}
				current.Rounds = append(current.Rounds, sample.Rounds[0])
			}
			m.Samples = append(m.Samples, proof)
			check := spec.name == "no-holder" || spec.name == "point-overlap" || spec.name == "point-disjoint"
			if check && sample.Rounds[0].Pending != (spec.name == "point-overlap") {
				m.ControlFailures = append(m.ControlFailures, proof.evidenceKey)
			}
		}
	}
	return cases, nil
}

func restore(id int) *spanner.Mutation {
	return spanner.InsertOrUpdate("Songs", []string{"SingerId", "AlbumId", "TrackId", "SongName", "Duration"},
		[]any{int64(1), int64(1), int64(id), fmt.Sprintf("%04d", id), int64(id)})
}
