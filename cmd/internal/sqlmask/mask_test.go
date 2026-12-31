package sqlmask

import "testing"

func TestRender(t *testing.T) {
	visible := Token{Kind: Visible, Text: "a"}
	final := Token{Kind: Visible, Text: "b", Gap: true, AtEnd: true}
	literal := Token{Kind: Literal, Text: "sensitive", Gap: true}
	at := Token{Kind: AtSign, Text: "@"}
	open := Token{Kind: LeftBrace, Text: "{", Gap: true}
	closeBrace := Token{Kind: RightBrace, Text: "}"}
	value := Token{Kind: StructuralValue, Text: "TRUE", Gap: true}
	end := Token{Kind: EOF}
	bad := Token{Kind: LexError, Text: "sensitive"}
	for _, tc := range []struct {
		name                  string
		tokens                []Token
		truncated, structural bool
		want                  string
		incomplete            bool
		stop                  Stop
	}{
		{"empty", []Token{end}, false, false, "", false, StopEnd},
		{"unsupported", []Token{{}, final}, false, false, "?", true, StopUnsupported},
		{"unknown kind", []Token{visible, {Kind: 255, Text: "sensitive"}, final}, false, false, "a ?", true, StopUnsupported},
		{"lexical failure", []Token{visible, bad, final}, false, false, "a ?", true, StopLexError},
		{"comment before hint", []Token{visible, at, open, open, final, closeBrace, closeBrace, final, end}, false, false, "a@ {?} b", false, StopEnd},
		{"broken hint", []Token{at, open, visible, bad, final}, false, false, "@ {?", true, StopLexError},
		{"open hint", []Token{at, open, visible, end}, false, false, "@ {?", true, StopEnd},
		{"ordinary braces", []Token{open, visible, closeBrace, end}, false, false, "{a}", false, StopEnd},
		{"strict", []Token{visible, value, literal, end}, false, false, "a ? ?", false, StopEnd},
		{"structural", []Token{visible, value, literal, end}, false, true, "a TRUE ?", false, StopEnd},
		{"cut at end", []Token{visible, final, end}, true, true, "a ?", true, StopEnd},
		{"cut after space", []Token{visible, end}, true, true, "a", true, StopEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := 0
			got, inc, stop := Render(tc.truncated, tc.structural, func() Token {
				if i == len(tc.tokens) {
					t.Fatal("read past token stream")
				}
				tok := tc.tokens[i]
				i++
				return tok
			})
			if got != tc.want || inc != tc.incomplete || stop != tc.stop {
				t.Fatalf("got (%q, %v, %v), want (%q, %v, %v)", got, inc, stop, tc.want, tc.incomplete, tc.stop)
			}
			if tc.stop != StopEnd && i != len(tc.tokens)-1 {
				t.Fatal("read past error")
			}
		})
	}
}
