package querycli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/ddl"
	"github.com/apstndb/spanalyzer/internal/catalogmodel"
	"github.com/apstndb/spanalyzer/internal/sqlinspect"
	"github.com/apstndb/spanalyzer/schema"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

type profilePreflight struct {
	Version         string   `json:"version"`
	DDL             int      `json:"ddl_statements"`
	Seed            int      `json:"seed_statements"`
	SchemaAvailable bool     `json:"schema_available"`
	CheckedStrings  int      `json:"bounded_string_literals"`
	Warnings        []string `json:"warnings,omitempty"`
}

// PreflightProfile checks local files without resolving a runtime or a database.
func PreflightProfile(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("spanalyzer profile preflight", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage of spanalyzer profile preflight: (--fixture fixture.json | --ddl schema.sql)")
		fs.PrintDefaults()
	}
	fixture := fs.String("fixture", "", "inline-DDL v1alpha1 fixture with seed or seed_commits")
	file := fs.String("ddl", "", "standalone SQL DDL file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 || (*fixture == "") == (*file == "") {
		fs.Usage()
		return 2
	}
	var result profilePreflight
	var err error
	if *fixture != "" {
		var f preparedProfileFixture
		f, err = readProfileFixture(*fixture, false)
		result = f.preflight
	} else {
		var script profileSchemaDDL
		if script, err = readProfileSchemaDDL("--ddl", *file); err == nil {
			result, err = checkProfileSchema(script.statements, nil)
		}
	}
	if err != nil {
		// Parser errors may quote the source text. Only disclose static diagnostics.
		var problem *profilePreflightError
		if errors.As(err, &problem) {
			_, _ = fmt.Fprintln(stderr, "error:", problem)
		} else {
			_, _ = fmt.Fprintln(stderr, "error: cannot read or parse input as PROFILE fixture or DDL")
		}
		return 1
	}
	if err = json.NewEncoder(stdout).Encode(result); err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

type profilePreflightError struct{ message string }

func (e *profilePreflightError) Error() string { return "PROFILE preflight: " + e.message }

func preflightError(format string, args ...any) error {
	return &profilePreflightError{fmt.Sprintf(format, args...)}
}

// The schema projection is intentionally partial. Keep accepted runtime-only
// DDL usable and report when the local model could not be constructed.
func checkProfileSchema(ddls []string, commits [][]spanner.Statement) (profilePreflight, error) {
	out := profilePreflight{Version: "v1alpha1", DDL: len(ddls)}
	for _, batch := range commits {
		out.Seed += len(batch)
	}
	sql := strings.Join(ddls, "\n;\n")
	model, err := ddl.Parse("", sql)
	if err != nil {
		return out, nil
	}
	out.SchemaAvailable = true
	tables := map[string]schema.Table{}
	for _, name := range model.TableNames() {
		t, _ := model.Table(name)
		tables[strings.ToLower(name)] = t
	}
	for _, name := range model.IndexNames() {
		idx, _ := model.Index(name)
		t := tables[strings.ToLower(idx.Table)]
		for _, col := range idx.StoredColumns {
			if slices.ContainsFunc(t.PrimaryKey, func(k schema.Key) bool { return strings.EqualFold(k.Name, col) }) {
				return out, preflightError("index %s STORING includes primary key column %s", idx.Name, col)
			}
		}
	}
	// Snapshot columns describe expressions but not whether they are STORED.
	stmts, err := catalogmodel.ParseScript("", sql)
	if err != nil {
		return out, err
	}
	for i, stmt := range stmts {
		var table *ast.Path
		var columns []*ast.ColumnDef
		switch d := stmt.(type) {
		case *ast.CreateTable:
			table, columns = d.Name, d.Columns
		case *ast.AlterTable:
			if add, ok := d.TableAlteration.(*ast.AddColumn); ok {
				table, columns = d.Name, []*ast.ColumnDef{add.Column}
			}
		}
		if table == nil {
			continue
		}
		t := tables[profileTableKey(table)]
		for _, c := range columns {
			g, ok := c.DefaultSemantics.(*ast.GeneratedColumnExpr)
			if !ok || g.Stored.Invalid() {
				continue
			}
			if ref := commitTimestampRef(t, g.Expr); ref != "" {
				return out, preflightError("ddl %d STORED column %s references allow_commit_timestamp column %s", i+1, c.Name.Name, ref)
			}
		}
	}
	for i, batch := range commits {
		for j, s := range batch {
			stmt, _, err := sqlinspect.ParseWithIntervalOperands("", s.SQL, memefish.ParseDML)
			if err != nil {
				return out, err
			}
			if err := out.checkSeed(tables, stmt, i+1, j+1); err != nil {
				return out, preflightError("seed commit %d statement %d: %s", i+1, j+1, err)
			}
		}
	}
	return out, nil
}

func profileTableKey(p *ast.Path) string {
	return strings.ToLower(catalogmodel.ObjectNameFromPath(p).String())
}

// Follow only value expressions. In particular, skip function paths, field
// labels, type names, and scoped names inside lambdas and subqueries.
func commitTimestampRef(t schema.Table, expr ast.Expr) string {
	var ref string
	var visit func(ast.Node) bool
	visit = func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.Ident:
			for _, c := range t.Columns {
				if c.AllowCommitTimestamp && strings.EqualFold(c.Name, v.Name) {
					ref = c.Name
					break
				}
			}
		case *ast.ExtractExpr:
			ast.Inspect(v.Expr, visit)
		case *ast.NamedArg:
			ast.Inspect(v.Value, visit)
		case *ast.CallExpr, *ast.ExprArg, *ast.ParenExpr, *ast.CastExpr, *ast.UnaryExpr, *ast.BinaryExpr, *ast.BetweenExpr, *ast.IsNullExpr, *ast.IfExpr, *ast.CaseExpr, *ast.CaseWhen, *ast.CaseElse:
			return true
		}
		return false
	}
	ast.Inspect(expr, visit)
	return ref
}

