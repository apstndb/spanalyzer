package analyze

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/apstndb/spanalyzer/cmd/internal/pipequery"
	"github.com/apstndb/spanalyzer/internal/sqlinspect"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/cloudspannerecosystem/memefish/token"
	"github.com/goccy/go-yaml"
)

type sqlFileReport struct {
	Source     string             `json:"source" yaml:"source"`
	Statements []sqlFileStatement `json:"statements" yaml:"statements"`
}

type sqlFileStatement struct {
	Ordinal   int    `json:"ordinal" yaml:"ordinal"`
	Kind      string `json:"kind" yaml:"kind"`
	StartByte int    `json:"start_byte" yaml:"start_byte"`
	EndByte   int    `json:"end_byte" yaml:"end_byte"`
	Line      int    `json:"line" yaml:"line"`
	Column    int    `json:"column" yaml:"column"`
	SQL       string `json:"sql" yaml:"sql"`
}

func validateClassifySQLFlags(flags *flag.FlagSet) error {
	var unsupported []string
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "mode", "sql-file", "dialect", "output", "ddl-only":
		default:
			unsupported = append(unsupported, "--"+f.Name)
		}
	})
	if len(unsupported) > 0 {
		return fmt.Errorf("classify_sql does not use %s", strings.Join(unsupported, ", "))
	}
	return nil
}

func runClassifySQLCLI(path, output string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("classify_sql requires --sql-file")
	}
	format := strings.ToLower(output)
	if format != "json" && format != "yaml" {
		return "", fmt.Errorf("classify_sql supports --output=json or yaml, got %q", output)
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	statements, err := classifySQLStatements(path, string(src))
	if err != nil {
		return "", err
	}
	report := sqlFileReport{Source: path, Statements: statements}
	var data []byte
	if format == "yaml" {
		// Quoted scalars preserve tabs and CRLF when the YAML is decoded.
		data, err = yaml.MarshalWithOptions(report, yaml.CustomMarshaler(func(text string) ([]byte, error) {
			return json.Marshal(text)
		}))
	} else {
		data, err = json.MarshalIndent(report, "", "  ")
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(data), "\n") + "\n", nil
}

func classifySQLStatements(path, src string) ([]sqlFileStatement, error) {
	file := &token.File{FilePath: path, Buffer: src}
	statements, err := splitSQLStatements(file)
	if err != nil {
		return nil, err
	}
	kinds, err := parseSQLFile(file, statements)
	if err != nil {
		return nil, err
	}
	if len(statements) != len(kinds) {
		return nil, fmt.Errorf("%s: parsed %d statements but found %d token spans", path, len(kinds), len(statements))
	}
	for i, kind := range kinds {
		statements[i].Kind = kind
	}
	return statements, nil
}

// splitSQLStatements extracts source locations without requiring the parser to
// accept the whole file. Schema inspection resolves each statement separately.
func splitSQLStatements(file *token.File) ([]sqlFileStatement, error) {
	src, path := file.Buffer, file.FilePath
	if !utf8.ValidString(src) {
		return nil, fmt.Errorf("%s: SQL input must be UTF-8", path)
	}
	if strings.HasPrefix(src, "\uFEFF") {
		return nil, fmt.Errorf("%s: SQL input must be UTF-8 without a byte-order mark", path)
	}
	// AST positions describe syntax nodes and can omit punctuation consumed by
	// the parser. Token boundaries preserve the complete statement text.
	spans, err := sqlStatementSpans(file)
	if err != nil {
		return nil, err
	}
	statements := make([]sqlFileStatement, 0, len(spans))
	previousStart, line, lineStart := 0, 1, 0
	for i := range spans {
		start, end := spans[i].start, spans[i].end
		// Walk each gap between statement starts once. Token offsets and
		// columns are byte-based, including when the source contains Unicode.
		gap := src[previousStart:start]
		line += strings.Count(gap, "\n")
		if newline := strings.LastIndexByte(gap, '\n'); newline >= 0 {
			lineStart = previousStart + newline + 1
		}
		statements = append(statements, sqlFileStatement{
			Ordinal: i + 1, StartByte: start, EndByte: end,
			Line: line, Column: start - lineStart + 1, SQL: src[start:end],
		})
		previousStart = start
	}
	return statements, nil
}

