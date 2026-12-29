package querycli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/internal/sqlinspect"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

// Observe keeps offline input, fixed system queries and user-supplied PLAN
// requests separate. No write-capable handle crosses the adapter boundary.
func Observe(action string, args []string, in io.Reader, out, diag io.Writer) int {
	return runObserve(action, args, in, out, diag, nil, openObservation)
}

type observationReader struct {
	read  observationRead
	plan  func(context.Context, spanner.Statement) (*spannerpb.QueryPlan, error)
	close func()
}

func openObservation(ctx context.Context, database, role string) (observationReader, error) {
	client, err := spanner.NewClientWithConfig(ctx, database, spanner.ClientConfig{
		DatabaseRole:         role,
		DisableNativeMetrics: true,
		QueryOptions:         spanner.QueryOptions{Priority: spannerpb.RequestOptions_PRIORITY_LOW},
	})
	if err != nil {
		return observationReader{}, err
	}
	tx := client.ReadOnlyTransaction()
	return observationReader{
		read: func(ctx context.Context, stmt spanner.Statement, each func(*spanner.Row) error) error {
			return tx.QueryWithOptions(ctx, stmt, spanner.QueryOptions{Priority: spannerpb.RequestOptions_PRIORITY_LOW, RequestTag: "spanalyzer-observe"}).Do(each)
		},
		plan:  tx.AnalyzeQuery,
		close: func() { tx.Close(); client.Close() },
	}, nil
}

var observationDatabase = regexp.MustCompile(`^projects/[A-Za-z0-9._:-]+/instances/[A-Za-z0-9._-]+/databases/[A-Za-z0-9._-]+$`)

