package querycli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
)

func TestObserveBoundaryCommands(t *testing.T) {
	// Both handlers receive the same complete examples. Only the system
	// table supplies a truncation flag, independently of mask completeness.
	cases := []struct {
		sql, want       string
		cut, incomplete bool
	}{
		{"SELECT $1 + Canary9824", "SELECT ?", false, true},
		{"SELECT $name(Canary9824)", "SELECT ?", false, true},
		{"SELECT $$name(Canary9824)", "SELECT ?", false, true},
		{"SELECT $", "SELECT $", false, false},
		{"SELECT `$1`, '$x' /* $foo */", "SELECT `$1`, ?", false, false},
		{"SELECT a?::INT64, b::INT64, a**2", "SELECT a?::INT64, b::INT64, a**?", false, false},
		{"SELECT a?::", "SELECT a?", true, true},
		{"SELECT a::", "SELECT a?", true, true},
		{"SELECT a**", "SELECT a?", true, true},
		{"SELECT @@TrUe, @@select.123", "SELECT @@TrUe, @@select.123", false, false},
		{"SELECT @@tr", "SELECT @@?", true, true},
		{"SELECT 0x", "SELECT ?", false, true},
		{"SELECT 0X", "SELECT ?", true, true},
		{"SELECT 0xA, t.0x", "SELECT ?, t.0x", false, false},
	}
	for _, mode := range []sqlMask{"", structuralMask} {
		flags := []string{}
		if mode != "" {
			flags = []string{"--sql-mask", string(mode)}
		}
		reader := observationReader{read: func(_ context.Context, stmt spanner.Statement, next func(*spanner.Row) error) error {
			switch {
			case stmt.SQL == dialectSQL:
				return next(observeTestRow(t, "GOOGLE_STANDARD_SQL", observationTime))
			case strings.Contains(stmt.SQL, "QUERY_STATS_TOP"):
				for i, tc := range cases {
					if err := next(observeTestRow(t, observationTime, int64(i+1), []byte(tc.sql), tc.cut, false,
						int64(1), 0.1, 0.1, 1.0, 1.0, []int64{9}, []string{"analyze_7"})); err != nil {
						return err
					}
				}
			}
			return nil
		}}
		code, out, diag := invokeObservation(t, &reader, "", "capture", append([]string{"--database", observeTestDB, "--limit", "20"}, flags...)...)
		var doc observation
		if code != 0 || diag != "" || json.Unmarshal([]byte(out), &doc) != nil || len(doc.Stats.Rows) != len(cases) || doc.Stats.Status != "partial" {
			t.Fatalf("capture mode %q code %d, status %q, rows %d, diagnostic %q", mode, code, doc.Stats.Status, len(doc.Stats.Rows), diag)
		}
		for i, tc := range cases {
			want := maskedText{Mode: mode, Text: tc.want, Incomplete: tc.incomplete}
			row := doc.Stats.Rows[i]
			if row.SQL == nil || *row.SQL != want || row.Truncated != tc.cut || row.Fingerprint != int64(i+1) {
				t.Errorf("capture row %d mode %q: got %+v, truncated %v, want %+v, truncated %v", i, mode, row.SQL, row.Truncated, want, tc.cut)
			}
			if tc.cut {
				continue
			}
			code, out, diag := invokeObservation(t, nil, tc.sql, "mask", append([]string{"--input", "-"}, flags...)...)
			var got maskedText
			if code != 0 || diag != "" || json.Unmarshal([]byte(out), &got) != nil || got != want {
				t.Errorf("mask case %d mode %q: got %+v, want %+v", i, mode, got, want)
			}
		}
	}
}

