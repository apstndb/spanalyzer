package querycli

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/cmd/internal/sqlmask"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/char"
	"github.com/cloudspannerecosystem/memefish/token"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

// The zero value preserves the original strict JSON representation.
type sqlMask string

const structuralMask sqlMask = "structural"

type maskedText struct {
	Mode       sqlMask `json:"sql_mask,omitempty"`
	Text       string  `json:"text"`
	Incomplete bool    `json:"incomplete"`
}

// Only GoogleSQL tokens may contribute text. In particular, never recover
// after a lexer error: the next apparent identifier could be inside a string.
// Plan descriptions have a separate, narrower vocabulary than user SQL.
func (mode sqlMask) text(sql string, truncated bool) maskedText {
	if !utf8.ValidString(sql) {
		return maskedText{Mode: mode, Text: "?", Incomplete: true}
	}
	lex := memefish.Lexer{File: &token.File{Buffer: sql}}
	text, incomplete, _ := sqlmask.Render(truncated, mode == structuralMask, func() sqlmask.Token {
		return nextMaskToken(&lex, truncated)
	})
	return maskedText{Mode: mode, Text: text, Incomplete: incomplete}
}

func nextMaskToken(lex *memefish.Lexer, truncated bool) sqlmask.Token {
	prev := lex.Token.Kind
	if lex.NextToken() != nil {
		return sqlmask.Token{Kind: sqlmask.LexError}
	}
	t := &lex.Token
	out := maskToken(t, len(lex.Buffer), truncated)
	end := int(t.End)

	// A macro argument or invocation can change how the suffix is lexed.
	// Stop at its first dollar. A lone pattern anchor remains visible.
	if t.Kind == "$" && startsMacro(lex.Buffer[end:]) {
		return sqlmask.Token{}
	}
	if prev == "@@" || prev == "@" {
		if _, keyword := token.KeywordsMap[t.Kind]; keyword {
			if prev == "@@" && !out.Gap {
				// @@true names a variable even in strict mode.
				out.Kind, out.Text = sqlmask.Visible, t.Raw
			}
			t.Kind = token.TokenIdent
		}
	}

	// memefish v0.9.0 uses the consumed Token.Kind as its dot lookback.
	// Give ?.field and marker-qualified keywords the same path context
	// as a named parameter, only after projecting the original token.
	if t.Kind == "?" {
		t.Kind = token.TokenParam
	}
	if !truncated {
		return out
	}
	// Hide the entire final GoogleSQL operator. Group from the left so
	// a*** ends in a single star, and never cross whitespace or comments.
	var compound string
	switch out.Text {
	case "?":
		compound = "?::"
	case ":":
		compound = "::"
	case "*":
		compound = "**"
	default:
		return out
	}
	rest := compound[1:]
	if !strings.HasPrefix(lex.Buffer[end:], rest) {
		return out
	}
	for i := 0; i < len(rest); i++ {
		if lex.NextToken() != nil || int(t.Pos) != end+i || t.Raw != rest[i:i+1] {
			return sqlmask.Token{}
		}
	}
	out.Text, out.AtEnd = compound, int(t.End) == len(lex.Buffer)
	return out
}

func startsMacro(tail string) bool {
	if len(tail) == 0 {
		return false
	}
	return char.IsDigit(tail[0]) || char.IsIdentStart(tail[0]) ||
		(tail[0] == '$' && len(tail) > 1 && char.IsIdentStart(tail[1]))
}

// Read the current token in place. Never forward comments, decoded values
// or raw literal text. Only names and parameters need their original spelling.
func maskToken(t *token.Token, size int, truncated bool) sqlmask.Token {
	out := sqlmask.Token{Gap: t.Space != "" || len(t.Comments) != 0, AtEnd: int(t.End) == size}
	switch t.Kind {
	case token.TokenBad:
		return sqlmask.Token{}
	case token.TokenEOF:
		out.Kind = sqlmask.EOF
	case token.TokenInt:
		// A bare prefix is not a number. Only a known cut at the x
		// counts as the partially received token of a hex literal.
		if (t.Raw == "0x" || t.Raw == "0X") && (!truncated || !out.AtEnd) {
			return sqlmask.Token{}
		}
		out.Kind = sqlmask.Literal
	case token.TokenString, token.TokenBytes, token.TokenFloat:
		out.Kind = sqlmask.Literal
	case token.TokenIdent, token.TokenParam:
		out.Kind, out.Text = sqlmask.Visible, t.Raw
	case "TRUE", "FALSE", "NULL":
		out.Kind, out.Text = sqlmask.StructuralValue, string(t.Kind)
	case "@":
		out.Kind, out.Text = sqlmask.AtSign, "@"
	case "{":
		out.Kind, out.Text = sqlmask.LeftBrace, "{"
	case "}":
		out.Kind, out.Text = sqlmask.RightBrace, "}"
	default:
		out.Kind, out.Text = sqlmask.Visible, string(t.Kind)
	}
	return out
}

