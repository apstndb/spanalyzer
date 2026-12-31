// Package sqlmask renders sanitized GoogleSQL from a stream of classified tokens.
package sqlmask

import "strings"

// Token carries the spelling only for displayable tokens. Gap marks preceding
// whitespace or comments. AtEnd means the token touches the final input byte.
type Token struct {
	Text       string
	Kind       Kind
	Gap, AtEnd bool
}

type Kind uint8

const (
	Unsupported Kind = iota
	LexError
	EOF
	Visible
	Literal
	StructuralValue
	AtSign
	LeftBrace
	RightBrace
)

// Stop describes why rendering ended without exposing source text or errors.
type Stop uint8

const (
	StopUnsupported Stop = iota
	StopEnd
	StopLexError
)

// Render consumes tokens once. Never recover after an error: an apparent
// identifier in the suffix could be inside a literal.
func Render(truncated, structural bool, next func() Token) (string, bool, Stop) {
	var b strings.Builder
	depth := 0
	afterAt := false
	for {
		t := next()
		if t.Kind > RightBrace {
			t.Kind = Unsupported
		}
		switch t.Kind {
		case Unsupported, LexError:
			if depth == 0 {
				if b.Len() > 0 {
					b.WriteByte(' ')
				}
				b.WriteByte('?')
			}
			stop := StopUnsupported
			if t.Kind == LexError {
				stop = StopLexError
			}
			return b.String(), true, stop
		case EOF:
			return b.String(), truncated || depth > 0, StopEnd
		}
		// Hint values may be identifiers. Hide even nested or truncated hints.
		if depth > 0 {
			switch t.Kind {
			case LeftBrace:
				depth++
			case RightBrace:
				depth--
				if depth == 0 {
					b.WriteByte('}')
				}
			}
			continue
		}
		if b.Len() > 0 && t.Gap {
			b.WriteByte(' ')
		}
		// Ordinary graph braces are visible. Comments may separate @ and {.
		startsHint := afterAt && t.Kind == LeftBrace
		afterAt = t.Kind == AtSign
		if startsHint {
			b.WriteString("{?")
			depth++
			continue
		}
		// The final token may only be the beginning of a longer name.
		if (truncated && t.AtEnd) || t.Kind == Literal || (t.Kind == StructuralValue && !structural) {
			b.WriteByte('?')
		} else {
			b.WriteString(t.Text)
		}
	}
}
