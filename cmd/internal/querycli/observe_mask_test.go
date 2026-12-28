package querycli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

func TestObservationMaskPrefixes(t *testing.T) {
	for _, sql := range []string{
		"SELECT 'Canary9824', \"Canary9824\", b'Canary9824', r'Canary9824'",
		"SELECT /* Canary9824 */ `a.b`, `a\\x41`, `a b`",
		"SELECT * FROM `Events`@{X={a:Canary9824}, FORCE_INDEX=`Canary9824`}",
		"SELECT `bad\\q`, `Canary9824`", "SELECT `Canary9824\\`unterminated",
		"SELECT 1abc Canary9824", "SELECT '\\q' Canary9824", "SELECT '\xffCanary9824'",
	} {
		for _, mode := range []sqlMask{"", structuralMask} {
			for i := 1; i <= len(sql); i++ {
				for _, cut := range []bool{false, true} {
					if got := mode.text(sql[:i], cut); strings.Contains(got.Text, "Canary9824") || cut && !got.Incomplete {
						t.Fatalf("mode %q prefix %q (cut=%v): %+v", mode, sql[:i], cut, got)
					}
				}
			}
		}
	}
}

func TestObservationQuotedIdentifierBoundary(t *testing.T) {
	const name = "`列\\`名\\u540D`"
	for _, mode := range []sqlMask{"", structuralMask} {
		// Exercise every byte boundary, including inside UTF-8 and escapes.
		for end := 1; end <= len(name); end++ {
			for _, truncated := range []bool{false, true} {
				want := maskedText{Mode: mode, Text: "?", Incomplete: true}
				if end == len(name) && !truncated {
					want = maskedText{Mode: mode, Text: name}
				}
				if got := mode.text(name[:end], truncated); got != want {
					t.Fatalf("mode %q, end %d, truncated %t: got %+v, want %+v", mode, end, truncated, got, want)
				}
			}
		}
	}
}

func TestObservationMask(t *testing.T) {
	const marker = "Canary9824"
	for _, sql := range []string{
		"SELECT 'Canary9824',\"Canary9824\",r'Canary9824',B\"Canary9824\",br'''Canary9824'''",
		"SELECT '''line\nCanary9824\n''' FROM T WHERE k = @k",
		"SELECT 1/*Canary9824*/+2 -- Canary9824\n# Canary9824",
		"@{OPTIMIZER_VERSION='Canary9824'} SELECT 0x9876, -9328, 98.765e-32, .567, TRUE, FALSE, NULL",
		"SELECT 'Canary9824\\'tail', `Name` FROM T",
		"SELECT @param -- Canary9824",
		"SELECT * FROM T WHERE Email LIKE 'Canary9824%'",
		"SELECT 'Canary9824", "SELECT /* Canary9824",
		"SELECT 1abc Canary9824", "SELECT '\\q' Canary9824", "SELECT '\xffCanary9824'",
	} {
		// A system table may truncate in a comment, escape, raw prefix or
		// opening delimiter. No suffix of a partial literal may be re-lexed.
		for i := 0; i <= len(sql); i++ {
			m := sqlMask("").text(sql[:i], false)
			if strings.Contains(m.Text, marker) || strings.Contains(m.Text, "9876") || strings.Contains(m.Text, "9328") || strings.Contains(m.Text, "765") {
				t.Fatalf("prefix %q leaked: %+v", sql[:i], m)
			}
		}
	}
	if got := sqlMask("").text("select/*gone*/K, @x FROM T WHERE Name = 'unfinished", false); got.Text != "SELECT K, @x FROM T WHERE Name = ?" || !got.Incomplete {
		t.Fatalf("masked prefix = %+v", got)
	}
	if got := sqlMask("").text("SELECT TRUE, NULL, 123, 0xA, .4e6, b'r', r'''ok'''", false); got.Text != "SELECT ?, ?, ?, ?, ?, ?, ?" || got.Incomplete {
		t.Fatalf("literal kinds = %+v", got)
	}
}

