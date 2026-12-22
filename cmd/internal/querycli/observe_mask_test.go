package querycli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestObservationMask(t *testing.T) {
	const marker = "Canary9824"
	for _, sql := range []string{
		"SELECT 'Canary9824',\"Canary9824\",r'Canary9824',B\"Canary9824\",br'''Canary9824'''",
		"SELECT '''line\nCanary9824\n''' FROM T WHERE k = @k",
		"SELECT 1/*Canary9824*/+2 -- Canary9824\n# Canary9824",
		"@{OPTIMIZER_VERSION='Canary9824'} SELECT 0x9876, -9328, 98.765e-32, .567, TRUE, FALSE, NULL",
		"SELECT 'Canary9824\\'tail', `Canary9824` FROM T",
		"SELECT @param -- Canary9824",
		"SELECT * FROM T WHERE Email LIKE 'Canary9824%'",
		"SELECT 'Canary9824", "SELECT /* Canary9824",
		"SELECT 1abc Canary9824", "SELECT '\\q' Canary9824", "SELECT '\xffCanary9824'",
	} {
		// A system table may truncate in a comment, escape, raw prefix or
		// opening delimiter. No suffix of a partial literal may be re-lexed.
		for i := 0; i <= len(sql); i++ {
			m := maskText(sql[:i], false)
			if strings.Contains(m.Text, marker) || strings.Contains(m.Text, "9876") || strings.Contains(m.Text, "9328") || strings.Contains(m.Text, "765") {
				t.Fatalf("prefix %q leaked: %+v", sql[:i], m)
			}
		}
	}
	if got := maskText("select/*gone*/K, @x FROM T WHERE Name = 'unfinished", false); got.Text != "SELECT K, @x FROM T WHERE Name = ?" || !got.Incomplete {
		t.Fatalf("masked prefix = %+v", got)
	}
	if got := maskText("SELECT TRUE, NULL, 123, 0xA, .4e6, b'r', r'''ok'''", false); got.Text != "SELECT ?, ?, ?, ?, ?, ?, ?" || got.Incomplete {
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
 {"index":5,"kind":"SCALAR","displayName":"Constant","shortRepresentation":{"description":"Canary9824"}},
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
		if err := inspect(tt.mode, "-", "", bytes.NewReader(projected), &out); err != nil || !strings.Contains(out.String(), tt.want) {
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
