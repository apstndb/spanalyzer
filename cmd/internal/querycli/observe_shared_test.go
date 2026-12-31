package querycli

import (
	"testing"

	"github.com/apstndb/spanalyzer/cmd/internal/sqlmask"
	"github.com/cloudspannerecosystem/memefish/token"
)

func TestMaskTokenProjection(t *testing.T) {
	for _, k := range []token.TokenKind{token.TokenInt, token.TokenFloat, token.TokenString, token.TokenBytes, token.TokenBad, token.TokenEOF} {
		tok := token.Token{Kind: k, Raw: "private", AsString: "decoded", Space: " ", End: 7}
		if got := maskToken(&tok, 7, false); got.Text != "" {
			t.Fatalf("exposed value for %v", k)
		}
	}
	for _, tc := range []struct {
		k         token.TokenKind
		raw, text string
		kind      sqlmask.Kind
	}{
		{token.TokenIdent, "`a.名`", "`a.名`", sqlmask.Visible},
		{token.TokenParam, "@param", "@param", sqlmask.Visible},
		{"NULL", "nUll", "NULL", sqlmask.StructuralValue},
		{"SELECT", "select", "SELECT", sqlmask.Visible},
		{token.TokenBytes, "b'abc'", "", sqlmask.Literal},
	} {
		tok := token.Token{Kind: tc.k, Raw: tc.raw, AsString: "decoded", End: token.Pos(len(tc.raw)), Comments: []token.TokenComment{{Raw: "private"}}}
		want := sqlmask.Token{Kind: tc.kind, Text: tc.text, Gap: true, AtEnd: true}
		if got := maskToken(&tok, len(tc.raw), false); got != want {
			t.Fatalf("%s: got %+v, want %+v", tc.k, got, want)
		}
		tok.Comments = nil
		want.Gap, want.AtEnd = false, false
		if got := maskToken(&tok, len(tc.raw)+1, false); got != want {
			t.Fatalf("%s: got %+v, want %+v", tc.k, got, want)
		}
	}
}