const observedProfileFixture = `{
 "queryStats":{"rows_scanned":"0","cpu_time":"0.1 msecs","query_text":"SELECT 'Canary9824'",
 "auto_parameters":{"p":"Canary9824"},"optimizer_version":"9","optimizer_statistics_package":"analyze_123",
 "rows_returned":"Canary9824","unknown":"Canary9824"},
 "fprint":"Canary9824","normalizedQueryPlanHash":"Canary9824",
 "queryPlan":{"planNodes":[
 {"kind":"RELATIONAL","displayName":"Filter Scan","childLinks":[{"childIndex":1}],
  "metadata":{"seekable_key_size":"0","predicate":"Canary9824"}},
 {"index":1,"kind":"RELATIONAL","displayName":"Scan",
  "metadata":{"scan_target":"Ledger","scan_type":"TableScan","Full scan":"false","opaque":"Canary9824"},
  "childLinks":[{"childIndex":2,"variable":"Key"},{"childIndex":3,"type":"Seek Condition"}],
  "executionStats":{"scanned_rows":{"total":"0","extra":"Canary9824"},"Seek Count":{"total":"1"},
    "Canary9824":{"total":"1"},"rows":{"total":"Canary9824"},"execution_summary":{"num_executions":"1"}}},
 {"index":2,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"Key"}},
 {"index":3,"kind":"SCALAR","displayName":"Function","shortRepresentation":{"description":"($Key = 'Canary9824')","subqueries":{"Canary9824":9}},
  "childLinks":[{"childIndex":4},{"childIndex":5}]},
 {"index":4,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$Key"}},
 {"index":5,"kind":"SCALAR","displayName":"Constant","shortRepresentation":{"description":"'Canary9824'"}},
 {"index":6,"kind":"SCALAR","displayName":"Canary9824","childLinks":[{"childIndex":7,"type":"Canary9824"}]},
 {"index":7,"kind":"SCALAR","displayName":"Function","shortRepresentation":{"description":"unquoted(Canary9824)"}}
 ],"queryAdvice":{"suggestion":"Canary9824"}}}`

func TestObservationProfileProjection(t *testing.T) {
	projected, err := maskProfile([]byte(observedProfileFixture))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(projected, []byte("Canary")) {
		t.Fatalf("opaque text escaped: %s", projected)
	}
	for _, tt := range []struct{ mode, want string }{
		{"plan", `"seek_columns":["Key"]`}, {"profile", `"rows_scanned":"0"`}, {"profile", `"seek_count":"1"`},
	} {
		var out bytes.Buffer
		if err := inspect(tt.mode, "-", "", "json", savedInspectOptions{}, bytes.NewReader(projected), &out); err != nil || !strings.Contains(out.String(), tt.want) {
			t.Errorf("inspect %s: %v, %s", tt.mode, err, out.String())
		}
	}
	if !bytes.Contains(projected, []byte("($Key = ?)")) {
		t.Errorf("expected masked predicate, got %s", projected)
	}
	var body map[string]any
	if err := json.Unmarshal(projected, &body); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		observedProfileFixture[:len(observedProfileFixture)-5],
		observedProfileFixture + "{}",
		strings.Replace(observedProfileFixture, `"childIndex":3`, `"childIndex":9`, 1),
		strings.Replace(observedProfileFixture, `"childIndex":3`, `"childIndex":0`, 1),
		strings.Replace(observedProfileFixture, `"total":"1"`, `"total":"1","total":"2"`, 1),
		"{}",
	} {
		if got, err := maskProfile([]byte(bad)); err == nil || got != nil {
			t.Errorf("invalid profile projected: %s", got)
		}
	}
}

