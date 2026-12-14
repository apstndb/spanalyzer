// Package sqlinspect parses SQL for source inspection without changing the SQL sent to Spanner.
package sqlinspect

import (
	"errors"
	"slices"
	"strings"

	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/cloudspannerecosystem/memefish/token"
)

const intervalOperandError = "expect int64_expression or datetime_parts_string"

// ParseWithIntervalOperands retries a narrow class of parser failures.
// memefish v0.9.0 rejects a single-part INTERVAL unless its operand is an
// integer literal or a parameter. Spanner accepts any INT64 expression, such
// as INTERVAL Id DAY or INTERVAL DIV(Id, 5) DAY; even CAST(@n AS INT64) is
// rejected, because it parses as a general CAST expression.
//
// The fallback replaces each rejected INTERVAL keyword with "(" and its date part with
// ")", padded with spaces to the original lengths, so every AST offset still
// indexes the original SQL and table references in the operand stay in the
// AST. Callers send the original SQL and must not print an AST it reports as
// rewritten. Any other failure returns the original parse error.
func ParseWithIntervalOperands[T any](path, sql string, parse func(filepath, s string) (T, error)) (parsed T, rewritten bool, err error) {
	parsed, err = parse(path, sql)
	partPos, partEnd, ok := intervalOperandRejection(err)
	if !ok {
		return parsed, false, err
	}
	original := err
	// Rewrites keep every byte offset, so the original tokens locate the
	// INTERVAL keywords that are still unrewritten.
	tokens, err := intervalOperandTokens(sql)
	if err != nil {
		return parsed, false, original
	}
	var keywords []token.Token
	for _, tok := range tokens {
		if tok.Kind == "INTERVAL" {
			keywords = append(keywords, tok)
		}
	}
	text := sql
	// Each rewrite consumes one keyword, which bounds the loop.
	for len(keywords) > 0 {
		var used int
		if text, used, ok = rewriteIntervalOperand(text, keywords, partPos, partEnd); !ok {
			return parsed, false, original
		}
		keywords = slices.Delete(keywords, used, used+1)
		parsed, err = parse(path, text)
		if err == nil {
			return parsed, true, nil
		}
		if partPos, partEnd, ok = intervalOperandRejection(err); !ok {
			break
		}
	}
	return parsed, false, original
}

// intervalOperandRejection returns the date part at which memefish rejected an
// INTERVAL operand.
func intervalOperandRejection(err error) (pos, end int, ok bool) {
	var list memefish.MultiError
	if !errors.As(err, &list) || len(list) == 0 || list[0].Position == nil ||
		!strings.HasPrefix(list[0].Message, intervalOperandError) {
		return 0, 0, false
	}
	return int(list[0].Position.Pos), int(list[0].Position.End), true
}

// rewriteIntervalOperand rewrites the INTERVAL whose date part spans
// text[partPos:partEnd]. Its keyword is the nearest earlier unrewritten one
// whose following text up to the date part parses alone as one expression;
// the parser rejects operands nested in that operand first. It returns the
// index of the keyword it consumed.
func rewriteIntervalOperand(text string, keywords []token.Token, partPos, partEnd int) (string, int, bool) {
	if partPos < 0 || partEnd > len(text) || partPos >= partEnd || !intervalSingleDatePart(text[partPos:partEnd]) {
		return "", 0, false
	}
	for i, kw := range slices.Backward(keywords) {
		if int(kw.End) > partPos {
			continue
		}
		if _, err := memefish.ParseExpr("", text[kw.End:partPos]); err != nil {
			continue
		}
		// "(" starts and ")" ends the replaced spans, so the parenthesized
		// expression covers exactly the original INTERVAL expression.
		open := "(" + strings.Repeat(" ", int(kw.End-kw.Pos)-1)
		closing := strings.Repeat(" ", partEnd-partPos-1) + ")"
		return text[:kw.Pos] + open + text[kw.End:partPos] + closing + text[partEnd:], i, true
	}
	return "", 0, false
}

// intervalSingleDatePart reports whether memefish accepts part as the date
// part of a single-part INTERVAL.
func intervalSingleDatePart(part string) bool {
	expr, err := memefish.ParseExpr("", "INTERVAL 1 "+part)
	if err != nil {
		return false
	}
	_, ok := expr.(*ast.IntervalLiteralSingle)
	return ok
}

func intervalOperandTokens(sql string) ([]token.Token, error) {
	lexer := memefish.Lexer{File: &token.File{Buffer: sql}}
	var tokens []token.Token
	for {
		if err := lexer.NextToken(); err != nil {
			return nil, err
		}
		if lexer.Token.Kind == token.TokenEOF {
			return tokens, nil
		}
		tokens = append(tokens, lexer.Token)
	}
}