func (out *profilePreflight) checkSeed(tables map[string]schema.Table, stmt ast.DML, commit, position int) error {
	// An UPDATE matching no rows or an ignored duplicate can succeed. Only
	// block a seed when the overlong literal must be written.
	warn := func(err error) {
		out.Warnings = append(out.Warnings, fmt.Sprintf("seed commit %d statement %d if applied: %s", commit, position, err))
	}
	switch d := stmt.(type) {
	case *ast.Insert:
		input, ok := d.Input.(*ast.ValuesInput)
		if !ok {
			return nil
		}
		t := tables[profileTableKey(d.TableName)]
		for r, row := range input.Rows {
			if len(row.Exprs) != len(d.Columns) {
				continue
			}
			for i, def := range row.Exprs {
				if err := out.checkLiteral(t, d.Columns[i].Name, def.Expr); err != nil {
					err = fmt.Errorf("row %d: %w", r+1, err)
					if d.InsertOrType != ast.InsertOrTypeIgnore && d.OnConflict == nil {
						return err
					}
					warn(err)
				}
			}
		}
	case *ast.Update:
		t := tables[profileTableKey(d.TableName)]
		for _, item := range d.Updates {
			set, ok := item.(*ast.UpdateItemSetValue)
			if !ok || len(set.Path) != 1 {
				continue
			}
			if err := out.checkLiteral(t, set.Path[0].Name, set.DefaultExpr.Expr); err != nil {
				warn(err)
			}
		}
	}
	return nil
}

func (out *profilePreflight) checkLiteral(t schema.Table, name string, e ast.Expr) error {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			break
		}
		e = p.Expr
	}
	lit, ok := e.(*ast.StringLiteral)
	if !ok {
		return nil
	}
	for _, c := range t.Columns {
		if !strings.EqualFold(c.Name, name) || c.Type.GetCode() != spannerpb.TypeCode_STRING || c.Length == nil {
			continue
		}
		out.CheckedStrings++
		if n := utf8.RuneCountInString(lit.Value); int64(n) > *c.Length {
			return fmt.Errorf("%s.%s has %d characters, exceeds STRING(%d)", t.Name, c.Name, n, *c.Length)
		}
	}
	return nil
}