func TestObservationPlanDescriptionsAreNotSQL(t *testing.T) {
	// Prime marks disambiguate variables in PLAN. Reading the first prime as
	// an opening quote would expose the dollar sign inside the real constant.
	const plan = `{"planNodes":[
    {"kind":"SCALAR","displayName":"Function","shortRepresentation":{"description":"(($K = $batched_K') AND ($Note = 'pay $Alice'))"},"childLinks":[{"childIndex":1},{"childIndex":4}]},
    {"index":1,"kind":"SCALAR","displayName":"Function","shortRepresentation":{"description":"($K = $batched_K')"},"childLinks":[{"childIndex":2},{"childIndex":3}]},
    {"index":2,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$K"}},
    {"index":3,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$batched_K'"}},
    {"index":4,"kind":"SCALAR","displayName":"Function","shortRepresentation":{"description":"($Note = 'pay $Alice')"},"childLinks":[{"childIndex":5},{"childIndex":6}]},
    {"index":5,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$Note"}},
    {"index":6,"kind":"SCALAR","displayName":"Constant","shortRepresentation":{"description":"'pay $Alice'"}},
    {"index":7,"kind":"SCALAR","displayName":"Function","shortRepresentation":{"description":"(($K = $batched_K') AND ($Note = 'pay $Alice'))"}},
    {"index":8,"kind":"SCALAR","displayName":"Function","shortRepresentation":{"description":"($K = $Alice)"},"childLinks":[{"childIndex":2},{"childIndex":6}]}
    ]}`
	for _, prime := range []string{"'", "'2", "''"} {
		data := strings.ReplaceAll(plan, "batched_K'", "batched_K"+prime)
		got, err := maskProfile([]byte(data))
		if err != nil || bytes.Contains(got, []byte("Alice")) || bytes.Contains(got, []byte("pay")) {
			t.Fatalf("mask %s: %v, %s", prime, err, got)
		}
		stats, err := readStats(got)
		if err != nil {
			t.Fatal(err)
		}
		nodes := stats.QueryPlan.PlanNodes
		want := "(($K = $batched_K" + prime + ") AND ($Note = ?))"
		if nodes[0].GetShortRepresentation().GetDescription() != want || nodes[7].GetShortRepresentation().GetDescription() != "?" || nodes[8].GetShortRepresentation().GetDescription() != "?" {
			t.Errorf("expected %q and two omitted predicates: %s", want, got)
		}
	}
}