var (
	observationName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*(\.[a-zA-Z_][a-zA-Z0-9_]*)*$`)
	// A prime disambiguates PLAN variables such as $batched_Id' and $v'2.Pid.
	planVariable           = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*('+[0-9]*)?(\.[a-zA-Z_][a-zA-Z0-9_]*('+[0-9]*)?)*$`)
	observationMetric      = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?([Ee][+-]?[0-9]+)?(/[0-9]+| (nsecs|usecs|msecs|secs|mins|hrs|ms|s|us))?$`)
	errInvalidObservedPlan = errors.New("unsupported or malformed plan")
)

// A system-table QUERY_PROFILE also has fields outside ResultSetStats
// (e.g. fprint). They are never copied into the inspectable projection.
func maskProfile(data []byte) (json.RawMessage, error) {
	fields, err := profilecheck.ObjectFields(data)
	if err != nil || rejectDuplicateJSONKeys(data) != nil {
		return nil, errInvalidObservedPlan
	}
	var stats *spannerpb.ResultSetStats
	if fields["queryplan"] != nil || fields["query_plan"] != nil {
		stats = new(spannerpb.ResultSetStats)
		err = (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(data, stats)
	} else {
		stats, err = readStats(data)
	}
	if err != nil {
		return nil, errInvalidObservedPlan
	}
	return projectStats(stats)
}

func projectStats(stats *spannerpb.ResultSetStats) (json.RawMessage, error) {
	out, err := projectObservation(stats)
	if err != nil {
		return nil, err
	}
	return protojson.Marshal(out)
}
func projectObservation(stats *spannerpb.ResultSetStats) (*spannerpb.ResultSetStats, error) {
	plan := stats.GetQueryPlan()
	if len(plan.GetPlanNodes()) == 0 || checkNodeLinks(plan) != nil {
		return nil, errInvalidObservedPlan
	}
	descriptions := projectScalars(plan)
	out := &spannerpb.ResultSetStats{QueryPlan: &spannerpb.QueryPlan{}, QueryStats: queryMetrics(stats.GetQueryStats())}
	for _, n := range plan.PlanNodes {
		projected := &spannerpb.PlanNode{
			Index: n.Index, Kind: n.Kind, DisplayName: operatorName(n.DisplayName),
			Metadata: operatorFields(n.Metadata), ExecutionStats: executionMetrics(n.ExecutionStats),
		}
		for _, l := range n.ChildLinks {
			edge := &spannerpb.PlanNode_ChildLink{ChildIndex: l.ChildIndex}
			// Scan output bindings and Reference nodes let plan inspect
			// recover columns without treating rendered constants as SQL.
			if planVariable.MatchString(l.Variable) {
				edge.Variable = l.Variable
			}
			switch l.Type {
			case "Input", "Map", "Build", "Probe", "Left", "Right", "Scalar", "Split Range", "Seek Condition",
				"Residual Condition", "Timestamp Condition", "Search Condition", "Search Predicate", "Condition",
				"Key", "MajorKey", "MinorKey", "Agg", "Value", "Subquery", "Limit", "Offset", "Batch", "Output", "PassThroughVars", "Referenced":
				edge.Type = l.Type
			}
			projected.ChildLinks = append(projected.ChildLinks, edge)
		}
		if n.Kind == spannerpb.PlanNode_SCALAR && n.ShortRepresentation != nil {
			description := descriptions[n.Index]
			if n.DisplayName == "Function" && len(n.ChildLinks) == 0 && strings.Contains(n.ShortRepresentation.Description, "$") {
				// A compact leaf may hide references. Keep it opaque so a
				// masked expression cannot become a reference-free guard.
				projected.DisplayName = "Other"
			}
			projected.ShortRepresentation = &spannerpb.PlanNode_ShortRepresentation{Description: description}
		}
		out.QueryPlan.PlanNodes = append(out.QueryPlan.PlanNodes, projected)
	}
	return out, nil
}

// PLAN descriptions are display strings, not SQL. An apostrophe in a
// variable can shift string boundaries and expose a literal as an identifier.
// Match only known renderings against the original scalar children. Output
// consists entirely of fixed punctuation/operators and projected children.
func projectScalars(plan *spannerpb.QueryPlan) map[int32]string {
	nodes := make(map[int32]*spannerpb.PlanNode, len(plan.PlanNodes))
	for _, n := range plan.PlanNodes {
		nodes[n.Index] = n
	}
	// checkNodeLinks already verified an acyclic graph. Memoize shared nodes
	// and resolve links by index, independent of their order on the wire.
	descriptions := map[int32]string{}
	var project func(*spannerpb.PlanNode) string
	project = func(n *spannerpb.PlanNode) string {
		if d, ok := descriptions[n.Index]; ok {
			return d
		}
		original := n.GetShortRepresentation().GetDescription()
		d := "?"
		switch n.DisplayName {
		case "Reference":
			// Sort keys can annotate the reference with one direction.
			name := strings.TrimPrefix(original, "$")
			if strings.HasSuffix(name, " (ASC)") {
				name = strings.TrimSuffix(name, " (ASC)")
			} else {
				name = strings.TrimSuffix(name, " (DESC)")
			}
			if planVariable.MatchString(name) {
				d = original
			}
		case "Function":
			d = projectPredicate(n, nodes, project)
		}
		descriptions[n.Index] = d
		return d
	}
	for _, n := range plan.PlanNodes {
		if n.Kind == spannerpb.PlanNode_SCALAR {
			project(n)
		}
	}
	return descriptions
}

func projectPredicate(n *spannerpb.PlanNode, nodes map[int32]*spannerpb.PlanNode, project func(*spannerpb.PlanNode) string) string {
	original := n.GetShortRepresentation().GetDescription()
	if len(n.ChildLinks) == 0 || original == "" {
		return "?"
	}
	raw := make([]string, len(n.ChildLinks))
	masked := make([]string, len(n.ChildLinks))
	// Bound expansion even for a DAG with many links to a large child.
	remaining := len(original)
	for i, l := range n.ChildLinks {
		c := nodes[l.ChildIndex]
		raw[i] = c.GetShortRepresentation().GetDescription()
		remaining -= len(raw[i])
		if c.Kind != spannerpb.PlanNode_SCALAR || raw[i] == "" || remaining < 0 {
			return "?"
		}
		masked[i] = project(c)
	}
	switch len(raw) {
	case 1:
		if nodes[n.ChildLinks[0].ChildIndex].DisplayName == "Function" && original == raw[0] {
			return masked[0]
		}
		for _, op := range []string{"ISNULL", "ISNOTNULL"} {
			if original == op+"("+raw[0]+")" {
				return op + "(" + masked[0] + ")"
			}
		}
		for _, op := range []string{" IS NULL", " IS NOT NULL"} {
			if original == "("+raw[0]+op+")" {
				return "(" + masked[0] + op + ")"
			}
		}
		return "?"
	case 2:
		for _, op := range []string{" = ", " != ", " < ", " <= ", " > ", " >= ", " IN "} {
			if original == "("+raw[0]+op+raw[1]+")" {
				return "(" + masked[0] + op + masked[1] + ")"
			}
		}
		for _, op := range []string{"IS_NOT_DISTINCT_FROM", "STARTS_WITH"} {
			if original == op+"("+raw[0]+", "+raw[1]+")" {
				return op + "(" + masked[0] + ", " + masked[1] + ")"
			}
		}
	case 3:
		if original == "BETWEEN("+strings.Join(raw, ", ")+")" {
			return "BETWEEN(" + strings.Join(masked, ", ") + ")"
		}
	}
	for _, sep := range []string{" AND ", " OR "} {
		joined := strings.Join(raw, sep)
		if original == joined {
			return strings.Join(masked, sep)
		}
		if original == "("+joined+")" {
			return "(" + strings.Join(masked, sep) + ")"
		}
	}
	if original == "("+raw[0]+" IN ("+strings.Join(raw[1:], ", ")+"))" {
		return "(" + masked[0] + " IN (" + strings.Join(masked[1:], ", ") + "))"
	}
	return "?"
}

// These strings are open-ended on the wire. A new operator is still shown
// at its original node index, but cannot introduce arbitrary text.
func operatorName(name string) string {
	switch name {
	case "Serialize Result", "DataBlockToRow", "RowToDataBlock", "Distributed Union", "Distributed Merge Union", "Union All", "Union Input",
		"DataBlockToRowAdapter", "RowToDataBlockAdapter", "SpoolBuild", "SpoolScan", "Recursive Union", "Recursive Spool Scan",
		"Apply Mutations", "BloomFilterBuild", "VerifyDeterminism", "Search Predicate", "RowCount", "Array Constructor",
		"Local Sort", "Local Sort Limit", "Local Minor Sort", "Local Minor Sort Limit", "MiniBatchAssign", "MiniBatchKeyOrder",
		"Distributed Apply", "Anti-Semi Apply", "Push Broadcast Hash Join Outer Apply", "Push Broadcast Hash Join Semi Apply",
		"Push Broadcast Hash Join Anti Semi Apply", "Random Id Assign", "Crowd", "ChangeStream TVF",
		"Scan", "Filter Scan", "FilterScan", "Filter", "Table Scan", "Index Scan", "Sort", "Sort Limit", "Minor Sort", "Minor Sort Limit",
		"Limit", "Global Limit", "Local Limit", "Compute", "Compute Struct", "Aggregate", "Stream Aggregate", "Hash Aggregate",
		"Hash Join", "Merge Join", "Push Broadcast Hash Join", "Apply Join", "Cross Apply", "Outer Apply", "Semi Apply", "Anti Semi Apply",
		"Distributed Cross Apply", "Distributed Outer Apply", "Distributed Semi Apply", "Distributed Anti Semi Apply",
		"Array Unnest", "Array Subquery", "Create Batch", "Local Split Union", "Generate Relation", "Scalar Subquery",
		"Unit Relation", "Empty Relation", "Function", "Reference", "Constant", "Parameter", "TVF", "KeyRangeAccumulator":
		return name
	}
	return "Other"
}

func operatorFields(src *structpb.Struct) *structpb.Struct {
	fields := map[string]*structpb.Value{}
	for k, v := range src.GetFields() {
		s := v.GetStringValue()
		switch k {
		case "scan_target", "distribution_table":
			if observationName.MatchString(s) {
				fields[k] = v
			}
		case "seekable_key_size":
			if observationMetric.MatchString(s) {
				fields[k] = v
			}
		case "Full scan", "full_scan", "preserve_subquery_order", "scan_method", "scan_type", "execution_method", "iterator_type", "call_type", "scan_format":
			switch s {
			case "true", "false", "TableScan", "IndexScan", "filter_scan", "BatchScan", "SearchIndexScan", "Automatic", "Row", "Batch", "Stream", "Hash", "Local", "Global", "Columnar":
				fields[k] = v
			default:
				if _, ok := v.GetKind().(*structpb.Value_BoolValue); ok {
					fields[k] = v
				}
			}
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return &structpb.Struct{Fields: fields}
}

func numericFields(src *structpb.Struct, names ...string) *structpb.Struct {
	fields := map[string]*structpb.Value{}
	for _, k := range names {
		v := src.GetFields()[k]
		if _, ok := v.GetKind().(*structpb.Value_NumberValue); ok || observationMetric.MatchString(v.GetStringValue()) {
			fields[k] = v
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return &structpb.Struct{Fields: fields}
}

func queryMetrics(src *structpb.Struct) *structpb.Struct {
	out := numericFields(src, "rows_scanned", "rows_returned", "deleted_rows_scanned", "optimizer_version",
		"cpu_time", "elapsed_time", "time_to_first_row", "server_queue_delay", "locking_delay", "client_wait_time",
		"filesystem_delay_seconds", "runtime_creation_time", "query_plan_creation_time", "memory_peak_usage_bytes",
		"total_memory_peak_usage_byte", "data_bytes_read", "bytes_returned", "remote_server_calls")
	if out == nil {
		out = &structpb.Struct{Fields: map[string]*structpb.Value{}}
	}
	for _, name := range []string{"query_plan_cached", "runtime_cached"} {
		v := src.GetFields()[name]
		if _, ok := v.GetKind().(*structpb.Value_BoolValue); ok || v.GetStringValue() == "true" || v.GetStringValue() == "false" {
			out.Fields[name] = v
		}
	}
	if v := src.GetFields()["optimizer_statistics_package"]; observationName.MatchString(v.GetStringValue()) {
		out.Fields["optimizer_statistics_package"] = v
	}
	if len(out.Fields) == 0 {
		return nil
	}
	return out
}

func executionMetrics(src *structpb.Struct) *structpb.Struct {
	fields := map[string]*structpb.Value{}
	for _, name := range []string{"latency", "cpu_time", "rows", "scanned_rows", "deleted_rows", "remote_calls", "Seek Count", "Number of Batches",
		"HashJoin Extra Build Passes", "Disk Usage (KBytes)", "Rows Spooled", "Rows Spilled", "execution_summary"} {
		metric := src.GetFields()[name].GetStructValue()
		if selected := numericFields(metric, "total", "num_executions", "mean", "std_deviation"); selected != nil {
			// A total alone does not identify its time or size scale. Keep
			// recognized units without copying arbitrary strings from JSON.
			unit := metric.GetFields()["unit"]
			switch unit.GetStringValue() {
			case "nsecs", "usecs", "msecs", "secs", "mins", "hrs", "rows", "batches", "KiB", "KBytes", "bytes", "calls", "seeks", "passes", "times":
				selected.Fields["unit"] = unit
			}
			fields[name] = structpb.NewStructValue(selected)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return &structpb.Struct{Fields: fields}
}
