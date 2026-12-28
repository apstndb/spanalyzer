package querycli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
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
	// flag includes the offending argument in parse errors. Show only static diagnostics and usage
	// on invalid options so even duplicate file paths stay private.
	fs.SetOutput(io.Discard)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage of spanalyzer profile preflight: (--fixture fixture.json [--ddl base.sql] | --ddl base.sql) [--phase-ddl add.sql ...]")
		fs.SetOutput(stderr)
		fs.PrintDefaults()
	}
	single := func(dst *string) func(string) error {
		return func(path string) error {
			if *dst != "" || strings.TrimSpace(path) == "" {
				return errors.New("expected one file path")
			}
			*dst = path
			return nil
		}
	}
	var fixture, file string
	var phases profilePhaseFlags
	fs.Func("fixture", "v1alpha1 fixture with seed or seed_commits and inline ddl unless --ddl supplies it", single(&fixture))
	fs.Func("ddl", "base DDL file, alone or with a seed-only --fixture", single(&file))
	fs.Func("phase-ddl", "cumulative additive DDL file or :analyze (no DDL), repeatable in order", phases.addPath)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		_, _ = fmt.Fprintln(stderr, "error: invalid or repeated option, expected one nonempty path per option")
		return 2
	}
	if fs.NArg() != 0 || (fixture == "" && file == "") {
		_, _ = fmt.Fprintln(stderr, "error: expected --fixture or --ddl and no positional arguments")
		fs.Usage()
		return 2
	}
	result, err := preflightProfileInputs(fixture, file, phases)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error: PROFILE preflight:", preflightDiagnostic(err, "cannot read or parse input as DDL"))
		return 1
	}
	if err = json.NewEncoder(stdout).Encode(result); err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

func preflightProfileInputs(fixture, file string, phases profilePhaseFlags) (profilePreflight, error) {
	var f preparedProfileFixture
	var err error
	if fixture != "" {
		f, err = readProfileFixture(fixture, file != "")
		if err != nil {
			return profilePreflight{}, preflightError("%s", preflightDiagnostic(err, "invalid PROFILE fixture (expected v1alpha1, seed or seed_commits, and inline ddl unless --ddl is set)"))
		}
	}
	if file != "" {
		script, err := readProfileSchemaDDL("--ddl", file)
		if err != nil {
			return profilePreflight{}, err
		}
		f.DDL = script.statements
		if f.preflight, err = checkProfileSchema(f.DDL, f.commits); err != nil {
			return profilePreflight{}, err
		}
	}
	plan, err := phases.readPlan()
	if err != nil {
		return profilePreflight{}, err
	}
	return plan.checkDDL(f)
}

// Parser and I/O errors can include SQL, literal values and paths. Only
// forward diagnostics constructed by these static checks.
func preflightDiagnostic(err error, fallback string) string {
	if problem, ok := errors.AsType[*profilePreflightError](err); ok {
		return problem.message
	}
	if _, ok := errors.AsType[*os.PathError](err); ok {
		return "cannot read preflight input file"
	}
	return fallback
}

// Only the offline command prints message. Live comparisons keep the
// underlying file and parser diagnostics and support errors.Is and errors.As.
type profilePreflightError struct {
	message string
	cause   error
}

func (e *profilePreflightError) Unwrap() error { return e.cause }

func phaseInputError(where string, err error, fallback string) error {
	return &profilePreflightError{
		message: where + ": " + preflightDiagnostic(err, fallback),
		cause:   fmt.Errorf("%s: %w", where, err),
	}
}

func (e *profilePreflightError) Error() string {
	if e.cause != nil {
		return e.cause.Error()
	}
	return "PROFILE preflight: " + e.message
}

