// Package compare checks equivalence evidence in complete v1alpha1 Spanner
// PROFILE captures. It performs no I/O. For a single result, use
// [github.com/apstndb/spanalyzer/profile.Summarize].
//
// [github.com/apstndb/spanalyzer/profile.Summary] retains the server rows_returned and
// statistics_since_last_restart scalars when usable. When a complete query
// capture explicitly sets statistics_since_last_restart to boolean true or
// string "true", the server may report fewer rows than the client received,
// including 0. Comparison still checks every captured row with duplicate
// counts while warning that server counters are partial even if rows_returned
// is absent or equal. Overcounts, negative or malformed counts, incomplete
// captures, and unmarked count mismatches are still rejected, and DML
// validation is unchanged.
package compare

import (
	"errors"
	"fmt"

	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/profile"
)

// Report contains the two independent measurements. On success exactly one
// of Match and Mismatch is populated. A mismatch rules out the comparison
// even when one capture scanned fewer rows.
type Report struct {
	Match *Match `json:"match,omitempty"`
	// Mismatch names the first failed check: case_id, bindings, statement_kind,
	// dml_verb, returning, affected_rows, result_type or result_multiset.
	Mismatch  string          `json:"mismatch,omitempty"`
	Baseline  profile.Summary `json:"baseline"`
	Candidate profile.Summary `json:"candidate"`
}

// Match describes the scope of agreement. It applies to the supplied inputs
// and captured outputs only. Identical DML counts cannot establish that
// the final database contents are equal.
type Match struct {
	CaseID string `json:"case_id"`
	// Equivalence is result_rows, affected_row_count_only or
	// returned_rows_and_affected_row_count.
	Equivalence string `json:"equivalence"`
	// FixtureComparison is same_digest, different or unattested. Absence of
	// either digest leaves the relationship unattested.
	FixtureComparison string `json:"fixture_comparison"`
	// Row counts include duplicates. Name and order flags remain nil for DML
	// without THEN RETURN. Matching rows may have different names or order.
	ResultRows       int      `json:"result_rows"`
	DistinctRows     int      `json:"distinct_rows"`
	OrderedEqual     *bool    `json:"ordered_equal,omitempty"`
	ColumnNamesEqual *bool    `json:"column_names_equal,omitempty"`
	DMLStatement     string   `json:"dml_statement,omitempty"`
	AffectedRows     *int64   `json:"affected_rows,omitempty"`
	Warnings         []string `json:"warnings,omitempty"`
}

// Captures reads a baseline and a candidate JSON document. Each must contain
// a complete PROFILE result with explicit typed bindings, case ID and SQL.
// It checks typed binding values, result types by ordinal and the row
// multiset including duplicate counts. It allows SQL variants. A different
// execution_sql needs a matching query_text from Spanner.
//
// Invalid or incomplete input returns an error identifying the side.
// A well-formed pair can have a Mismatch with a nil error. A case_id or
// bindings mismatch means that the inputs do not describe the same workload.
// It cannot establish that the query results changed. Check Match before
// interpreting the metrics. No SQL, bind values or rows are copied into
// the report.
func Captures(baseline, candidate []byte) (Report, error) {
	a, err := profilecheck.Decode(baseline)
	if err != nil {
		return Report{}, fmt.Errorf("baseline: %w", err)
	}
	b, err := profilecheck.Decode(candidate)
	if err != nil {
		return Report{}, fmt.Errorf("candidate: %w", err)
	}
	r := Report{Baseline: profile.Summarize(a.Result.GetStats()), Candidate: profile.Summarize(b.Result.GetStats())}
	e, err := profilecheck.Compare(a, b)
	if err != nil {
		var d *profilecheck.Mismatch
		if errors.As(err, &d) {
			r.Mismatch = d.Reason
			return r, nil
		}
		return Report{}, err
	}
	r.Match = &Match{
		CaseID: e.CaseID, Equivalence: e.Equivalence, FixtureComparison: e.FixtureComparison,
		ResultRows: e.ResultRows, DistinctRows: e.DistinctRows,
		OrderedEqual: e.OrderedEqual, ColumnNamesEqual: e.ColumnNamesEqual,
		DMLStatement: e.DMLStatement, AffectedRows: e.AffectedRows, Warnings: e.Warnings,
	}
	return r, nil
}