// parseSQLFile takes only the statement kinds from the ASTs. Offset reporting
// and SQL extraction always use the original file's token spans.
func parseSQLFile(file *token.File, statements []sqlFileStatement) ([]string, error) {
	nodes, original := memefish.ParseStatements(file.FilePath, file.Buffer)
	if original == nil {
		kinds := make([]string, len(nodes))
		for i, node := range nodes {
			kinds[i] = sqlStatementKind(node)
		}
		return kinds, nil
	}

	// Retry one statement at a time. Large seed scripts can have an
	// expression-valued INTERVAL in every statement.
	kinds := make([]string, len(statements))
	recovered := false
	for i, statement := range statements {
		stmt, rewritten, err := sqlinspect.ParseWithIntervalOperands(file.FilePath, statement.SQL, memefish.ParseStatement)
		if err != nil {
			if _, ok := pipequery.Parse(statement.SQL); ok {
				kinds[i] = "query"
				recovered = true
				continue
			}
			if !recovered {
				return nil, original
			}
			// A later error still needs the original file's line and column.
			if list, ok := errors.AsType[memefish.MultiError](err); ok {
				for _, e := range list {
					if pos := e.Position; pos != nil {
						e.Position = file.Position(token.Pos(statement.StartByte)+pos.Pos, token.Pos(statement.StartByte)+pos.End)
					}
				}
			}
			return nil, fmt.Errorf("statement %d: %w", i+1, err)
		}
		kinds[i] = sqlStatementKind(stmt)
		recovered = recovered || rewritten
	}
	if !recovered {
		return nil, original
	}
	return kinds, nil
}

type sqlStatementSpan struct {
	start, end int
}

func sqlStatementSpans(file *token.File) ([]sqlStatementSpan, error) {
	lexer := memefish.Lexer{File: file}
	var spans []sqlStatementSpan
	var span sqlStatementSpan
	for {
		if err := lexer.NextToken(); err != nil {
			return nil, err
		}
		tok := lexer.Token
		switch tok.Kind {
		case ";", token.TokenEOF:
			if span.end > span.start {
				spans = append(spans, span)
				span = sqlStatementSpan{}
			}
		default:
			if span.end == 0 {
				span.start = int(tok.Pos)
			}
			span.end = int(tok.End)
		}
		if tok.Kind == token.TokenEOF {
			return spans, nil
		}
	}
}

func sqlStatementKind(node ast.Statement) string {
	switch node.(type) {
	case ast.DDL:
		return "ddl"
	case ast.DML:
		return "dml"
	case *ast.QueryStatement, *ast.GQLGraphQuery:
		return "query"
	default:
		return "other"
	}
}

// Only seed DML may be skipped. Unexpected statement classes or a parse
// failure must never silently produce an incomplete replacement schema.
func filterDDL(path, src string, compact bool) (string, error) {
	stmts, err := classifySQLStatements(path, src)
	if err != nil {
		return "", err
	}
	// Compact SQL is for stdout. When the caller still labels the input
	// with its source path, keep original byte offsets and newlines.
	var aligned []byte
	if !compact {
		aligned = []byte(src)
		for i, c := range aligned {
			if c != '\r' && c != '\n' && c != '\t' {
				aligned[i] = ' '
			}
		}
	}
	var ddl strings.Builder
	for _, s := range stmts {
		switch s.Kind {
		case "dml":
			continue
		case "ddl":
			if !compact {
				copy(aligned[s.StartByte:s.EndByte], s.SQL)
				// Locate the real separator even after a trailing comment.
				lexer := memefish.Lexer{File: &token.File{Buffer: src[s.EndByte:]}}
				if err := lexer.NextToken(); err != nil {
					return "", err
				}
				if lexer.Token.Kind == ";" {
					aligned[s.EndByte+int(lexer.Token.Pos)] = ';'
				}
			}
			ddl.WriteString(s.SQL)
			ddl.WriteString(";\n")
		default:
			return "", fmt.Errorf("--ddl-only: statement %d at line %d is neither DDL nor seed DML", s.Ordinal, s.Line)
		}
	}
	if ddl.Len() == 0 {
		return "", errors.New("--ddl-only requires at least one DDL statement")
	}
	if !compact {
		return string(aligned), nil
	}
	return ddl.String(), nil
}
