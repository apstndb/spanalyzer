package txn

import (
	"errors"
	"fmt"
)

// PendingMatrix counts paired Commit observations only.
type PendingMatrix struct {
	Neither       int `json:"neither"`
	BaselineOnly  int `json:"baseline_only"`
	CandidateOnly int `json:"candidate_only"`
	Both          int `json:"both"`
}

// Comparison covers all rounds, including those without counterparts.
// Differences are reported once per case or round, at the level recorded.
type Comparison struct {
	WindowMS  int64            `json:"hold_observation_ms"`
	Baseline  Totals           `json:"baseline"`
	Candidate Totals           `json:"candidate"`
	Paired    int              `json:"paired_rounds"`
	Pending   PendingMatrix    `json:"commit_pending"`
	Cases     []CaseComparison `json:"cases"`
	Match     bool             `json:"match"`
}

// PassesCheck requires matching observations and no reported control failures
// on either side. A legacy export without a control report can still match.
// Inspect the two ControlFailures counts to require positive control evidence.
func (c Comparison) PassesCheck() bool {
	return c.Match &&
		(c.Baseline.ControlFailures == nil || *c.Baseline.ControlFailures == 0) &&
		(c.Candidate.ControlFailures == nil || *c.Candidate.ControlFailures == 0)
}

// CaseComparison records one layout and SQL pair. Differences names changed
// case-level observations. The round lists identify missing or changed trials.
type CaseComparison struct {
	CaseKey
	Pending       PendingMatrix     `json:"commit_pending"`
	Differences   []string          `json:"different_fields,omitempty"`
	BaselineOnly  []int             `json:"baseline_only_rounds,omitempty"`
	CandidateOnly []int             `json:"candidate_only_rounds,omitempty"`
	Changed       []RoundDifference `json:"changed_rounds,omitempty"`
}

// RoundDifference names the comparable outcomes that changed within a round.
type RoundDifference struct {
	Number int      `json:"round"`
	Fields []string `json:"fields"`
}

// Compare matches two saved exports by CaseKey and round number. The two
// formats both report Commit status, pending state and affected rows. DML
// status, DML pending and holder-open flags are compared only when both
// inputs record them. Readbacks and PROFILE counts are compared per case.
// Incompatible observation windows or known seed sizes return an error.
func Compare(baseline, candidate []byte) (Comparison, error) {
	a, err := Inspect(baseline)
	if err != nil {
		return Comparison{}, fmt.Errorf("baseline: %w", err)
	}
	b, err := Inspect(candidate)
	if err != nil {
		return Comparison{}, fmt.Errorf("candidate: %w", err)
	}
	if a.WindowMS != b.WindowMS {
		return Comparison{}, errors.New("different hold_observation_ms")
	}
	if differs(a.SeedRows, b.SeedRows) {
		return Comparison{}, errors.New("different seed_rows")
	}
	out := Comparison{WindowMS: a.WindowMS, Baseline: a.Totals, Candidate: b.Totals, Match: true}
	for len(a.Cases)+len(b.Cases) > 0 {
		var left, right Case
		switch {
		case len(b.Cases) == 0 || (len(a.Cases) > 0 && compareKey(a.Cases[0].CaseKey, b.Cases[0].CaseKey) < 0):
			left, a.Cases = a.Cases[0], a.Cases[1:]
		case len(a.Cases) == 0 || compareKey(a.Cases[0].CaseKey, b.Cases[0].CaseKey) > 0:
			right, b.Cases = b.Cases[0], b.Cases[1:]
		default:
			left, a.Cases = a.Cases[0], a.Cases[1:]
			right, b.Cases = b.Cases[0], b.Cases[1:]
		}
		c := compareCase(left, right)
		out.Cases = append(out.Cases, c)
		if len(c.BaselineOnly)+len(c.CandidateOnly)+len(c.Changed)+len(c.Differences) != 0 {
			out.Match = false
		}
		out.Pending.BaselineOnly += c.Pending.BaselineOnly
		out.Pending.CandidateOnly += c.Pending.CandidateOnly
		out.Pending.Both += c.Pending.Both
		out.Pending.Neither += c.Pending.Neither
	}
	out.Paired = out.Pending.Neither + out.Pending.Both + out.Pending.BaselineOnly + out.Pending.CandidateOnly
	return out, nil
}

func differs[T comparable](a, b *T) bool {
	return a != nil && b != nil && *a != *b
}

func compareCase(a, b Case) CaseComparison {
	c := CaseComparison{CaseKey: a.CaseKey}
	if len(a.Rounds) == 0 {
		c.CaseKey = b.CaseKey
	} else if len(b.Rounds) > 0 {
		if a.ReadbackHash != b.ReadbackHash {
			c.Differences = append(c.Differences, "readback")
		}
		if differs(a.HolderValueHash, b.HolderValueHash) {
			c.Differences = append(c.Differences, "holder_value")
		}
		if differs(a.HolderRowsScanned, b.HolderRowsScanned) {
			c.Differences = append(c.Differences, "holder_rows_scanned")
		}
	}
	for len(a.Rounds)+len(b.Rounds) > 0 {
		switch {
		case len(b.Rounds) == 0 || (len(a.Rounds) > 0 && a.Rounds[0].Number < b.Rounds[0].Number):
			c.BaselineOnly = append(c.BaselineOnly, a.Rounds[0].Number)
			a.Rounds = a.Rounds[1:]
		case len(a.Rounds) == 0 || a.Rounds[0].Number > b.Rounds[0].Number:
			c.CandidateOnly = append(c.CandidateOnly, b.Rounds[0].Number)
			b.Rounds = b.Rounds[1:]
		default:
			x, y := a.Rounds[0], b.Rounds[0]
			a.Rounds, b.Rounds = a.Rounds[1:], b.Rounds[1:]
			switch {
			case x.Pending && y.Pending:
				c.Pending.Both++
			case x.Pending:
				c.Pending.BaselineOnly++
			case y.Pending:
				c.Pending.CandidateOnly++
			default:
				c.Pending.Neither++
			}
			if fields := changed(x, y); len(fields) > 0 {
				c.Changed = append(c.Changed, RoundDifference{Number: x.Number, Fields: fields})
			}
		}
	}
	return c
}

func changed(a, b Round) []string {
	var fields []string
	if a.Pending != b.Pending {
		fields = append(fields, "outstanding_before_holder_release")
	}
	if a.CommitCode != b.CommitCode {
		fields = append(fields, "commit_code")
	}
	if a.AffectedRows != b.AffectedRows {
		fields = append(fields, "affected_rows")
	}
	if differs(a.DMLCode, b.DMLCode) {
		fields = append(fields, "dml_code")
	}
	if differs(a.DMLPending, b.DMLPending) {
		fields = append(fields, "dml_outstanding_at_550ms")
	}
	if differs(a.HolderOpen, b.HolderOpen) {
		fields = append(fields, "holder_open_at_commit")
	}
	return fields
}