func preflightError(format string, args ...any) error {
	return &profilePreflightError{message: fmt.Sprintf(format, args...)}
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
		out.Warnings = append(out.Warnings, "schema-dependent checks skipped because the local model could not resolve this DDL. Check for missing base tables or columns, or for unsupported DDL.")
		return out, nil
	}
	out.SchemaAvailable = true
	tables := map[string]schema.Table{}
	for _, name := range model.TableNames() {
		t, _ := model.Table(name)
		tables[strings.ToLower(name)] = t
	}
	// The snapshot exposes canonical names only. A seed may also write
	// through a synonym in the same schema.
	if len(commits) > 0 {
		catalog, err := catalogmodel.ForAnalysis(model)
		if err != nil {
			return out, err
		}
		for name, table := range catalog.Tables {
			prefix := name[:strings.LastIndex(name, ".")+1]
			for _, synonym := range table.Synonyms {
				tables[strings.ToLower(prefix+synonym)] = tables[strings.ToLower(name)]
			}
		}
	}
	for _, name := range model.IndexNames() {
		idx, _ := model.Index(name)
		t := tables[strings.ToLower(idx.Table)]
		for _, col := range idx.StoredColumns {
			if slices.ContainsFunc(t.PrimaryKey, func(k schema.Key) bool { return strings.EqualFold(k.Name, col) }) {
				return out, preflightError("index %s STORING includes primary key column %s", idx.Name, col)
			}
			if slices.ContainsFunc(idx.Keys, func(k schema.Key) bool { return k.Expression == "" && strings.EqualFold(k.Name, col) }) {
				return out, preflightError("index %s STORING includes index key column %s", idx.Name, col)
			}
		}
	}
	if err := checkStoredColumns(sql); err != nil {
		return out, err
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

// Resolve STORED dependencies at the definition, not against the final
// table. A migration may drop a generated column before enabling commit
// timestamps, or replace the table with another using the same name.
func checkStoredColumns(sql string) error {
	stmts, err := catalogmodel.ParseScript("", sql)
	if err != nil {
		return err
	}
	catalog, err := catalogmodel.BuildForAnalysis("", "")
	if err != nil {
		return err
	}
	for i, stmt := range stmts {
		var name string
		var columns []*ast.ColumnDef
		switch d := stmt.(type) {
		case *ast.CreateTable:
			name = catalogmodel.ObjectNameFromPath(d.Name).String()
			if catalog.Tables[name] == nil {
				columns = d.Columns
			}
		case *ast.AlterTable:
			name = catalogmodel.ObjectNameFromPath(d.Name).String()
			if add, ok := d.TableAlteration.(*ast.AddColumn); ok && catalog.Tables[name] != nil {
				if prev, _ := catalog.Tables[name].Column(add.Column.Name.Name); prev == nil {
					columns = []*ast.ColumnDef{add.Column}
				}
			}
		case *ast.DropTable, *ast.RenameTable:
		default:
			continue
		}
		if err := catalog.ApplyDDL(stmt); err != nil {
			// Do not veto runtime-only schema changes on an incomplete model.
			return nil
		}
		t := catalog.Tables[name]
		if t == nil {
			continue
		}
		for _, c := range columns {
			g, ok := c.DefaultSemantics.(*ast.GeneratedColumnExpr)
			if !ok || g.Stored.Invalid() {
				continue
			}
			if ref := commitTimestampRef(t, g.Expr); ref != "" {
				return preflightError("ddl %d STORED column %s references allow_commit_timestamp column %s", i+1, c.Name.Name, ref)
			}
		}
	}
	return nil
}

func profileTableKey(p *ast.Path) string {
	return strings.ToLower(catalogmodel.ObjectNameFromPath(p).String())
}

// Follow only value expressions. In particular, skip function paths, field
// labels, type names, and scoped names inside lambdas and subqueries.
func commitTimestampRef(t *catalogmodel.Table, expr ast.Expr) string {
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
		case *ast.CallExpr:
			// TRUNC and DIFF date parts are identifiers in the syntax tree
			// even if a column happens to have the same spelling.
			part := -1
			switch strings.ToUpper(v.Func.SQL()) {
			case "DATE_TRUNC", "DATETIME_TRUNC", "TIME_TRUNC", "TIMESTAMP_TRUNC", "LAST_DAY":
				part = 1
			case "DATE_DIFF", "DATETIME_DIFF", "TIME_DIFF", "TIMESTAMP_DIFF":
				part = 2
			}
			for i, arg := range v.Args {
				if i != part {
					ast.Inspect(arg, visit)
				}
			}
			for _, arg := range v.NamedArgs {
				ast.Inspect(arg.Value, visit)
			}
		case *ast.ExprArg, *ast.ParenExpr, *ast.CastExpr, *ast.UnaryExpr, *ast.BinaryExpr, *ast.BetweenExpr, *ast.IsNullExpr, *ast.IfExpr, *ast.CaseExpr, *ast.CaseWhen, *ast.CaseElse:
			return true
		}
		return false
	}
	ast.Inspect(expr, visit)
	return ref
}

func (out *profilePreflight) checkSeed(tables map[string]schema.Table, stmt ast.DML, commit, position int) error {
	var target *ast.Path
	switch d := stmt.(type) {
	case *ast.Insert:
		target = d.TableName
	case *ast.Update:
		target = d.TableName
	case *ast.Delete:
		target = d.TableName
	default:
		return nil
	}
	t, ok := tables[profileTableKey(target)]
	if !ok {
		return errors.New("unknown table in the base schema")
	}
	// A column added in a later phase cannot be a seed target. Resolve only
	// explicit top-level writes, leaving expressions and nested paths alone.
	hasColumn := func(name string) bool {
		return slices.ContainsFunc(t.Columns, func(c schema.Column) bool { return strings.EqualFold(c.Name, name) })
	}
	// An UPDATE matching no rows or an ignored duplicate can succeed. Only
	// block a seed when the overlong literal must be written.
	warn := func(err error) {
		out.Warnings = append(out.Warnings, fmt.Sprintf("seed commit %d statement %d if applied: %s", commit, position, err))
	}
	switch d := stmt.(type) {
	case *ast.Insert:
		for i, col := range d.Columns {
			if !hasColumn(col.Name) {
				return fmt.Errorf("unknown column at INSERT position %d in the base schema", i+1)
			}
		}
		input, ok := d.Input.(*ast.ValuesInput)
		if !ok || len(d.Columns) == 0 {
			return nil
		}
		for r, row := range input.Rows {
			if len(row.Exprs) != len(d.Columns) {
				return fmt.Errorf("row %d has %d values for %d columns", r+1, len(row.Exprs), len(d.Columns))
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
		for _, item := range d.Updates {
			set, ok := item.(*ast.UpdateItemSetValue)
			if !ok || len(set.Path) != 1 {
				continue
			}
			if !hasColumn(set.Path[0].Name) {
				return errors.New("unknown UPDATE column in the base schema")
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
