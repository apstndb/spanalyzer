package querycli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/cloudspannerecosystem/memefish/token"
)

// ExportObservation is offline. A mask describes tokens, not bind values or
// hint semantics. Never open a database or fill in unknown literal values.
func ExportObservation(args []string, in io.Reader, out, diag io.Writer) int {
	fs := flag.NewFlagSet("spanalyzer observe export", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	input := fs.String("input", "", "observe mask SQL JSON or observe capture JSON, or - for stdin")
	row := fs.Int("row", 0, "one-based query_stats row (required for a capture)")
	target := fs.String("target", "", "plan (v1alpha config) or profile (v1alpha1 workload)")
	ddl := fs.String("ddl", "", "DDL path to record in the plan config, relative to the output config")
	bindings := fs.String("bindings", "", "JSON object of typed sample bindings (values required for PROFILE)")
	replace := fs.Bool("parameterize", false, "substitute @mask1, @mask2, ... for anonymous tokens, which can change results and plans")
	usage := func(w io.Writer) {
		fs.SetOutput(w)
		_, _ = fmt.Fprintln(w, "Usage of spanalyzer observe export:\nOffline sample only. Output includes identifiers and PROFILE sample values.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		usage(out)
		return 0
	} else if err != nil || fs.NArg() != 0 || *row < 0 || *input == "" || (*target != "plan" && *target != "profile") || (*target == "plan") != (*ddl != "") || *ddl == "-" || *bindings == "-" {
		usage(diag)
		return 2
	}
	fail := func(s string) int { _, _ = fmt.Fprintln(diag, "error:", s); return 1 }
	// A capture has three independently bounded sections plus its envelope.
	limit := maxObservationBytes
	if *row > 0 {
		limit = 4 * maxObservationBytes
	}
	data, err := boundedObservationInput(in, *input, limit)
	if err != nil {
		return fail("expected bounded local observation JSON")
	}
	text, ok := selectObservation(data, *row)
	if !ok {
		return fail("expected a complete masked SQL object or a complete GoogleSQL query_stats row selected by --row")
	}
	sql, slots, ok := exportSQL(text, *replace)
	if !ok {
		return fail("cannot export hidden hints, malformed masks or conflicting parameters. Anonymous tokens require --parameterize and typed bindings")
	}
	binds := profileBindings{}
	if *bindings != "" {
		b, err := observationInput(in, *bindings)
		if err != nil || !utf8.Valid(b) || !json.Valid(b) || decodeStrictJSON(b, &binds) != nil || binds == nil {
			return fail("expected typed sample bindings")
		}
	}
	if *target == "plan" {
		for k, b := range binds {
			// Check parameter types and names without requiring sample values. PLAN
			// builds its own placeholder values, independent of the sample.
			if len(b.Value) == 0 {
				b.Value = json.RawMessage("null")
				binds[k] = b
			}
		}
	}
	candidate, err := json.Marshal(struct {
		SQL      string          `json:"sql"`
		Bindings profileBindings `json:"bindings"`
	}{sql, binds})
	if err != nil {
		return fail("invalid sample")
	}
	if _, err := checkedObservation(candidate, slots); err != nil {
		return fail("expected one non-locking GoogleSQL SELECT with matching typed bindings. Masked ordinals and literal-only positions need a manually prepared workload")
	}
	pair := profileWorkloadPair{CaseID: "ObservedSample", Baseline: sql, Candidate: sql, Bindings: binds}
	prepared, err := prepareProfilePair(pair, false)
	if err != nil {
		return fail("unsupported sample bindings or statement")
	}
	var output any
	if *target == "profile" {
		output = profileWorkload{Version: "v1alpha1", Pairs: []profileWorkloadPair{pair}}
	} else {
		params := []querygen.QueryCodegenParam{}
		for _, name := range slices.Sorted(maps.Keys(prepared.types)) {
			typ, ok := exportParamType(prepared.types[name])
			if !ok {
				return fail("unsupported PLAN parameter type. Use plain GoogleSQL scalars or arrays of those scalars")
			}
			params = append(params, querygen.QueryCodegenParam{Name: name, Type: typ})
		}
		// Only emit the fields used by this workflow. A zero-valued full
		// config serializes optional collections as null or [], both
		// invalid for the schema's nonempty arrays.
		query := map[string]any{"name": pair.CaseID, "kind": "sql", "catalog": "app", "sql": sql, "result": map[string]string{"struct": "SampleRow"}}
		if len(params) > 0 {
			query["params"] = params
		}
		output = map[string]any{
			"version":  "v1alpha",
			"go":       map[string]string{"package": "sample", "out": "sample.sql.go"},
			"catalogs": []map[string]string{{"name": "app", "kind": "spanner", "ddl": *ddl}},
			"queries":  []map[string]any{query},
		}
	}
	if slots > 0 {
		_, _ = fmt.Fprintf(diag, "Substituted %d anonymous tokens. Sample SQL can change results and plans.\n", slots)
	}
	if json.NewEncoder(out).Encode(output) != nil {
		return fail("writing output failed")
	}
	return 0
}

type exportText struct {
	Mode       sqlMask `json:"sql_mask"`
	Text       string  `json:"text"`
	Incomplete *bool   `json:"incomplete"`
}

func selectObservation(data []byte, row int) (exportText, bool) {
	var text exportText
	if !utf8.Valid(data) || !json.Valid(data) || rejectDuplicateJSONKeys(data) != nil {
		return text, false
	}
	if row == 0 {
		if decodeStrictJSON(data, &text) != nil {
			return text, false
		}
	} else {
		var source struct {
			Version string `json:"version"`
			Dialect string `json:"dialect"`
			Stats   struct {
				Status string `json:"status"`
				Rows   []struct {
					SQL       exportText `json:"sql"`
					Truncated *bool      `json:"text_truncated"`
				} `json:"rows"`
			} `json:"query_stats"`
		}
		if json.Unmarshal(data, &source) != nil || source.Version != "v1alpha1" || source.Dialect != "GOOGLE_STANDARD_SQL" || !slices.Contains([]string{"ok", "limited", "partial"}, source.Stats.Status) || row > len(source.Stats.Rows) {
			return text, false
		}
		stat := source.Stats.Rows[row-1]
		if stat.Truncated == nil || *stat.Truncated {
			return text, false
		}
		text = stat.SQL
	}
	return text, text.Incomplete != nil && !*text.Incomplete && (text.Mode == "" || text.Mode == structuralMask) && strings.TrimSpace(text.Text) != ""
}

// Use token spans so a question mark in a quoted name stays part of it.
func exportSQL(text exportText, replace bool) (string, int, bool) {
	if masked := text.Mode.text(text.Text, false); masked.Incomplete || masked.Text != text.Text {
		return "", 0, false
	}
	lex := memefish.Lexer{File: &token.File{Buffer: text.Text}}
	var sql strings.Builder
	existing := map[string]bool{}
	last, n := 0, 0
	afterAt := false
	for {
		if lex.NextToken() != nil {
			return "", 0, false
		}
		t := lex.Token
		if t.Kind == token.TokenEOF {
			break
		}
		if afterAt && t.Kind == "{" {
			return "", 0, false
		}
		afterAt = t.Kind == "@"
		switch t.Kind {
		case token.TokenParam:
			existing[strings.ToLower(t.AsString)] = true
		case "?":
			if !replace {
				return "", 0, false
			}
			if int(t.End) < len(text.Text) {
				// Reject ambiguous masks such as ?Alias. Replacing the token
				// in place must not create a longer parameter name.
				next := text.Text[t.End]
				if next == '_' || next >= 'a' && next <= 'z' || next >= 'A' && next <= 'Z' || next >= '0' && next <= '9' {
					return "", 0, false
				}
			}
			n++
			sql.WriteString(text.Text[last:int(t.Pos)])
			sql.WriteString("@mask" + strconv.Itoa(n))
			last = int(t.End)
		}
	}
	for i := 1; i <= n; i++ {
		if existing["mask"+strconv.Itoa(i)] {
			return "", 0, false
		}
	}
	sql.WriteString(text.Text[last:])
	return sql.String(), n, true
}

func exportParamType(t *spannerpb.Type) (string, bool) {
	if t.GetTypeAnnotation() != spannerpb.TypeAnnotationCode_TYPE_ANNOTATION_CODE_UNSPECIFIED || t.GetProtoTypeFqn() != "" || t.GetStructType() != nil {
		return "", false
	}
	if t.GetCode() == spannerpb.TypeCode_ARRAY && t.GetArrayElementType().GetCode() != spannerpb.TypeCode_ARRAY {
		elem, ok := exportParamType(t.GetArrayElementType())
		return "ARRAY<" + elem + ">", ok
	}
	switch t.GetCode() {
	case spannerpb.TypeCode_BOOL, spannerpb.TypeCode_BYTES, spannerpb.TypeCode_DATE, spannerpb.TypeCode_FLOAT32, spannerpb.TypeCode_FLOAT64, spannerpb.TypeCode_INT64, spannerpb.TypeCode_JSON, spannerpb.TypeCode_NUMERIC, spannerpb.TypeCode_STRING, spannerpb.TypeCode_TIMESTAMP:
		return t.Code.String(), t.GetArrayElementType() == nil
	}
	return "", false
}

// A bare integer in an ordering or grouping clause can select a column by
// position. The masked text cannot establish the original ordinal.
func maskedOrdinal(stmt ast.Statement, slots int) bool {
	generated := func(e ast.Expr) bool {
		for {
			switch x := e.(type) {
			case *ast.ParenExpr:
				e = x.Expr
			case *ast.UnaryExpr:
				e = x.Expr
			case *ast.Param:
				suffix, ok := strings.CutPrefix(x.Name, "mask")
				i, err := strconv.Atoi(suffix)
				return ok && err == nil && i > 0 && i <= slots && strconv.Itoa(i) == suffix
			default:
				return false
			}
		}
	}
	for n := range ast.Preorder(stmt) {
		switch n := n.(type) {
		case *ast.GroupBy:
			if slices.ContainsFunc(n.Exprs, generated) {
				return true
			}
		case *ast.OrderByItem:
			if generated(n.Expr) {
				return true
			}
		}
	}
	return false
}
