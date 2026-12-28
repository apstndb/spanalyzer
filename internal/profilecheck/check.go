// Package profilecheck validates captured and live Spanner execution evidence.
// It contains no runtime selection, file I/O or reporting policy.
package profilecheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/sqlinspect"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/cloudspannerecosystem/memefish/token"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// Metadata absent from a Spanner ResultSet is supplied by the capture producer.
type Capture struct {
	Version string `json:"version"`
	CaseID  string `json:"case_id"`
	SQL     string `json:"sql"`
	// ExecutionSQL is the exact statement text sent to Spanner when it
	// differs from the SQL that identifies the case.
	ExecutionSQL  string          `json:"execution_sql,omitempty"`
	Mode          string          `json:"mode"`
	Complete      bool            `json:"complete"`
	FixtureSHA256 string          `json:"fixture_sha256,omitempty"`
	Bindings      Bindings        `json:"bindings"`
	ResultSet     json.RawMessage `json:"result_set"`
}

type Bindings map[string]struct {
	Type  json.RawMessage `json:"type"`
	Value json.RawMessage `json:"value"`
}

const profileDMLWarning = "DML profiles match only on the exact affected-row count under the same bindings; " +
	"which rows changed, the written values and the statements' effects are not compared. " +
	"Each PROFILE executed the DML; the capture producer must isolate or roll back its writes."

const profileReturningWarning = "Returning DML profiles match on the exact affected-row count and the THEN RETURN rows " +
	"under the same bindings; written values outside the returned columns are not compared. " +
	"Each PROFILE executed the DML; the capture producer must isolate or roll back its writes."

const profileRowsReturnedWarning = "queryStats.rows_returned is 0 although the returning DML returned rows " +
	"(observed on Spanner Omni 2026.r4-lts.3); the returned rows were checked against the exact affected-row count instead."

type Decoded struct {
	Capture Capture
	Result  spannerpb.ResultSet
	binds   map[string]Bind
	// dml is the verb (INSERT, UPDATE or DELETE) of a DML capture with an
	// exact row count; it is empty for a query.
	DML      string
	Affected int64
	// returning marks DML with THEN RETURN; its rows are compared like a
	// query's and their count equals affected.
	Returning bool
	// rowsReturned is the queryStats.rows_returned receipt for returning DML.
	RowsReturned string
}

// PartialStats reports an explicit server indication that statistics cover
// only the last attempt. It says nothing about the completeness of client rows.
func (p *Decoded) PartialStats() bool {
	flag := p.Result.GetStats().GetQueryStats().GetFields()["statistics_since_last_restart"]
	return flag.GetBoolValue() || flag.GetStringValue() == "true"
}

type Bind struct {
	Type *spannerpb.Type
	wire string
}