func TestObserveBoundaryMasks(t *testing.T) {
	for _, tc := range []struct {
		sql, want       string
		cut, incomplete bool
	}{
		{"SELECT $123Canary9824", "SELECT ?", false, true},
		{"SELECT $_x + Canary9824", "SELECT ?", false, true},
		{"SELECT 1+$1+Canary9824", "SELECT ?+ ?", false, true},
		{"SELECT $1 /*", "SELECT ?", false, true},
		{"SELECT $$name(Canary9824", "SELECT ?", true, true},
		{"SELECT $ 1, $/*c*/x", "SELECT $ ?, $ x", false, false},
		{"SELECT $", "SELECT ?", true, true},
		{"SELECT '$1', r'$$name', b'$1', `$$name`", "SELECT ?, ?, ?, `$$name`", false, false},
		{"SELECT T@{k=$name(Canary9824)} + Canary9824", "SELECT T@{?", false, true},
		{"SELECT T@{k='$$name'} + 1", "SELECT T@{?} + ?", false, false},
		{"SELECT a?::", "SELECT a?::", false, false},
		{"SELECT a::", "SELECT a::", false, false},
		{"SELECT a**", "SELECT a**", false, false},
		{"SELECT a?::", "SELECT a?", true, true},
		{"SELECT a::", "SELECT a?", true, true},
		{"SELECT a**", "SELECT a?", true, true},
		{"SELECT a?:", "SELECT a??", true, true},
		{"SELECT a?:::", "SELECT a?::?", true, true},
		{"SELECT a::::", "SELECT a::?", true, true},
		{"SELECT a:::", "SELECT a::?", true, true},
		{"SELECT a***", "SELECT a**?", true, true},
		{"SELECT a****", "SELECT a**?", true, true},
		{"SELECT a:: ", "SELECT a::", true, true},
		{"SELECT a**/*c*/", "SELECT a**", true, true},
		{"SELECT a: :", "SELECT a: ?", true, true},
		{"SELECT a*/*c*/*", "SELECT a* ?", true, true},
		{"SELECT a?/*c*/::", "SELECT a? ?", true, true},
		{"SELECT x@{h={v:1**", "SELECT x@{?", true, true},
		{"SELECT `a::`, '**', '?::'", "SELECT `a::`, ?, ?", false, false},
		{"SELECT @@TrUe.1e2, @@null.0x, @@`名`", "SELECT @@TrUe.1e2, @@null.0x, @@`名`", false, false},
		{"SELECT @@", "SELECT ?", true, true},
		{"SELECT @@true", "SELECT @@?", true, true},
		{"SELECT @@true.123", "SELECT @@true.?", true, true},
		{"SELECT @@tr ", "SELECT @@tr", true, true},
		{"SELECT @@tr\xe5\x88", "SELECT @@?", true, true},
		{"SELECT @@tr\xff", "?", true, true},
		{"SELECT @@1, @@'Canary9824'", "SELECT @@?, @@?", false, false},
		{"SELECT 0x, Canary9824", "SELECT ?", false, true},
		{"SELECT 0X /*c*/", "SELECT ?", false, true},
		{"SELECT 0x CanAry", "SELECT ?", true, true},
		{"SELECT 1+0x", "SELECT ?+ ?", false, true},
		{"SELECT 1+0x", "SELECT ?+?", true, true},
		{"SELECT 0xAB, t.0X, `0x`, '0x'", "SELECT ?, t.0X, `0x`, ?", false, false},
		{"SELECT ?.0x, ?.null.123, .123", "SELECT ?.0x, ?.null.123, ?", false, false},
	} {
		// The same suffix may be complete or cut. Exercise it at the
		// capture limit as well as on the short rows in the command test.
		raw := []byte(strings.Repeat(" ", maxTextBytes-len(tc.sql)) + tc.sql)
		for _, mode := range []sqlMask{"", structuralMask} {
			got := (observeOptions{mask: mode}).captureText(raw, tc.cut)
			want := maskedText{Mode: mode, Text: tc.want, Incomplete: tc.incomplete}
			if got == nil || *got != want {
				t.Errorf("input %q cut %t mode %q: got %+v, want %+v", tc.sql, tc.cut, mode, got, want)
			}
		}
	}
	for _, tc := range []struct {
		mode sqlMask
		want string
	}{
		{"", "SELECT @@true, ?, @@ ?, @@ ?, ?"},
		{structuralMask, "SELECT @@true, TRUE, @@ TRUE, @@ NULL, NULL"},
	} {
		got := tc.mode.text("SELECT @@true, true, @@ true, @@/**/null, null", false)
		if got.Text != tc.want || got.Incomplete {
			t.Errorf("mode %q got %+v want %q", tc.mode, got, tc.want)
		}
	}
}
