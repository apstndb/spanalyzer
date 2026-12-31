package querycli

import (
	"io"
	"unicode/utf8"

	"github.com/apstndb/spanalyzer/cmd/internal/sqlmask"
	"github.com/cloudspannerecosystem/memefish/token"
)

// MaskProbe is an opt-in developer comparison. The normal executable never
// supplies one. Tokens returns nil on rejection and must never log its input.
// Record receives no text, token images, identifiers or lexer diagnostics.
type MaskProbe struct {
	Tokens func(string) func() token.Token
	Record func(MaskComparison)
}

// MaskComparison describes only a shadow pass. An incomplete mask can also
// result from a truncated token or an unfinished hint, even if lexing succeeds.
type MaskComparison struct {
	Truncated           bool   `json:"text_truncated"`
	TextMatch           bool   `json:"text_match"`
	CurrentIncomplete   bool   `json:"current_incomplete"`
	CandidateIncomplete bool   `json:"candidate_incomplete"`
	Rejection           string `json:"rejection,omitempty"`
}

// Observe reads exactly the inputs used by the regular command. Only the
// authoritative result can reach stdout or affect a capture's section status.
func (p *MaskProbe) Observe(action string, args []string, in io.Reader, out, diag io.Writer) int {
	if p == nil || p.Tokens == nil || p.Record == nil {
		return 2
	}
	return runObserve(action, args, in, out, diag, p, openObservation)
}

func (opts observeOptions) maskText(sql string, truncated bool) maskedText {
	current := opts.mask.text(sql, truncated)
	p := opts.probe
	if p == nil {
		return current
	}

	candidate := maskedText{Mode: opts.mask, Text: "?", Incomplete: true}
	var rejection string
	if !utf8.ValidString(sql) {
		rejection = "invalid_utf8"
	} else if next := p.Tokens(sql); next == nil {
		rejection = "lexer_error"
	} else {
		var stop sqlmask.Stop
		candidate.Text, candidate.Incomplete, stop = sqlmask.Render(truncated, opts.mask == structuralMask, func() sqlmask.Token {
			t := next()
			return maskToken(&t, len(sql), truncated)
		})
		if stop == sqlmask.StopUnsupported {
			rejection = "unsupported_token"
		}
	}
	p.Record(MaskComparison{
		Truncated:           truncated,
		TextMatch:           current.Text == candidate.Text,
		CurrentIncomplete:   current.Incomplete,
		CandidateIncomplete: candidate.Incomplete,
		Rejection:           rejection,
	})
	return current
}

// Replay compares a full offline input or, when cut is non-nil, the first
// *cut bytes of a TEXT_TRUNCATED row. Cut can equal len(sql) for an already
// truncated sample. Omitted capture inputs have no comparison.
func (p MaskProbe) Replay(sql string, cut *int, structural bool) (MaskComparison, bool) {
	var result MaskComparison
	if p.Tokens == nil {
		return result, false
	}
	p.Record = func(r MaskComparison) { result = r }
	opts := observeOptions{probe: &p}
	if structural {
		opts.mask = structuralMask
	}
	if cut != nil {
		if *cut < 0 || *cut > len(sql) || *cut > maxTextBytes {
			return result, false
		}
		opts.captureText([]byte(sql[:*cut]), true)
	} else {
		if len(sql) == 0 || len(sql) > maxObservationBytes {
			return result, false
		}
		opts.maskText(sql, false)
	}
	return result, true
}
