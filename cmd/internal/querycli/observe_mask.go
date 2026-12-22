package querycli

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/token"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

type maskedText struct {
	Text       string `json:"text"`
	Incomplete bool   `json:"incomplete"`
}

// Only GoogleSQL tokens may contribute text. In particular, never recover
// after a lexer error: the next apparent identifier could be inside a string.
// Plan descriptions have a separate, narrower vocabulary than user SQL.
func maskText(sql string, predicate bool) maskedText {
	if !utf8.ValidString(sql) {
		return maskedText{Text: "?", Incomplete: true}
	}
	lex := memefish.Lexer{File: &token.File{Buffer: sql}}
	var b strings.Builder
	var previous token.TokenKind
	for {
		if lex.NextToken() != nil || lex.Token.Kind == token.TokenBad {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString("?")
			return maskedText{Text: b.String(), Incomplete: true}
		}
		t := lex.Token
		if t.Kind == token.TokenEOF {
			return maskedText{Text: b.String()}
		}
		if b.Len() > 0 && (t.Space != "" || len(t.Comments) > 0) {
			b.WriteByte(' ')
		}
		switch t.Kind {
		case token.TokenString, token.TokenBytes, token.TokenInt, token.TokenFloat, "TRUE", "FALSE", "NULL":
			b.WriteByte('?')
		case token.TokenIdent, token.TokenParam:
			switch {
			case strings.ContainsRune(t.Raw, '\x60'):
				b.WriteByte('?')
			case predicate && (previous != "$" || t.Space != "" || len(t.Comments) != 0):
				// A scalar description is display text. Bare words may
				// be rendered constants, so retain only $column references.
				b.WriteByte('?')
			default:
				b.WriteString(t.Raw)
			}
		default:
			// Emit the token kind, never a slice spanning whitespace or comments.
			b.WriteString(string(t.Kind))
		}
		previous = t.Kind
	}
}

var (
	observationName        = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*(\.[a-zA-Z_][a-zA-Z0-9_]*)*$`)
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
	plan := stats.GetQueryPlan()
	if len(plan.GetPlanNodes()) == 0 || checkNodeLinks(plan) != nil {
		return nil, errInvalidObservedPlan
	}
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
			if observationName.MatchString(l.Variable) {
				edge.Variable = l.Variable
			}
			switch l.Type {
			case "Input", "Map", "Build", "Probe", "Left", "Right", "Scalar", "Split Range", "Seek Condition",
				"Residual Condition", "Timestamp Condition", "Condition", "Key", "MajorKey", "MinorKey", "Agg", "Value", "Subquery", "Limit", "Offset":
				edge.Type = l.Type
			}
			projected.ChildLinks = append(projected.ChildLinks, edge)
		}
		if n.Kind == spannerpb.PlanNode_SCALAR && n.ShortRepresentation != nil {
			description := "?"
			if n.DisplayName == "Reference" && observationName.MatchString(strings.TrimPrefix(n.ShortRepresentation.Description, "$")) {
				description = n.ShortRepresentation.Description
			} else if n.DisplayName == "Function" {
				description = maskText(n.ShortRepresentation.Description, true).Text
			}
			projected.ShortRepresentation = &spannerpb.PlanNode_ShortRepresentation{Description: description}
		}
		out.QueryPlan.PlanNodes = append(out.QueryPlan.PlanNodes, projected)
	}
	return protojson.Marshal(out)
}

// These strings are open-ended on the wire. A new operator is still shown
// at its original node index, but cannot introduce arbitrary text.
func operatorName(name string) string {
	switch name {
	case "Serialize Result", "Distributed Union", "Distributed Merge Union", "Union All", "Union Input",
		"Scan", "Filter Scan", "Filter", "Table Scan", "Index Scan", "Sort", "Sort Limit", "Minor Sort", "Minor Sort Limit",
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
			case "true", "false", "TableScan", "IndexScan", "BatchScan", "SearchIndexScan", "Automatic", "Row", "Batch", "Stream", "Hash", "Local", "Global", "Columnar":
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
		return nil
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
	return out
}

func executionMetrics(src *structpb.Struct) *structpb.Struct {
	fields := map[string]*structpb.Value{}
	for _, name := range []string{"latency", "cpu_time", "rows", "scanned_rows", "deleted_rows", "Seek Count", "Number of Batches",
		"HashJoin Extra Build Passes", "Disk Usage (KBytes)", "Rows Spooled", "Rows Spilled", "execution_summary"} {
		metric := src.GetFields()[name].GetStructValue()
		if selected := numericFields(metric, "total", "num_executions", "mean", "std_deviation"); selected != nil {
			fields[name] = structpb.NewStructValue(selected)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return &structpb.Struct{Fields: fields}
}
