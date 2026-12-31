package main

import (
	"strings"

	"github.com/cloudspannerecosystem/memefish/token"
	"github.com/sqlc-dev/zetajones/lexer"
	zt "github.com/sqlc-dev/zetajones/token"
)

// zetajones buffers the whole token stream and discards it on error. Do not
// invent a prefix by restarting at an error offset. In particular, resuming in
// a literal could turn its contents into identifiers.
func tokens(sql string) func() token.Token {
	ts, err := lexer.Lex(sql)
	if err != nil {
		return nil
	}
	var end int
	var field, qualifier, marker bool
	var systemName string
	return func() token.Token {
		if systemName != "" {
			name := systemName
			systemName = ""
			return token.Token{Kind: token.TokenIdent, Raw: name, End: token.Pos(end)}
		}
		if len(ts) == 0 {
			return token.Token{Kind: token.TokenBad}
		}
		z := ts[0]
		ts = ts[1:]
		t := token.Token{Kind: kind(z, field), End: token.Pos(z.End), Raw: z.Image}
		// Skipped comments and whitespace both separate tokens. EOF can
		// precede trailing space, so it is not the truncation boundary.
		if z.Pos > end {
			t.Space = " "
		}
		// A cut through the name conceals the name but keeps the complete
		// @@ marker. Keep its original spelling, including keyword names.
		if z.Kind == zt.SYSTEM_VARIABLE && len(z.Image) > 2 {
			systemName = z.Image[2:]
			t.Raw, t.End = "@@", token.Pos(z.Pos+2)
		}
		// zetajones splits a bare hex prefix. Let the shared projection
		// distinguish a known cut at the x from an invalid number.
		if z.Kind == zt.INT && z.Image == "0" && len(ts) > 0 {
			n := ts[0]
			if n.Pos == z.End && n.Kind == zt.IDENT && (n.Image == "x" || n.Image == "X") {
				t.Kind, t.Raw, t.End = token.TokenInt, sql[z.Pos:n.End], token.Pos(n.End)
				z.End, ts = n.End, ts[1:]
			}
		}
		end = z.End
		// A bare dot in {{.Join}} cannot protect a keyword. Track what
		// can qualify a field, including a keyword used as a name after
		// a marker or a path dot. A bare @@ is not yet a name.
		field = z.Kind == zt.DOT && qualifier
		qualifier = t.Kind == token.TokenIdent || (marker && z.Kind == zt.IDENT) ||
			z.Kind == zt.PARAM || systemName != "" || z.Kind == zt.QUESTION ||
			z.Kind == zt.RPAREN || z.Kind == zt.RBRACKET
		marker = z.Kind == zt.ATSIGN || (z.Kind == zt.SYSTEM_VARIABLE && systemName == "")
		return t
	}
}

func kind(z zt.Token, dot bool) token.TokenKind {
	switch z.Kind {
	case zt.EOF:
		return token.TokenEOF
	case zt.IDENT:
		// Keep the existing Spanner keyword policy. A path component
		// such as t.true can be an identifier even in strict mode.
		if !dot && token.IsKeyword(z.Image) {
			return token.TokenKind(strings.ToUpper(z.Image))
		}
		return token.TokenIdent
	case zt.QUOTED_IDENT, zt.SCRIPT_LABEL:
		return token.TokenIdent
	case zt.PARAM, zt.SYSTEM_VARIABLE:
		return token.TokenParam
	case zt.STRING, zt.BYTES, zt.INT, zt.FLOAT:
		return token.TokenString
	case zt.ATSIGN:
		return "@"
	// List punctuation explicitly so additions to the lexer cannot turn a
	// new literal or macro into text passed through by the renderer.
	case zt.PLUS, zt.MINUS, zt.STAR, zt.SLASH, zt.PERCENT,
		zt.EQ, zt.NEQ, zt.LT, zt.GT, zt.LTE, zt.GTE, zt.LSHIFT, zt.RSHIFT,
		zt.AMP, zt.PIPE, zt.CARET, zt.TILDE, zt.CONCAT, zt.LPAREN, zt.RPAREN,
		zt.LBRACKET, zt.RBRACKET, zt.LBRACE, zt.RBRACE, zt.COMMA, zt.DOT,
		zt.SEMICOLON, zt.COLON, zt.QUESTION, zt.DOLLAR, zt.ARROW, zt.LAMBDA,
		zt.PIPE_INPUT, zt.BACKSLASH, zt.EXCL, zt.UNPACK, zt.DCOLON, zt.QDCOLON:
		return token.TokenKind(z.Image)
	default:
		return token.TokenBad
	}
}
