// Package shadow compares pipe recognizers offline. It never makes
// the fallback decision for the CLI, which still uses pipequery.Parse.
package shadow

import (
	"strings"

	"github.com/apstndb/spanalyzer/cmd/internal/pipequery"
	"github.com/cloudspannerecosystem/memefish/ast"
	zast "github.com/sqlc-dev/zetajones/ast"
	"github.com/sqlc-dev/zetajones/parser"
)

// Result describes a single statement. Skipped inputs contain no pipe marker.
// Hints is empty unless both recognizers accept and at least one sees a hint.
type Result struct {
	Current   bool   `json:"current"`
	Zetajones bool   `json:"zetajones"`
	Skipped   bool   `json:"skipped,omitempty"`
	Rejection string `json:"zetajones_rejection,omitempty"`
	Hints     string `json:"hints,omitempty"`
}

// Compare gives both recognizers the original statement, including comments
// and any leading hint. Neither success nor failure changes the other's input.
func Compare(sql string) Result {
	current, ok := pipequery.Parse(sql)
	if !strings.Contains(sql, "|>") {
		return Result{Current: ok, Skipped: true}
	}
	candidate, rejection := recognize(sql)
	r := Result{Current: ok, Zetajones: rejection == "", Rejection: rejection}
	if r.Current && r.Zetajones && (current != nil || candidate != nil) {
		r.Hints = "different"
		if sameHint(current, candidate) {
			r.Hints = "match"
		}
	}
	return r
}

func recognize(sql string) (*zast.Hint, string) {
	stmt, err := parser.ParseStatement(sql)
	if err != nil {
		return nil, "parse_error"
	}
	var hint *zast.Hint
	if h, ok := stmt.(*zast.HintedStatement); ok {
		hint, stmt = h.Hint, h.Statement
		if hint == nil || hint.NumShardsHint != nil || len(hint.Entries) == 0 {
			return nil, "unsupported_hint"
		}
	}
	query, ok := stmt.(*zast.QueryStatement)
	if !ok {
		return nil, "not_query"
	}
	// A query root also covers writes and exports. Check the actual operator
	// lists in every nested query, including CTEs and set-operation inputs.
	// PipeSetItem and PipeJoinLhsPlaceholder are children, not operators.
	stack := []zast.Node{query}
	found := false
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		switch q := n.(type) {
		case *zast.LockMode:
			return nil, "lock"
		case *zast.Subpipeline:
			return nil, "unsupported_pipe"
		case *zast.Query:
			for _, op := range q.PipeOperators {
				switch op.(type) {
				case *zast.PipeSelect, *zast.PipeWhere, *zast.PipeAs, *zast.PipeLimitOffset,
					*zast.PipeOrderBy, *zast.PipeJoin, *zast.PipeSetOperation, *zast.PipeExtend,
					*zast.PipeAggregate, *zast.PipeDistinct, *zast.PipeSet:
					found = true
				default:
					return nil, "unsupported_pipe"
				}
			}
		}
		stack = append(stack, n.Children()...)
	}
	if !found {
		return nil, "no_pipe"
	}
	return hint, ""
}

// Compare byte spans in the same source to preserve qualification, quoting
// and multibyte offsets without printing optimizer values or re-rendering SQL.
func sameHint(a *ast.Hint, b *zast.Hint) bool {
	if a == nil || b == nil || int(a.Pos()) != b.Pos() || int(a.End()) != b.End() || len(a.Records) != len(b.Entries) {
		return false
	}
	for i, record := range a.Records {
		entry := b.Entries[i]
		start := entry.Name.Pos()
		if entry.Qualifier != nil {
			start = entry.Qualifier.Pos()
		}
		if int(record.Key.Pos()) != start || int(record.Key.End()) != entry.Name.End() ||
			int(record.Value.Pos()) != entry.Value.Pos() || int(record.Value.End()) != entry.Value.End() {
			return false
		}
	}
	return true
}
