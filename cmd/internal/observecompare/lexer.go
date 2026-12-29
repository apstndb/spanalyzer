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
	var dot bool
	return func() token.Token {
		if len(ts) == 0 {
			return token.Token{Kind: token.TokenBad}
		}
		z := ts[0]
		ts = ts[1:]
		t := token.Token{Kind: kind(z, dot), End: token.Pos(z.End), Raw: z.Image}
		// Skipped comments and whitespace both separate tokens. EOF can
		// precede trailing space, so it is not the truncation boundary.
		if z.Pos > end {
			t.Space = " "
		}
		end, dot = z.End, z.Kind == zt.DOT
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
