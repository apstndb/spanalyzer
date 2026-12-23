package astconv

import (
	"fmt"
	"strings"

	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/cloudspannerecosystem/memefish/token"
)

// SEARCH_UNNEST stores each pair as "column alias". Accept identifiers, including
// backtick-quoted names and raw catalog names that happen to be SQL keywords.
func searchUnnestIdentifiers(pair string) ([2]string, error) {
	var names [2]string
	lex := &memefish.Lexer{File: &token.File{Buffer: pair}}
	for i := range names {
		if err := lex.NextToken(); err != nil {
			return names, err
		}
		names[i] = searchIndexMetadataIdentifier(lex.Token)
		if names[i] == "" || (i == 1 && lex.Token.Space == "") {
			return names, fmt.Errorf("invalid SEARCH_UNNEST name pair %q", pair)
		}
	}
	if err := lex.NextToken(); err != nil {
		return names, err
	}
	if lex.Token.Kind != token.TokenEOF || len(lex.Token.Comments) > 0 {
		return names, fmt.Errorf("invalid SEARCH_UNNEST name pair %q", pair)
	}
	return names, nil
}

func searchIndexUnnestSQL(ddl *ast.CreateSearchIndex, pairs []string) (string, error) {
	clauses := make([]string, len(pairs))
	for i, pair := range pairs {
		names, err := searchUnnestIdentifiers(pair)
		if err != nil {
			return "", fmt.Errorf("SEARCH_UNNEST: %w", err)
		}
		clauses[i] = "UNNEST(" + ident(names[0]).SQL() + ") AS " + ident(names[1]).SQL()
	}
	// Render the prefix with the same printer as the full DDL. A quoted name
	// can contain parentheses, and there may be any combination of later clauses.
	head := (&ast.CreateSearchIndex{Name: ddl.Name, TableName: ddl.TableName, TokenListPart: ddl.TokenListPart}).SQL()
	tail, ok := strings.CutPrefix(ddl.SQL(), head)
	if !ok {
		return "", fmt.Errorf("cannot locate UNNEST after the search token column list")
	}
	return head + " " + strings.Join(clauses, ", ") + tail, nil
}

// Search-index catalog fields can contain keyword names without SQL quotes.
func searchIndexMetadataIdentifier(t token.Token) string {
	if len(t.Comments) == 0 {
		switch {
		case t.Kind == token.TokenIdent:
			return t.AsString
		case token.IsKeyword(t.Raw):
			return t.Raw
		}
	}
	return ""
}
