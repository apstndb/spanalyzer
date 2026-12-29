package querycli

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"github.com/cloudspannerecosystem/memefish/token"
)

func TestIncompleteProbe(t *testing.T) {
	var out bytes.Buffer
	for _, p := range []*MaskProbe{nil, {}, {Tokens: func(string) func() token.Token { return nil }}, {Record: func(MaskComparison) {}}} {
		if code := p.Observe("mask", []string{"--input", "-"}, strings.NewReader("SELECT 1"), &out, &out); code != 2 || out.Len() != 0 {
			t.Fatal("accepted a probe without both callbacks")
		}
	}
	if _, ok := (MaskProbe{}).Replay("SELECT 1", nil, false); ok {
		t.Fatal("accepted a replay without a lexer")
	}
}

func TestCaptureProbeUsesDecodedBytesOnce(t *testing.T) {
	// Reject every shadow input. This must not change the primary output,
	// even for a complete statement the candidate cannot tokenize.
	var calls []string
	var reports []MaskComparison
	p := MaskProbe{
		Tokens: func(sql string) func() token.Token { calls = append(calls, sql); return nil },
		Record: func(r MaskComparison) { reports = append(reports, r) },
	}
	inputs := [][]byte{
		[]byte("SELECT TRUE"),
		[]byte("SELECT x, `\xe5\x88"), // two bytes of a truncated three-byte character
		[]byte("SELECT \xff"),         // malformed, not a partial rune
		nil,
		bytes.Repeat([]byte("a"), maxTextBytes+1),
	}
	execute := func(probe *MaskProbe) string {
		var out, diag bytes.Buffer
		readCount := 0
		read := func(_ context.Context, s spanner.Statement, next func(*spanner.Row) error) error {
			readCount++
			switch {
			case s.SQL == dialectSQL:
				return next(observeTestRow(t, "GOOGLE_STANDARD_SQL", observationTime))
			case strings.Contains(s.SQL, "QUERY_STATS_TOP"):
				for i, b := range inputs {
					row := observeTestRow(t, observationTime, int64(i), b, i != 0, false, int64(1),
						0.0, 0.0, 1.0, 1.0, []int64{9}, []string{"analyze_1"})
					if err := next(row); err != nil {
						return err
					}
				}
			case strings.Contains(s.SQL, "QUERY_PROFILES_TOP"):
				return next(observeTestRow(t, observationTime, int64(1), 0.1, observedProfileFixture))
			}
			return nil
		}
		open := func(context.Context, string, string) (observationReader, error) {
			return observationReader{close: func() {}, read: read}, nil
		}
		args := []string{"--database", observeTestDB, "--sql-mask", "structural"}
		code := runObserve("capture", args, nil, &out, &diag, probe, open)
		if code != 0 || diag.Len() != 0 || readCount != 4 {
			t.Fatalf("capture failed: status=%d reads=%d diag=%s", code, readCount, diag.String())
		}
		return out.String()
	}
	want := execute(nil)
	if got := execute(&p); got != want || !strings.Contains(got, "SELECT TRUE") || !strings.Contains(got, "SELECT x, ?") {
		t.Error("changed capture")
	}
	if !slices.Equal(calls, []string{"SELECT TRUE", "SELECT x, `"}) {
		t.Fatalf("wrong raw inputs %q", calls)
	}
	if !slices.Equal(reports, []MaskComparison{
		{CandidateIncomplete: true, Rejection: "lexer_error"},
		{Truncated: true, CurrentIncomplete: true, CandidateIncomplete: true, Rejection: "lexer_error"},
		{Truncated: true, TextMatch: true, CurrentIncomplete: true, CandidateIncomplete: true, Rejection: "invalid_utf8"},
	}) {
		t.Fatalf("bad comparison metadata: %+v", reports)
	}
}

func TestCaptureProbeOnlyReportsRetainedSQL(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		fail         bool
	}{
		{"late RPC failure", "error", true},
		{"section byte limit", "limited", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reports []MaskComparison
			probe := &MaskProbe{
				Tokens: func(string) func() token.Token { return nil },
				Record: func(r MaskComparison) { reports = append(reports, r) },
			}
			opts := observeOptions{interval: "MINUTE", limit: 100, probe: probe}
			read := func(_ context.Context, s spanner.Statement, next func(*spanner.Row) error) error {
				if !strings.Contains(s.SQL, "QUERY_STATS_TOP") {
					return nil
				}
				emit := func(id int64, b []byte, truncated bool) error {
					return next(observeTestRow(t, observationTime, id, b, truncated, false, int64(1),
						0.0, 0.0, 1.0, 1.0, []int64{9}, []string{"analyze_1"}))
				}
				if err := emit(0, nil, false); err != nil {
					return err
				}
				if err := emit(1, []byte("SELECT TRUE"), true); err != nil {
					return err
				}
				if tc.fail {
					return context.Canceled
				}
				// Angle brackets in a quoted identifier expand to six bytes
				// each when JSON-encoded, so the section fills before 100 rows.
				large := []byte("SELECT `" + strings.Repeat("<", maxTextBytes-9) + "`")
				for id := int64(2); id < 100; id++ {
					if err := emit(id, large, false); err != nil {
						return err
					}
				}
				return nil
			}
			got, err := captureObservation(context.Background(), opts, observationTime, read)
			if err != nil || got.Stats.Status != tc.status {
				t.Fatalf("unexpected stats status %s, error %v", got.Stats.Status, err)
			}
			n := 0
			for _, row := range got.Stats.Rows {
				if row.SQL == nil {
					continue
				}
				if n >= len(reports) || reports[n].Truncated != row.Truncated {
					t.Fatal("misaligned reports")
				}
				n++
			}
			if n != len(reports) || !tc.fail && n < 2 {
				t.Fatalf("%d retained SQL texts, %d comparison records", n, len(reports))
			}
		})
	}
}
