package catalogmodel

import (
	"strings"

	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/cloudspannerecosystem/memefish/token"
)

// ParseScript reads DDL for the catalog and its write model. Use the original
// SQL for serialization. memefish v0.9 parses an index INTERLEAVE IN target
// as a single Ident, while Spanner requires the named schema on both names.
// On that parse failure, mask just the qualifier and restore its full name in
// the matching index node. Byte offsets (including CREATE QUEUE) must survive.
func ParseScript(path, sql string) ([]ast.DDL, error) {
	ddls, original := memefish.ParseDDLs(path, sql)
	if original == nil {
		return ddls, nil
	}
	if !strings.Contains(strings.ToUpper(sql), "INTERLEAVE") {
		return nil, original
	}
	masked := []byte(sql)
	parents := map[token.Pos]string{}
	lex := &memefish.Lexer{File: &token.File{FilePath: path, Buffer: sql}}
	var window [6]token.Token
	indexStmt := false
	for {
		if err := lex.NextToken(); err != nil {
			return nil, original
		}
		t := lex.Token
		if t.Kind == token.TokenEOF {
			break
		}
		if t.Kind == ";" {
			indexStmt = false
			continue
		}
		if t.IsKeywordLike("INDEX") {
			indexStmt = true
		}
		if !indexStmt {
			continue
		}
		copy(window[:], window[1:])
		window[5] = t
		if window[0].Kind != "," || !window[1].IsKeywordLike("INTERLEAVE") || window[2].Kind != "IN" ||
			window[3].Kind != token.TokenIdent || window[4].Kind != "." || t.Kind != token.TokenIdent {
			continue
		}
		parents[t.Pos] = window[3].AsString + "." + t.AsString
		for n := window[3].Pos; n < t.Pos; n++ {
			if masked[n] != '\n' && masked[n] != '\r' {
				masked[n] = ' '
			}
		}
	}
	if len(parents) == 0 {
		return nil, original
	}
	ddls, err := memefish.ParseDDLs(path, string(masked))
	if err != nil {
		return nil, original
	}
	for _, ddl := range ddls {
		idx, ok := ddl.(*ast.CreateIndex)
		if !ok || idx.InterleaveIn == nil {
			continue
		}
		id := idx.InterleaveIn.TableName
		if parent, found := parents[id.Pos()]; found {
			id.Name = parent
			delete(parents, id.Pos())
		}
	}
	if len(parents) != 0 {
		return nil, original
	}
	return ddls, nil
}
