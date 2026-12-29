package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/cmd/internal/querycli"
)

func TestObserveMaskPreservesPrimary(t *testing.T) {
	for _, tc := range []struct {
		sql                      string
		same, current, candidate bool
		rejection                string
	}{
		{"select t.true, `GROUP`, `列\\`名`, @p, TRUE, NULL, 1.2e-3, 0xF, b'Canary9824'", true, false, false, ""},
		{"SELECT `a.b`, /* Canary9824 */ x FROM T@ /* gap */ {H={k:Canary9824}}", true, false, false, ""},
		{"SELECT * FROM T@{H={k:Canary9824", true, true, true, ""},
		{"SELECT 'Canary9824", false, true, true, "lexer_error"},
		{"SELECT /* Canary9824", false, true, true, "lexer_error"},
		{"SELECT '\xffCanary9824'", true, true, true, "invalid_utf8"},
		{"SELECT 1abc Canary9824", false, true, false, ""},
		{"SELECT $1", false, false, true, "unsupported_token"},
		{"SELECT ?.1", false, false, false, ""},
	} {
		for _, mode := range []string{"strict", "structural"} {
			var out, diag, baseline, quiet bytes.Buffer
			args := []string{"--input", "-", "--sql-mask", mode}
			if querycli.Observe("mask", args, strings.NewReader(tc.sql), &baseline, &quiet) != 0 || quiet.Len() != 0 {
				t.Fatal("unexpected reference failure")
			}
			if run(append([]string{"mask"}, args...), strings.NewReader(tc.sql), &out, &diag) != 0 || !bytes.Equal(out.Bytes(), baseline.Bytes()) {
				t.Errorf("mode %s, %q: primary output changed", mode, tc.sql)
			}
			if strings.Contains(out.String()+diag.String(), "Canary9824") {
				t.Fatal("leaked token, input or lexer error")
			}
			var got querycli.MaskComparison
			want := querycli.MaskComparison{
				TextMatch:           tc.same,
				CurrentIncomplete:   tc.current,
				CandidateIncomplete: tc.candidate,
				Rejection:           tc.rejection,
			}
			if err := json.Unmarshal(diag.Bytes(), &got); err != nil || got != want {
				t.Errorf("%s %q: got %s want %+v", mode, tc.sql, diag.String(), want)
			}
		}
	}
}

func TestReplayByteCuts(t *testing.T) {
	p := querycli.MaskProbe{Tokens: tokens}
	const name = "`列\\`名`"
	const prefix = "SELECT "
	const full = prefix + name + " "
	for n := 0; n <= len(full); n++ {
		for _, structural := range []bool{false, true} {
			got, ok := p.Replay(full, &n, structural)
			open := n > len(prefix) && n < len(prefix)+len(name)
			if !ok || !got.Truncated || !got.CurrentIncomplete || !got.CandidateIncomplete || got.TextMatch == open || (got.Rejection == "lexer_error") != open {
				t.Errorf("cut %d structural=%t: %+v", n, structural, got)
			}
		}
	}
	// EOF in zetajones can precede trailing whitespace. A complete name
	// followed by a space must survive even for a server-truncated row.
	for _, s := range []string{"SELECT x ", "SELECT x/*c*/", "SELECT x", "SELECT TRUE ", "SELECT t.false ", "SELECT x@{A=1}"} {
		n := len(s)
		if m, ok := p.Replay(s, &n, false); !ok || !m.TextMatch || m.Rejection != "" {
			t.Errorf("%q: %+v", s, m)
		}
	}
}

func TestCutInsideHexLiteral(t *testing.T) {
	// memefish consumes 0x as one integer. zetajones returns 0 and x,
	// so masking the final token still leaves two placeholders.
	p := querycli.MaskProbe{Tokens: tokens}
	const sql = "SELECT 0xAB"
	cut := len("SELECT 0x")
	got, ok := p.Replay(sql, &cut, false)
	want := querycli.MaskComparison{Truncated: true, CurrentIncomplete: true, CandidateIncomplete: true}
	if !ok || got != want {
		t.Fatalf("got %+v", got)
	}
}

func TestReplayOutput(t *testing.T) {
	const in = `{"id":"IDCanary","sql":"SELECT TRUE, 'TextCanary' AS NameCanary"}
{"sql":"SELECT 'TextCanary'","cut_bytes":10}
{"sql":"SELECT @@TRUE"}
`
	var out, diag bytes.Buffer
	if run([]string{"replay"}, strings.NewReader(in), &out, &diag) != 0 || diag.Len() != 0 || strings.Contains(out.String(), "Canary") {
		t.Fatal("unexpected replay result or sensitive diagnostics")
	}
	dec := json.NewDecoder(&out)
	// @@TRUE is a lexical control. memefish emits @@ and a keyword,
	// zetajones emits one system variable. Only structural rendering agrees.
	for n := 1; n <= 3; n++ {
		var r struct {
			Line               int
			Strict, Structural querycli.MaskComparison
		}
		if err := dec.Decode(&r); err != nil || r.Line != n ||
			r.Strict.TextMatch != (n == 1) || r.Structural.TextMatch != (n != 2) ||
			r.Strict.Truncated != (n == 2) || r.Structural.Truncated != (n == 2) {
			t.Fatalf("row %d: %+v, %v", n, r, err)
		}
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("Canary9824") }

func TestComparisonWriteFailure(t *testing.T) {
	var out, want, diag bytes.Buffer
	args := []string{"--input", "-"}
	const sql = "SELECT 42"
	if querycli.Observe("mask", args, strings.NewReader(sql), &want, &diag) != 0 {
		t.Fatal("reference failed")
	}
	if code := run(append([]string{"mask"}, args...), strings.NewReader(sql), &out, failWriter{}); code != 1 || !bytes.Equal(want.Bytes(), out.Bytes()) {
		t.Fatalf("diagnostic write failure: code %d, stdout %q", code, out.String())
	}
}

func TestInvalidReplay(t *testing.T) {
	for _, s := range []string{
		`{}`, `{"sql":null}`, `{"sql":""}`,
		`{"sql":"x","cut_bytes":-1}`, `{"sql":"x","cut_bytes":2}`,
		`{"sql":"x","cut_byte":1}`, `{"sql":"Canary9824"}{}`,
		`{"sql":"` + strings.Repeat("x", 65537) + `","cut_bytes":65537}`,
		"{\"sql\":\"\xff\"}",
	} {
		var out, diag bytes.Buffer
		if run([]string{"replay"}, strings.NewReader(s), &out, &diag) == 0 || out.Len() != 0 || strings.Contains(diag.String(), "Canary9824") {
			t.Error("accepted invalid row or exposed input")
		}
	}
	var diag bytes.Buffer
	if run([]string{"replay"}, strings.NewReader(`{"sql":"SELECT 1"}`), failWriter{}, &diag) == 0 || strings.Contains(diag.String(), "Canary9824") {
		t.Fatal("bad write error handling")
	}
}
