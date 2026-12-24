// Package pipequery recognizes a narrow set of GoogleSQL query pipes that
// memefish cannot parse yet. It neither resolves names nor rewrites the SQL.
package pipequery

import (
	"strings"

	"github.com/apstndb/spanalyzer"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	googlesql "github.com/goccy/go-googlesql"
)

// Parse is a fallback after a failed parse. Success requires a single query
// with at least one actual pipe. The optional statement hint uses the same AST
// as ordinary queries so optimizer overrides remain visible to the caller.
func Parse(sql string) (*ast.Hint, bool) {
	if !strings.Contains(sql, "|>") || spanalyzer.InitGoogleSQL() != nil {
		return nil, false
	}
	lang, err := googlesql.NewLanguageOptions()
	if err != nil || lang.EnableLanguageFeature(googlesql.LanguageFeatureFeaturePipes) != nil {
		return nil, false
	}
	opts, err := googlesql.NewParserOptions()
	if err != nil || opts.SetLanguageOptions(lang) != nil {
		return nil, false
	}
	out, err := googlesql.ParseStatement(sql, opts)
	if err != nil {
		return nil, false
	}
	node, err := out.Statement()
	if err != nil {
		return nil, false
	}
	var hint *ast.Hint
	if h, ok := node.(*googlesql.ASTHintedStatement); ok {
		node, err = h.Statement()
		if err != nil || node == nil {
			return nil, false
		}
		// Use the frontend's byte position to isolate the exact leading hint
		// and let memefish interpret just that prefix in statement context.
		loc, err := node.StartLocation()
		if err != nil || loc == nil {
			return nil, false
		}
		offset, err := loc.GetByteOffset()
		if err != nil || offset <= 0 || int(offset) >= len(sql) {
			return nil, false
		}
		q, err := memefish.ParseQuery("", sql[:offset]+" SELECT 1")
		if err != nil || q.Hint == nil {
			return nil, false
		}
		hint = q.Hint
	}
	if _, ok := node.(*googlesql.ASTQueryStatement); !ok || !supported(node) {
		return nil, false
	}
	return hint, true
}

// Even an INSERT, CREATE TABLE or EXPORT pipe can have a QueryStatement
// root. Inspect every subtree, including CTEs and both inputs of set operations.
// New pipe node types must be reviewed before being accepted here.
func supported(root googlesql.ASTNode) bool {
	stack := []googlesql.ASTNode{root}
	found := false
	for len(stack) > 0 {
		node := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		switch node.(type) {
		case *googlesql.ASTPipeSelect, *googlesql.ASTPipeWhere, *googlesql.ASTPipeAs,
			*googlesql.ASTPipeLimitOffset, *googlesql.ASTPipeOrderBy, *googlesql.ASTPipeJoin,
			*googlesql.ASTPipeSetOperation, *googlesql.ASTPipeExtend, *googlesql.ASTPipeAggregate,
			*googlesql.ASTPipeDistinct, *googlesql.ASTPipeSet:
			found = true
		case googlesql.ASTPipeOperatorNode, *googlesql.ASTLockMode:
			return false
		}
		count, err := node.NumChildren()
		if err != nil {
			return false
		}
		for i := range count {
			child, err := node.Child(i)
			if err != nil || child == nil {
				return false
			}
			stack = append(stack, child)
		}
	}
	return found
}