func TestObservationPredicateShapes(t *testing.T) {
	// The display text must agree exactly with the linked children. Unknown
	// spellings may lose a classification, but must never supply output text.
	for _, tc := range []struct {
		raw, want string
		operands  []string
	}{
		{"($K >= -5)", "($K >= ?)", []string{"-5"}},
		{"('value' = $K)", "?", []string{"'value'"}},
		{"($K IS NULL)", "($K IS NULL)", nil},
		{"($K IS NOT NULL)", "($K IS NOT NULL)", nil},
		{"ISNULL($K)", "ISNULL($K)", nil},
		{"ISNOTNULL($K)", "ISNOTNULL($K)", nil},
		{"STARTS_WITH($K, 'not$var')", "STARTS_WITH($K, ?)", []string{"'not$var'"}},
		{"IS_NOT_DISTINCT_FROM($K, NULL)", "IS_NOT_DISTINCT_FROM($K, ?)", []string{"NULL"}},
		{"BETWEEN($K, -1, 2)", "BETWEEN($K, ?, ?)", []string{"-1", "2"}},
		{"($K IN (3, 4))", "($K IN (?, ?))", []string{"3", "4"}},
		{"($K IN (3, 4))", "?", []string{"3", "5"}},
		{"UNKNOWN($K, $data)", "?", []string{"$data"}},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			function := &spannerpb.PlanNode{Kind: spannerpb.PlanNode_SCALAR, DisplayName: "Function",
				ShortRepresentation: &spannerpb.PlanNode_ShortRepresentation{Description: tc.raw}}
			plan := &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{function}}
			for i, raw := range append([]string{"$K"}, tc.operands...) {
				kind := "Constant"
				if i == 0 {
					kind = "Reference"
				}
				idx := int32(i + 1)
				function.ChildLinks = append(function.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: idx})
				plan.PlanNodes = append(plan.PlanNodes, &spannerpb.PlanNode{Index: idx, Kind: spannerpb.PlanNode_SCALAR, DisplayName: kind,
					ShortRepresentation: &spannerpb.PlanNode_ShortRepresentation{Description: raw}})
			}
			if got := projectScalars(plan)[0]; got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestObservationCacheOnlyAndUnits(t *testing.T) {
	const data = `{"queryStats":{"query_plan_cached":false,"runtime_cached":"true","optimizer_statistics_package":"analyze_123"},"queryPlan":{"planNodes":[
       {"kind":"RELATIONAL","displayName":"DataBlockToRow","childLinks":[{"childIndex":1,"type":"Batch"}],
        "executionStats":{"latency":{"total":"0.05","unit":"msecs"},"cpu_time":{"total":"5","unit":"usecs"},
        "rows":{"unit":"CanaryUnit","total":"0"},"Seek Count":{"total":"1","unit":"times"},
        "Disk Usage (KBytes)":{"total":"5","unit":"KiB"}}},
       {"index":1,"kind":"RELATIONAL","displayName":"Anti-Semi Apply","childLinks":[{"type":"Search Condition","childIndex":2}]},
       {"index":2,"kind":"SCALAR","displayName":"Search Predicate"}
    ]}}`
	out, err := maskProfile([]byte(data))
	if err != nil || bytes.Contains(out, []byte("CanaryUnit")) {
		t.Fatalf("profile: %s %v", out, err)
	}
	stats, err := readStats(out)
	if err != nil {
		t.Fatal(err)
	}
	fields := stats.QueryStats.AsMap()
	if fields["query_plan_cached"] != false || fields["runtime_cached"] != "true" || fields["optimizer_statistics_package"] != "analyze_123" {
		t.Fatalf("cache stats: %v", fields)
	}
	nodes := stats.QueryPlan.PlanNodes
	if nodes[0].DisplayName != "DataBlockToRow" || nodes[1].DisplayName != "Anti-Semi Apply" || nodes[0].ChildLinks[0].Type != "Batch" || nodes[1].ChildLinks[0].Type != "Search Condition" {
		t.Fatalf("lost operator or link: %s", out)
	}
	for name, want := range map[string]string{"latency": "msecs", "cpu_time": "usecs", "Seek Count": "times", "Disk Usage (KBytes)": "KiB", "rows": ""} {
		got := nodes[0].ExecutionStats.GetFields()[name].GetStructValue().GetFields()["unit"].GetStringValue()
		if got != want {
			t.Errorf("%s unit = %q, want %q", name, got, want)
		}
	}
}

func TestObservationPlanINAndOrder(t *testing.T) {
	// Omni renders the whole right-hand side as one linked scalar. The
	// display spelling differs between an array parameter and a constructor.
	const data = `{"planNodes":[
        {"kind":"SCALAR","displayName":"Function","childLinks":[{"childIndex":1},{"childIndex":2}],"shortRepresentation":{"description":"($K IN @_auto_p0_array_(array))"}},
        {"index":1,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$K"}},
        {"index":2,"kind":"SCALAR","displayName":"Parameter","shortRepresentation":{"description":"@_auto_p0_array_(array)"}},
        {"index":3,"kind":"SCALAR","displayName":"Function","childLinks":[{"childIndex":1},{"childIndex":4}],"shortRepresentation":{"description":"($K IN ['Canary', 'Other'])"}},
        {"index":4,"kind":"SCALAR","displayName":"Array Constructor","shortRepresentation":{"description":"['Canary', 'Other']"}},
        {"index":5,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$sort_Seq (DESC)"}},
        {"index":6,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$Seq'2 (ASC)"}},
        {"index":7,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$Seq (DESC) Canary"}},
        {"index":8,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$Seq (ASC) (DESC)"}}
    ]}`
	masked, err := maskProfile([]byte(data))
	if err != nil || bytes.Contains(masked, []byte("Canary")) || bytes.Contains(masked, []byte("_auto_p")) {
		t.Fatalf("mask: %s %v", masked, err)
	}
	stats, err := readStats(masked)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"($K IN ?)", "$K", "?", "($K IN ?)", "?", "$sort_Seq (DESC)", "$Seq'2 (ASC)", "?", "?"} {
		got := stats.QueryPlan.PlanNodes[i].GetShortRepresentation().GetDescription()
		if got != want {
			t.Errorf("node %d: got %q, want %q", i, got, want)
		}
	}
}
