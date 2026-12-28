package compare_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/profile/compare"
)

const capture = `{
 "version":"v1alpha1","case_id":"lookup","mode":"PROFILE","complete":true,
 "sql":"SELECT Code FROM Items WHERE Id=@id","bindings":{"id":{"type":{"code":"INT64"},"value":"71234"}},
 "result_set":{
  "metadata":{"rowType":{"fields":[{"name":"Code","type":{"code":"STRING"}}]}},
  "rows":[["secret"],["secret"],["third"]],
  "stats":{"queryPlan":{"planNodes":[{"index":2,"displayName":"Scan","kind":"RELATIONAL","metadata":{"scan_target":"Items"}}]},
           "queryStats":{"rows_scanned":"3","rows_returned":"3"}}}
}`

func ExampleCaptures() {
	candidate := strings.Replace(capture, `"rows_scanned":"3"`, `"rows_scanned":"9"`, 1)
	r, err := compare.Captures([]byte(capture), []byte(candidate))
	if err != nil {
		panic(err)
	}
	if r.Match == nil {
		fmt.Println(r.Mismatch)
		return
	}
	fmt.Println(r.Match.Equivalence, r.Match.ResultRows, r.Match.FixtureComparison)
	fmt.Println(r.Baseline.RowsScanned.GetStringValue(), r.Candidate.RowsScanned.GetStringValue())
	// Output:
	// result_rows 3 unattested
	// 3 9
}

func TestMatch(t *testing.T) {
	before := []byte(capture)
	after := strings.NewReplacer(`"name":"Code"`, `"name":"Other"`, `["secret"],["third"]`, `["third"],["secret"]`).Replace(capture)
	r, err := compare.Captures(before, []byte(after))
	if err != nil || r.Mismatch != "" || r.Match == nil {
		t.Fatalf("%+v, %v", r, err)
	}
	m := r.Match
	if m.ResultRows != 3 || m.DistinctRows != 2 || m.ColumnNamesEqual == nil || *m.ColumnNamesEqual || m.OrderedEqual == nil || *m.OrderedEqual || m.AffectedRows != nil {
		t.Fatalf("%+v", m)
	}
	data, err := json.Marshal(r)
	if err != nil || strings.Contains(string(data), "secret") || strings.Contains(string(data), "71234") || strings.Contains(string(data), "SELECT") {
		t.Fatal("sensitive output or invalid encoding")
	}
	before[0] = 'X'
	r.Candidate.RowsScanned.Reset()
	if r.Baseline.RowsScanned.GetStringValue() != "3" {
		t.Fatal("shared metric")
	}
}

func TestMismatch(t *testing.T) {
	for _, tc := range []struct{ before, after, reason string }{
		{"lookup", "other", "case_id"},
		{"71234", "71235", "bindings"},
		{`"INT64"`, `"STRING"`, "bindings"},
		{`"secret"`, `"third"`, "result_multiset"},
		{`"STRING"`, `"BYTES"`, "result_type"},
	} {
		candidate := strings.Replace(capture, tc.before, tc.after, 1)
		r, err := compare.Captures([]byte(capture), []byte(candidate))
		if err != nil || r.Match != nil || r.Mismatch != tc.reason {
			t.Errorf("%s: %+v, %v", tc.reason, r, err)
		}
	}
}
func TestInvalidSide(t *testing.T) {
	for _, bad := range []string{"{}", strings.Replace(capture, "true", "false", 1), strings.Replace(capture, "71234", "bad-private-value", 1), capture + capture, strings.Replace(capture, `"sql":`, `"execution_sql":"SELECT secret", "sql":`, 1)} {
		for _, candidate := range []bool{false, true} {
			a, b, side := bad, capture, "baseline"
			if candidate {
				a, b, side = b, a, "candidate"
			}
			r, err := compare.Captures([]byte(a), []byte(b))
			if err == nil || !strings.Contains(err.Error(), side) || strings.Contains(err.Error(), "private-value") || strings.Contains(err.Error(), "secret") || r.Match != nil || r.Mismatch != "" {
				t.Fatalf("%s: %+v, %v", side, r, err)
			}
		}
	}
}
func TestWriteScope(t *testing.T) {
	const dml = `{"version":"v1alpha1","complete":true,"mode":"PROFILE","case_id":"write","bindings":{},"sql":"DELETE FROM Items WHERE Id=7","result_set":{"stats":{"rowCountExact":"0","queryStats":{"rows_scanned":"0"},"queryPlan":{"planNodes":[{"displayName":"Delete"}]}}}}`
	r, err := compare.Captures([]byte(dml), []byte(dml))
	if err != nil || r.Match == nil || r.Match.Equivalence != "affected_row_count_only" || r.Match.AffectedRows == nil || *r.Match.AffectedRows != 0 || r.Match.OrderedEqual != nil || len(r.Match.Warnings) == 0 {
		t.Fatalf("%+v %v", r, err)
	}
	restarted := strings.Replace(dml, `"rows_scanned":"0"`, `"rows_scanned":"0","statistics_since_last_restart":true`, 1)
	if marked, err := compare.Captures([]byte(dml), []byte(restarted)); err != nil || marked.Match == nil || len(marked.Match.Warnings) != 2 {
		t.Fatalf("marked DML: %+v, %v", marked, err)
	}
	r, err = compare.Captures([]byte(dml), []byte(strings.Replace(dml, `"rowCountExact":"0"`, `"rowCountExact":"3"`, 1)))
	if err != nil || r.Match != nil || r.Mismatch != "affected_rows" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestCaptureRestart(t *testing.T) {
	for _, tc := range []struct {
		flag, count string
		valid, warn bool
	}{
		{`true`, `"0"`, true, true},
		{`"true"`, `1`, true, true},
		{`true`, `3`, true, true},
		{`"true"`, ``, true, true},
		{`false`, `"3"`, true, false},
		{`false`, `"1"`, false, false},
		{`"false"`, `"1"`, false, false},
		{``, `"1"`, false, false},
		{`"TRUE"`, `"1"`, false, false},
		{`1`, `"1"`, false, false},
		{`true`, `4`, false, false},
		{`true`, `-1`, false, false},
		{`true`, `1.5`, false, false},
		{`true`, `"invalid"`, false, false},
	} {
		fields := `"rows_scanned":"0"`
		if tc.flag != "" {
			fields += `,"statistics_since_last_restart":` + tc.flag
		}
		if tc.count != "" {
			fields += `,"rows_returned":` + tc.count
		}
		side := strings.Replace(capture, `"rows_scanned":"3","rows_returned":"3"`, fields, 1)
		r, err := compare.Captures([]byte(side), []byte(capture))
		if (err == nil) != tc.valid || (r.Match != nil) != tc.valid || (r.Match != nil && len(r.Match.Warnings) > 0) != tc.warn {
			t.Errorf("%s got %+v, %v", fields, r, err)
		}
	}
	marked := strings.Replace(capture, `"rows_returned":"3"`, `"rows_returned":1,"statistics_since_last_restart":true`, 1)
	changed := strings.Replace(marked, "secret", "different", 1)
	if r, err := compare.Captures([]byte(capture), []byte(changed)); err != nil || r.Mismatch != "result_multiset" {
		t.Errorf("changed row: %+v, %v", r, err)
	}
	if _, err := compare.Captures([]byte(capture), []byte(strings.Replace(marked, `"complete":true`, `"complete":false`, 1))); err == nil {
		t.Error("accepted incomplete capture")
	}
}
