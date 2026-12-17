// Package analyze infers Spanner GoogleSQL result shapes using a local schema.
// It does not connect to Spanner, verify a PLAN or generate readers.
package analyze

import (
	"errors"
	"fmt"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/catalogmodel"
	"github.com/apstndb/spanalyzer/schema"
	googlesql "github.com/goccy/go-googlesql"
)

// Options fixes analysis policy for the lifetime of an Analyzer.
type Options struct {
	StrictNameResolution bool
}

// Analyzer owns a frontend catalog. Use one Analyzer per sequential workload.
// Statement-specific parameters never alter that catalog.
type Analyzer struct {
	base *spanalyzer.GoogleSQLCatalog
}

// New builds an analyzer from a snapshot such as the result of ddl.Parse.
// Application objects and system objects live in separate catalog maps.
func New(s schema.Snapshot, opts Options) (*Analyzer, error) {
	catalog, err := catalogmodel.ForAnalysis(s)
	if err != nil {
		return nil, err
	}
	base, err := spanalyzer.BuildGoogleSQLCatalogFromSpannerCatalog(catalog, spanalyzer.WithStrictNameResolution(opts.StrictNameResolution))
	if err != nil {
		return nil, err
	}
	return &Analyzer{base: base}, nil
}

// Parameter declares a GoogleSQL type such as STRING or ARRAY<INT64>.
// Use a bare name for a named parameter. Leave all names empty for positional
// parameters in SQL order. No bind values are required.
type Parameter struct{ Name, Type string }

// Shape distinguishes ordinary results, value tables and non-returning DML.
type Shape string

const (
	Unknown    Shape = ""
	Row        Shape = "row"
	ValueTable Shape = "value_table"
	NoRows     Shape = "no_rows"
)

// Result keeps column order and names, including anonymous columns. A known
// shape does not guarantee execution or that a reader can decode every row.
type Result struct {
	Shape   Shape
	RowType *spannerpb.StructType
}

// Statement analyzes one statement. Success without a result is distinct
// from a query whose result set happens to be empty. Unknown accompanies
// an error, including an unsupported statement kind.
func (a *Analyzer) Statement(sql string, params ...Parameter) (Result, error) {
	if a == nil || a.base == nil {
		return Result{}, errors.New("uninitialized analyzer")
	}
	c := *a.base
	// StrictNameResolution lives in the language configuration. Reapply any
	// future non-language options to the fresh per-statement options below
	// so that previous parameters never become part of the next statement.
	lang, err := a.base.AnalyzerOptions.Language()
	if err != nil {
		return Result{}, err
	}
	c.AnalyzerOptions, err = googlesql.NewAnalyzerOptions(lang)
	if err != nil {
		return Result{}, err
	}
	analyzer, err := spanalyzer.NewAnalyzerFromGoogleSQLCatalog(&c)
	if err != nil {
		return Result{}, err
	}
	names := map[string]bool{}
	for i, p := range params {
		if (p.Name == "") != (params[0].Name == "") {
			return Result{}, errors.New("cannot mix named and positional parameters")
		}
		if p.Name != "" {
			name := strings.ToLower(p.Name)
			if strings.HasPrefix(name, "@") || strings.TrimSpace(name) != name || names[name] {
				return Result{}, fmt.Errorf("invalid or duplicate parameter name at position %d", i+1)
			}
			names[name] = true
		}
		spec, err := spanalyzer.ParseTypeSpec("parameter", p.Type)
		if err != nil {
			return Result{}, fmt.Errorf("parameter %d: %w", i+1, err)
		}
		if p.Name == "" {
			err = analyzer.AddPositionalQueryParameter(spec)
		} else {
			err = analyzer.AddQueryParameter(p.Name, spec)
		}
		if err != nil {
			return Result{}, fmt.Errorf("parameter %d: %w", i+1, err)
		}
	}
	out, err := c.Helper().AnalyzeStatement(sql)
	if err != nil {
		return Result{}, err
	}
	stmt, err := out.ResolvedStatement()
	if err != nil {
		return Result{}, err
	}
	row, err := spanalyzer.RowTypeFromAnalyzerOutput(out, c.SpannerCatalog)
	if errors.Is(err, spanalyzer.ErrStatementHasNoRowType) {
		switch stmt.(type) {
		case *googlesql.ResolvedInsertStmt, *googlesql.ResolvedUpdateStmt, *googlesql.ResolvedDeleteStmt:
			return Result{Shape: NoRows}, nil
		}
	}
	if err != nil {
		return Result{}, err
	}
	shape := Row
	if q, ok := stmt.(*googlesql.ResolvedQueryStmt); ok {
		value, err := q.IsValueTable()
		if err != nil {
			return Result{}, err
		}
		if value {
			shape = ValueTable
		}
	}
	return Result{Shape: shape, RowType: row}, nil
}