func runObserve(action string, args []string, in io.Reader, out, diag io.Writer, probe *MaskProbe, open func(context.Context, string, string) (observationReader, error)) int {
	fs := flag.NewFlagSet("spanalyzer observe "+action, flag.ContinueOnError)
	// Flag parser diagnostics echo unknown arguments, including pasted SQL.
	fs.SetOutput(io.Discard)
	opt := observeOptions{probe: probe}
	var input, format, end, role string
	if action != "mask" {
		fs.StringVar(&opt.database, "database", "", "projects/P/instances/I/databases/D (read-only GoogleSQL connection)")
		fs.Func("database-role", "use this database role on all reads, with no fallback", func(s string) error {
			// An explicitly empty role would silently use the default privileges.
			if role != "" || !observationName.MatchString(s) || strings.Contains(s, ".") {
				return errors.New("expected one database role identifier")
			}
			role = s
			return nil
		})
	}
	var maskSet bool
	if action == "mask" || action == "capture" {
		fs.Func("sql-mask", "strict (default) or structural (also show TRUE, FALSE and NULL in SQL). Both retain quoted and unquoted identifiers", func(s string) error {
			if maskSet || s != "strict" && s != string(structuralMask) {
				return errors.New("expected one SQL mask mode")
			}
			maskSet = true
			if s == string(structuralMask) {
				opt.mask = structuralMask
			}
			return nil
		})
	}
	switch action {
	case "mask":
		fs.StringVar(&input, "input", "", "local GoogleSQL or JSON file, or - for stdin")
		fs.StringVar(&format, "format", "sql", "sql (GoogleSQL only; other dialects can expose literals) or profile (Spanner plan or profile JSON)")
	case "plan":
		fs.StringVar(&input, "input", "", "local JSON with sql and typed bindings, or - for stdin (SELECT PLAN only)")
	case "capture":
		fs.StringVar(&opt.interval, "interval", "10minute", "six closed buckets of minute, 10minute or hour statistics")
		fs.IntVar(&opt.limit, "limit", 20, "row limit per TOP table across the window (1-100)")
		fs.StringVar(&end, "end", "", "inclusive RFC3339 bucket boundary (default last closed boundary)")
	default:
		return 2
	}
	usage := func(w io.Writer) {
		fs.SetOutput(w)
		_, _ = fmt.Fprintf(w, "Usage of %s:\nMasked output retains identifiers. Review before sharing.\n", fs.Name())
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		usage(out)
		return 0
	} else if err != nil || fs.NArg() != 0 || action != "mask" && !observationDatabase.MatchString(opt.database) {
		usage(diag)
		return 2
	}
	if maskSet && action == "mask" && format != "sql" {
		usage(diag)
		return 2
	}
	fail := func(s string) int { _, _ = fmt.Fprintln(diag, "error:", s); return 1 }
	emit := func(body any) int {
		if json.NewEncoder(out).Encode(body) != nil {
			return fail("writing output failed")
		}
		return 0
	}
	var stmt spanner.Statement
	if action == "capture" {
		opt.interval = strings.ToUpper(opt.interval)
		step := observationStep(opt.interval)
		if step == 0 || opt.limit < 1 || opt.limit > 100 {
			usage(diag)
			return 2
		}
		if end != "" {
			when, err := time.Parse(time.RFC3339Nano, end)
			if err != nil || when.IsZero() || !when.Equal(when.Truncate(step)) {
				usage(diag)
				return 2
			}
			opt.end = when.UTC()
		}
	} else {
		if input == "" || action == "mask" && format != "sql" && format != "profile" {
			usage(diag)
			return 2
		}
		data, err := observationInput(in, input)
		if err != nil {
			return fail("expected nonempty input of at most 8 MiB")
		}
		if action == "mask" {
			if format == "sql" {
				return emit(opt.maskText(string(data), false))
			}
			result, err := maskProfile(data)
			if err != nil {
				return fail("expected Spanner JSON containing a valid plan")
			}
			return emit(result)
		}
		stmt, err = observeStatement(data)
		if err != nil {
			return fail("expected one non-locking GoogleSQL SELECT and matching typed bindings")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	db, err := open(ctx, opt.database, role)
	if err != nil {
		return fail("opening database failed (" + spanner.ErrCode(err).String() + ")")
	}
	defer db.close()
	now, err := observeDialect(ctx, db.read)
	if err != nil {
		return fail("GoogleSQL dialect not confirmed (" + spanner.ErrCode(err).String() + ")")
	}
	if action == "plan" {
		p, err := db.plan(ctx, stmt)
		if err != nil {
			return fail("SELECT PLAN failed (" + spanner.ErrCode(err).String() + ")")
		}
		result, err := projectStats(&spannerpb.ResultSetStats{QueryPlan: p})
		if err != nil {
			return fail("no usable plan returned")
		}
		return emit(result)
	}
	result, err := captureObservation(ctx, opt, now, db.read)
	if errors.Is(err, errObservationWindow) {
		return fail(errObservationWindow.Error())
	}
	if err != nil {
		return fail("invalid capture options")
	}
	if code := emit(result); code != 0 {
		return code
	}
	if result.failed() {
		return fail("incomplete capture, see section status")
	}
	return 0
}

func observationInput(in io.Reader, path string) ([]byte, error) {
	return boundedObservationInput(in, path, maxObservationBytes)
}

func boundedObservationInput(in io.Reader, path string, limit int) ([]byte, error) {
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer func() { _ = file.Close() }()
		in = file
	}
	data, err := io.ReadAll(io.LimitReader(in, int64(limit)+1))
	if err != nil || len(data) == 0 || len(data) > limit {
		return nil, errors.New("invalid input")
	}
	return data, nil
}

func observeStatement(data []byte) (spanner.Statement, error) {
	return checkedObservation(data, 0)
}

func checkedObservation(data []byte, slots int) (spanner.Statement, error) {
	var input struct {
		SQL      string          `json:"sql"`
		Bindings profileBindings `json:"bindings"`
	}
	invalid := errors.New("invalid SELECT input")
	if decodeStrictJSON(data, &input) != nil || input.Bindings == nil {
		return spanner.Statement{}, invalid
	}
	stmts, _, err := sqlinspect.ParseWithIntervalOperands("", input.SQL, memefish.ParseStatements)
	if err != nil || len(stmts) != 1 || !isProfileQuery(stmts[0]) {
		return spanner.Statement{}, invalid
	}
	if slots > 0 && maskedOrdinal(stmts[0], slots) {
		return spanner.Statement{}, invalid
	}
	selectSeen := false
	for n := range ast.Preorder(stmts[0]) {
		switch n := n.(type) {
		case *ast.Select:
			selectSeen = true
		case *ast.ForUpdate:
			return spanner.Statement{}, invalid
		case *ast.HintRecord:
			for _, id := range n.Key.Idents {
				if strings.EqualFold(id.Name, "LOCK_SCANNED_RANGES") {
					return spanner.Statement{}, invalid
				}
			}
		}
	}
	var params boundParameters
	binds, err := params.prepare(input.Bindings)
	if !selectSeen || err != nil || profilecheck.CheckSQLBindings(input.SQL, binds) != nil {
		return spanner.Statement{}, invalid
	}
	return spanner.Statement{SQL: input.SQL, Params: params.params}, nil
}