// encoding/json accepts duplicate fields. Keep the case-folding rules of
// the capture and manifest envelopes so they cannot hide conflicting inputs.
func ObjectFields(data []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok != json.Delim('{') {
		return nil, errors.New("expected PROFILE JSON object")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		// encoding/json also folds the long s to ASCII s. ToLower alone
		// misses that alias, allowing a second seed_commits to overwrite
		// the validated value or a commit group to be silently skipped.
		name := strings.ReplaceAll(strings.ToLower(tok.(string)), "\u017f", "s")
		if _, exists := fields[name]; exists {
			return nil, fmt.Errorf("duplicate field or binding %q", name)
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		fields[name] = raw
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("expected one PROFILE JSON document")
	}
	return fields, nil
}

func ValidateCaptureKeys(data []byte) error {
	fields, err := ObjectFields(data)
	if err != nil {
		return err
	}
	if raw, ok := fields["bindings"]; ok {
		bindings, err := ObjectFields(raw)
		if err != nil {
			return err
		}
		for _, binding := range bindings {
			if _, err := ObjectFields(binding); err != nil {
				return err
			}
		}
	}
	return nil
}

// Statistics are open-ended protobuf Structs. Only scalar metric values
// establish that a measurement exists; nulls and containers carry no total.
func Metric(v *structpb.Value) *structpb.Value {
	switch x := v.GetKind().(type) {
	case *structpb.Value_NumberValue:
		return v
	case *structpb.Value_StringValue:
		if strings.TrimSpace(x.StringValue) != "" {
			return v
		}
	}
	return nil
}

// Decode validates one complete v1alpha1 JSON capture.
func Decode(data []byte) (*Decoded, error) {
	if err := ValidateCaptureKeys(data); err != nil {
		return nil, err
	}
	p := new(Decoded)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p.Capture); err != nil {
		return nil, fmt.Errorf("invalid capture envelope: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("expected one capture document")
	}
	if err := protojson.Unmarshal(p.Capture.ResultSet, &p.Result); err != nil {
		return nil, errors.New("invalid Spanner ResultSet JSON")
	}
	return Validate(p)
}

func HasMeasurements(stats *spannerpb.ResultSetStats) bool {
	queryStats := stats.GetQueryStats().GetFields()
	nodes := stats.GetQueryPlan().GetPlanNodes()
	// PLAN artifacts may carry query text and optimizer metadata alone.
	hasStats := false
	for _, key := range []string{"elapsed_time", "cpu_time", "rows_returned", "rows_scanned"} {
		hasStats = hasStats || Metric(queryStats[key]) != nil
	}
	for _, n := range nodes {
		fields := n.GetExecutionStats().GetFields()
		for _, stat := range fields {
			hasStats = hasStats || Metric(stat) != nil || Metric(stat.GetStructValue().GetFields()["total"]) != nil
		}
		hasStats = hasStats || Metric(fields["execution_summary"].GetStructValue().GetFields()["num_executions"]) != nil
	}
	return hasStats
}

// Validate takes a fresh decoded result and checks the declared workload against it.
func Validate(p *Decoded) (*Decoded, error) {
	c := p.Capture
	if c.Version != "v1alpha1" || strings.TrimSpace(c.CaseID) == "" || strings.TrimSpace(c.SQL) == "" || c.Mode != "PROFILE" || !c.Complete || c.Bindings == nil {
		return nil, errors.New("expected v1alpha1, case_id, SQL, explicit bindings and a complete PROFILE capture")
	}
	if c.FixtureSHA256 != "" && !IsDigest(c.FixtureSHA256) {
		return nil, errors.New("invalid fixture_sha256")
	}
	executed := c.SQL
	if c.ExecutionSQL != "" {
		if strings.TrimSpace(c.ExecutionSQL) == "" {
			return nil, errors.New("empty execution_sql")
		}
		executed = c.ExecutionSQL
	}
	verb, err := DMLVerb(executed)
	if err != nil {
		return nil, err
	}
	switch count := p.Result.GetStats().GetRowCount().(type) {
	case *spannerpb.ResultSetStats_RowCountExact:
		if verb == "" {
			return nil, errors.New("exact row count on a query capture")
		}
		if count.RowCountExact < 0 {
			return nil, errors.New("negative affected row count")
		}
		p.DML, p.Affected = verb, count.RowCountExact
	case *spannerpb.ResultSetStats_RowCountLowerBound:
		return nil, errors.New("lower-bound row count cannot establish equal DML effects")
	default:
		if verb != "" {
			return nil, errors.New("DML capture is missing its exact affected row count")
		}
	}
	rowType := p.Result.GetMetadata().GetRowType()
	if p.DML != "" {
		returning, err := ThenReturn(executed)
		if err != nil {
			return nil, err
		}
		if returning != (len(rowType.GetFields()) != 0) {
			return nil, errors.New("THEN RETURN and the captured result row type disagree")
		}
		p.Returning = returning
		if !returning {
			if len(p.Result.Rows) != 0 {
				return nil, errors.New("DML without THEN RETURN captured result rows")
			}
			rowType = &spannerpb.StructType{}
		} else if int64(len(p.Result.Rows)) != p.Affected {
			// Each affected row returns one row.
			return nil, fmt.Errorf("returned rows (%d) disagree with the exact affected row count (%d)", len(p.Result.Rows), p.Affected)
		}
	} else if rowType == nil || len(rowType.Fields) == 0 {
		return nil, errors.New("missing result row type")
	}
	for _, f := range rowType.Fields {
		if !ValidType(f.GetType()) {
			return nil, errors.New("incomplete result column type")
		}
	}
	stats := p.Result.GetStats()
	nodes := stats.GetQueryPlan().GetPlanNodes()
	if len(nodes) == 0 {
		return nil, errors.New("missing PROFILE query plan")
	}
	queryStats := stats.GetQueryStats().GetFields()
	if !HasMeasurements(stats) {
		return nil, errors.New("missing PROFILE execution statistics")
	}
	text, hasText := queryStats["query_text"]
	if hasText && text.GetStringValue() != executed {
		return nil, errors.New("captured query_text disagrees with envelope SQL")
	}
	// Only the captured query_text attests what Spanner executed. Without it,
	// a separate execution_sql would be an unverified claim.
	if c.ExecutionSQL != "" && !hasText {
		return nil, errors.New("execution_sql requires the captured query_text")
	}
	if p.Returning {
		p.RowsReturned = "absent"
	}
	if count := queryStats["rows_returned"]; count != nil {
		raw := count.GetStringValue()
		if _, ok := count.Kind.(*structpb.Value_NumberValue); ok {
			raw = strconv.FormatFloat(count.GetNumberValue(), 'f', -1, 64)
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		switch {
		case err == nil && n == int64(len(p.Result.Rows)):
			if p.Returning {
				p.RowsReturned = "consistent"
			}
		// On a complete query stream, a restart can leave a counter for
		// only the final segment. Keep overcounts and DML checks strict.
		case err == nil && p.DML == "" && p.PartialStats() && n >= 0 && n < int64(len(p.Result.Rows)):
			// Validate and compare every captured row below.
		// Omni reports 0 for THEN RETURN rows. The rows still agree with
		// the exact affected-row count checked above.
		case err == nil && n == 0 && p.Returning:
			p.RowsReturned = "reported_zero"
		default:
			return nil, errors.New("rows_returned disagrees with captured rows")
		}
	}
	for _, row := range p.Result.Rows {
		if !validProfileRow(row, rowType) {
			return nil, errors.New("row does not match its declared wire type")
		}
	}
	p.binds = map[string]Bind{}
	for name, b := range c.Bindings {
		key := strings.ToLower(name)
		if _, dup := p.binds[key]; dup {
			return nil, errors.New("duplicate binding name")
		}
		typ := new(spannerpb.Type)
		v := new(structpb.Value)
		if protojson.Unmarshal(b.Type, typ) != nil || !ValidType(typ) || protojson.Unmarshal(b.Value, v) != nil || !ValidValue(v, typ) {
			return nil, fmt.Errorf("invalid typed binding %q", name)
		}
		wire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(v)
		if err != nil {
			return nil, err
		}
		p.binds[key] = Bind{typ, string(wire)}
	}
	if err := CheckSQLBindings(executed, p.binds); err != nil {
		return nil, err
	}
	// The bindings must also be the ones the identifying SQL describes, and
	// both texts must name the same operation (a query or the same DML verb).
	if c.ExecutionSQL != "" {
		if err := CheckSQLBindings(c.SQL, p.binds); err != nil {
			return nil, fmt.Errorf("sql and execution_sql: %w", err)
		}
		identity, err := DMLVerb(c.SQL)
		if err != nil {
			return nil, err
		}
		if identity != verb {
			return nil, fmt.Errorf("sql and execution_sql are different statements (%s, %s)", StatementLabel(identity), StatementLabel(verb))
		}
		if verb != "" {
			returning, err := ThenReturn(c.SQL)
			if err != nil {
				return nil, err
			}
			if returning != p.Returning {
				return nil, errors.New("sql and execution_sql disagree on THEN RETURN")
			}
		}
	}
	return p, nil
}

// DMLVerb returns INSERT, UPDATE or DELETE when that is the first
// keyword after an optional statement hint, and "" otherwise. It cross-checks
// the ResultSet's row count without parsing the whole statement.
func DMLVerb(sql string) (string, error) {
	lex := memefish.Lexer{File: &token.File{Buffer: sql}}
	next := func() error {
		if err := lex.NextToken(); err != nil {
			return errors.New("cannot tokenize capture SQL")
		}
		return nil
	}
	if err := next(); err != nil {
		return "", err
	}
	if lex.Token.Kind == "@" {
		if err := next(); err != nil {
			return "", err
		}
		if lex.Token.Kind != "{" {
			return "", nil
		}
		for depth := 1; depth > 0; {
			if err := next(); err != nil {
				return "", err
			}
			switch lex.Token.Kind {
			case "{":
				depth++
			case "}":
				depth--
			case token.TokenEOF:
				return "", errors.New("unterminated statement hint in capture SQL")
			}
		}
		if err := next(); err != nil {
			return "", err
		}
	}
	for _, keyword := range []string{"INSERT", "UPDATE", "DELETE"} {
		if lex.Token.IsKeywordLike(keyword) {
			return keyword, nil
		}
	}
	return "", nil
}

// ThenReturn reports whether a DML statement has a THEN RETURN clause.
func ThenReturn(sql string) (bool, error) {
	stmt, _, err := sqlinspect.ParseWithIntervalOperands("", sql, memefish.ParseStatement)
	if err != nil {
		return false, errors.New("cannot parse capture DML to check THEN RETURN")
	}
	switch s := stmt.(type) {
	case *ast.Insert:
		return s.ThenReturn != nil, nil
	case *ast.Update:
		return s.ThenReturn != nil, nil
	case *ast.Delete:
		return s.ThenReturn != nil, nil
	}
	return false, errors.New("capture DML is not an INSERT, UPDATE or DELETE statement")
}

func StatementLabel(verb string) string {
	if verb == "" {
		return "query"
	}
	return verb
}

func IsDigest(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}

func CheckSQLBindings(sql string, binds map[string]Bind) error {
	lex := memefish.Lexer{File: &token.File{Buffer: sql}}
	used := map[string]bool{}
	for {
		if err := lex.NextToken(); err != nil {
			return errors.New("cannot tokenize capture SQL")
		}
		if lex.Token.Kind == token.TokenEOF {
			break
		}
		if lex.Token.Kind == token.TokenParam {
			used[strings.ToLower(lex.Token.AsString)] = true
		}
	}
	if len(used) != len(binds) {
		return errors.New("SQL parameters and supplied bindings differ")
	}
	for key := range used {
		if _, ok := binds[key]; !ok {
			return errors.New("SQL parameter has no supplied binding")
		}
	}
	return nil
}

func ValidType(t *spannerpb.Type) bool {
	if t.GetCode() == spannerpb.TypeCode_TYPE_CODE_UNSPECIFIED {
		return false
	}
	if _, ok := spannerpb.TypeCode_name[int32(t.Code)]; !ok {
		return false
	}
	switch t.Code {
	case spannerpb.TypeCode_ARRAY:
		return ValidType(t.ArrayElementType)
	case spannerpb.TypeCode_STRUCT:
		if t.StructType == nil {
			return false
		}
		for _, f := range t.StructType.Fields {
			if !ValidType(f.GetType()) {
				return false
			}
		}
	case spannerpb.TypeCode_PROTO, spannerpb.TypeCode_ENUM:
		return t.ProtoTypeFqn != ""
	}
	return true
}

func validProfileRow(row *structpb.ListValue, t *spannerpb.StructType) bool {
	if row == nil || len(row.Values) != len(t.Fields) {
		return false
	}
	for i, v := range row.Values {
		if !ValidValue(v, t.Fields[i].Type) {
			return false
		}
	}
	return true
}

func ValidValue(v *structpb.Value, t *spannerpb.Type) bool {
	switch x := v.GetKind().(type) {
	case *structpb.Value_NullValue:
		return true
	case *structpb.Value_ListValue:
		if t.Code == spannerpb.TypeCode_STRUCT {
			return validProfileRow(x.ListValue, t.StructType)
		}
		if t.Code != spannerpb.TypeCode_ARRAY {
			return false
		}
		for _, item := range x.ListValue.Values {
			if !ValidValue(item, t.ArrayElementType) {
				return false
			}
		}
		return true
	case *structpb.Value_BoolValue:
		return t.Code == spannerpb.TypeCode_BOOL
	case *structpb.Value_NumberValue:
		return t.Code == spannerpb.TypeCode_FLOAT64 || t.Code == spannerpb.TypeCode_FLOAT32
	case *structpb.Value_StringValue:
		switch t.Code {
		case spannerpb.TypeCode_FLOAT32, spannerpb.TypeCode_FLOAT64:
			return x.StringValue == "NaN" || x.StringValue == "Infinity" || x.StringValue == "-Infinity"
		case spannerpb.TypeCode_BOOL, spannerpb.TypeCode_ARRAY, spannerpb.TypeCode_STRUCT:
			return false
		case spannerpb.TypeCode_ENUM:
			_, err := strconv.ParseInt(x.StringValue, 10, 32)
			return err == nil
		case spannerpb.TypeCode_INT64:
			_, err := strconv.ParseInt(x.StringValue, 10, 64)
			return err == nil
		default:
			return true
		}
	}
	return false
}

// Compare rows after checking the common type. Encoding preserves nested
// positions, NULL and wire spellings. Sorting a copy preserves multiplicity
// without retaining another map keyed by every row of the candidate.
func RowKeys(rows []*structpb.ListValue) ([]string, error) {
	keys := make([]string, len(rows))
	for i, row := range rows {
		data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(row)
		if err != nil {
			return nil, err
		}
		keys[i] = string(data)
	}
	return keys, nil
}

type Evidence struct {
	CaseID string `json:"case_id"`
	// StatementKind is "query" or "dml". Equivalence names what matched:
	// "result_rows" for queries, "affected_row_count_only" for DML and
	// "returned_rows_and_affected_row_count" for DML with THEN RETURN.
	StatementKind string `json:"statement_kind"`
	Equivalence   string `json:"equivalence"`
	ResultRows    int    `json:"result_rows"`
	DistinctRows  int    `json:"distinct_rows"`
	// The row and column comparisons are omitted for DML without THEN RETURN.
	ResultMultisetEqual *bool    `json:"result_multiset_equal,omitempty"`
	OrderedEqual        *bool    `json:"ordered_equal,omitempty"`
	ColumnNamesEqual    *bool    `json:"column_names_equal,omitempty"`
	AffectedRows        *int64   `json:"affected_rows,omitempty"`
	DMLStatement        string   `json:"dml_statement,omitempty"`
	FixtureComparison   string   `json:"fixture_comparison"`
	Warnings            []string `json:"warnings,omitempty"`
}

// Mismatch records the first failed comparison between valid captures.
type Mismatch struct {
	Reason string
	cause  error
}

func (m *Mismatch) Error() string { return m.cause.Error() }

// Compare checks two validated captures. Timing and other performance metrics
// do not participate in the equivalence decision.
func Compare(a, b *Decoded) (Evidence, error) {
	var report Evidence
	if a.Capture.CaseID != b.Capture.CaseID {
		return report, &Mismatch{Reason: "case_id", cause: errors.New("different case_id")}
	}
	if !maps.EqualFunc(a.binds, b.binds, func(x, y Bind) bool { return proto.Equal(x.Type, y.Type) && x.wire == y.wire }) {
		return report, &Mismatch{Reason: "bindings", cause: errors.New("different typed bindings")}
	}
	if (a.DML == "") != (b.DML == "") {
		return report, &Mismatch{Reason: "statement_kind", cause: errors.New("mixed read and write profiles")}
	}
	if a.DML != b.DML {
		return report, &Mismatch{Reason: "dml_verb", cause: fmt.Errorf("different DML statements (baseline %s, candidate %s)", a.DML, b.DML)}
	}
	if a.Returning != b.Returning {
		return report, &Mismatch{Reason: "returning", cause: errors.New("mixed returning (THEN RETURN) and non-returning DML profiles")}
	}
	fixture := "unattested"
	if a.Capture.FixtureSHA256 != "" && b.Capture.FixtureSHA256 != "" {
		fixture = "different"
		if a.Capture.FixtureSHA256 == b.Capture.FixtureSHA256 {
			fixture = "same_digest"
		}
	}
	var affected *int64
	if a.DML != "" {
		if a.Affected != b.Affected {
			return report, &Mismatch{Reason: "affected_rows", cause: fmt.Errorf("different affected row counts (baseline %d, candidate %d)", a.Affected, b.Affected)}
		}
		v := a.Affected
		affected = &v
	}
	if a.DML != "" && !a.Returning {
		return Evidence{
			CaseID: a.Capture.CaseID, StatementKind: "dml", Equivalence: "affected_row_count_only",
			AffectedRows: affected, DMLStatement: a.DML, FixtureComparison: fixture, Warnings: restartWarnings(a, b, []string{profileDMLWarning}),
		}, nil
	}
	// Column names may differ (for example aliases); types and order may not.
	leftFields, rightFields := a.Result.Metadata.RowType.Fields, b.Result.Metadata.RowType.Fields
	if len(leftFields) != len(rightFields) {
		return report, &Mismatch{Reason: "result_type", cause: errors.New("different result row types")}
	}
	namesEqual := true
	for i := range leftFields {
		if !proto.Equal(leftFields[i].GetType(), rightFields[i].GetType()) {
			return report, &Mismatch{Reason: "result_type", cause: errors.New("different result row types")}
		}
		namesEqual = namesEqual && leftFields[i].GetName() == rightFields[i].GetName()
	}
	left, err := RowKeys(a.Result.Rows)
	if err != nil {
		return report, err
	}
	right, err := RowKeys(b.Result.Rows)
	if err != nil {
		return report, err
	}
	ordered := slices.Equal(left, right)
	slices.Sort(left)
	slices.Sort(right)
	if !slices.Equal(left, right) {
		return report, &Mismatch{Reason: "result_multiset", cause: fmt.Errorf("different result row multisets (baseline %d rows, candidate %d rows; duplicate counts included)", len(left), len(right))}
	}
	distinct := len(slices.Compact(left))
	multiset := true
	report = Evidence{
		CaseID: a.Capture.CaseID, StatementKind: "query", Equivalence: "result_rows",
		ResultRows: len(a.Result.Rows), DistinctRows: distinct,
		ResultMultisetEqual: &multiset, OrderedEqual: &ordered, ColumnNamesEqual: &namesEqual,
		FixtureComparison: fixture,
	}
	if a.Returning {
		report.StatementKind, report.Equivalence = "dml", "returned_rows_and_affected_row_count"
		report.AffectedRows, report.DMLStatement = affected, a.DML
		report.Warnings = []string{profileReturningWarning}
		if a.RowsReturned == "reported_zero" || b.RowsReturned == "reported_zero" {
			report.Warnings = append(report.Warnings, profileRowsReturnedWarning)
		}
	}
	report.Warnings = restartWarnings(a, b, report.Warnings)
	return report, nil
}

func restartWarnings(a, b *Decoded, warnings []string) []string {
	if a.PartialStats() || b.PartialStats() {
		return append(warnings, "statistics_since_last_restart is true on at least one side. Server counters cover only the last segment and cannot be compared as whole-query totals.")
	}
	return warnings
}
