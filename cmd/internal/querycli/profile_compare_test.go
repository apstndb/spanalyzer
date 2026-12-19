package querycli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

const exampleProfile = `{
 "version":"v1alpha1","case_id":"lookup","mode":"PROFILE","complete":true,
 "sql":"SELECT V FROM T WHERE Id=@id","bindings":{"id":{"type":{"code":"INT64"},"value":"17"}},
 "result_set":{"metadata":{"rowType":{"fields":[{"name":"V","type":{"code":"STRING"}}]}},
 "rows":[["private-a"],["private-a"],["private-b"]],
 "stats":{"queryPlan":{"planNodes":[{"index":1,"kind":"RELATIONAL","displayName":"Scan","metadata":{"scan_target":"T"},
 "executionStats":{"scanned_rows":{"total":"4"}}}]},
 "queryStats":{"rows_returned":"3","rows_scanned":"4","query_text":"SELECT V FROM T WHERE Id=@id"}}}
}`

func TestProfileCompareOffline(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")
	writeTestFile(t, a, exampleProfile)
	query := "SELECT V FROM T WHERE Id=@id"
	candidate := strings.ReplaceAll(exampleProfile, query, "SELECT V FROM T@{FORCE_INDEX=Idx} WHERE Id=@id")
	candidate = strings.Replace(candidate, `["private-a"],["private-a"],["private-b"]`, `["private-b"],["private-a"],["private-a"]`, 1)
	candidate = strings.Replace(candidate, `"scanned_rows":{"total":"4"}`, `"Seek Count":{"total":"0"}`, 1)
	writeTestFile(t, b, candidate)
	var out bytes.Buffer
	args := []string{"profile-compare", "--baseline", a, "--candidate", b}
	if err := run(args, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var result profileComparison
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.StatementKind != "query" || result.Equivalence != "result_rows" || result.OrderedEqual == nil || *result.OrderedEqual ||
		result.ResultMultisetEqual == nil || !*result.ResultMultisetEqual || result.ColumnNamesEqual == nil || !*result.ColumnNamesEqual ||
		result.AffectedRows != nil || len(result.Warnings) != 0 || result.ResultRows != 3 || result.DistinctRows != 2 || result.Baseline.SQLSHA256 == result.Candidate.SQLSHA256 || result.FixtureComparison != "unattested" {
		t.Fatalf("wrong comparison: %s", out.Bytes())
	}
	if result.Baseline.Scans[0].SeekCount != nil || result.Candidate.Scans[0].SeekCount.GetStringValue() != "0" || result.Candidate.Scans[0].ScannedRows != nil || result.Candidate.ElapsedTime != nil {
		t.Fatal("lost absent/zero distinction")
	}
	for _, secret := range []string{"private-a", "private-b", "SELECT V", `"17"`} {
		if strings.Contains(out.String(), secret) {
			t.Errorf("output included %q", secret)
		}
	}
	for _, tc := range []struct{ label, from, to, why string }{
		{"case", `"lookup"`, `"other"`, "different case_id"},
		{"mode", `"PROFILE"`, `"PLAN"`, "PROFILE capture"},
		{"incomplete", `"complete":true`, `"complete":false`, "complete PROFILE"},
		{"extra", `"complete":true`, `"complete":true,"extra":1`, "unknown field"},
		{"duplicate", `"complete":true`, `"complete":false,"complete":true`, "duplicate field"},
		{"duplicate binding", `"id":{"type"`, `"id":{},"id":{"type"`, "duplicate field"},
		{"digest", `"bindings":`, `"fixture_sha256":"bad","bindings":`, "fixture_sha256"},
		{"binding", `"17"`, `"18"`, "different typed bindings"},
		{"binding type", `"INT64"`, `"STRING"`, "different typed bindings"},
		{"no value", `,"value":"17"`, "", "invalid typed binding"},
		{"unbound", `"bindings":{"id":{"type":{"code":"INT64"},"value":"17"}}`, `"bindings":{}`, "parameters and supplied bindings"},
		{"enum spelling", `"type":{"code":"INT64"},"value":"17"`, `"type":{"code":"ENUM","protoTypeFqn":"app.Status"},"value":"Ready"`, "invalid typed binding"},
		{"column type", `"code":"STRING"`, `"code":"JSON"`, "different result row types"},
		{"column count", `"fields":[{"name":"V","type":{"code":"STRING"}}]`, `"fields":[{"name":"V","type":{"code":"STRING"}},{"name":"W","type":{"code":"STRING"}}]`, "row does not match"},
		{"row arity", `["private-a"]`, `[]`, "row does not match"},
		{"duplicates", `["private-a"]`, `["private-b"]`, "different result row multisets"},
		{"truncated", `"rows_returned":"3"`, `"rows_returned":"4"`, "rows_returned"},
		{"sql receipt", `"query_text":"SELECT V`, `"query_text":"SELECT Q`, "query_text"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			input := strings.Replace(exampleProfile, tc.from, tc.to, 1)
			if input == exampleProfile {
				t.Fatal("fixture substitution failed")
			}
			writeTestFile(t, b, input)
			var rejected bytes.Buffer
			err := run(args, &rejected, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.why) || rejected.Len() != 0 {
				t.Fatalf("want %s, got %v", tc.why, err)
			}
		})
	}
}

func TestProfileCompareNestedNullsAndEmptyResults(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	base := strings.Replace(exampleProfile, `"type":{"code":"STRING"}`, `"type":{"code":"ARRAY","arrayElementType":{"code":"FLOAT64"}}`, 1)

	for _, tc := range []struct {
		label, left, right string
		equal              bool
	}{
		{"special floats and nulls", `[["NaN",null,"Infinity"]],[[null]],[null]`, `[null],[[null]],[["NaN",null,"Infinity"]]`, true},
		{"null is not empty", `[null],[[null]],[[]]`, `[[]],[[null]],[[]]`, false},
		{"empty", "", "", true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			for path, rows := range map[string]string{a: tc.left, b: tc.right} {
				data := strings.Replace(base, `["private-a"],["private-a"],["private-b"]`, rows, 1)
				if rows == "" {
					data = strings.Replace(data, `"rows_returned":"3"`, `"rows_returned":"0"`, 1)
				}
				writeTestFile(t, path, data)
			}
			err := run([]string{"profile-compare", "--baseline", a, "--candidate", b}, &bytes.Buffer{}, &bytes.Buffer{})
			if (err == nil) != tc.equal {
				t.Fatalf("equal=%t, err=%v", tc.equal, err)
			}
		})
	}
}

func TestProfileRejectsPlanOnly(t *testing.T) {
	data := strings.Replace(exampleProfile, `"executionStats":{"scanned_rows":{"total":"4"}}`, `"executionStats":{}`, 1)
	data = strings.Replace(data, `"queryStats":{"rows_returned":"3","rows_scanned":"4","query_text":"SELECT V FROM T WHERE Id=@id"}`, `"queryStats":{"optimizer_version":"9"}`, 1)
	data = strings.Replace(data, `"optimizer_version":"9"`, `"optimizer_version":"9","cpu_time":null`, 1)
	data = strings.Replace(data, `"executionStats":{}`, `"executionStats":{"rows":{"total":{}}}`, 1)
	file := filepath.Join(t.TempDir(), "plan")
	writeTestFile(t, file, data)
	if _, err := loadProfile(file); err == nil || !strings.Contains(err.Error(), "missing PROFILE execution statistics") {
		t.Fatalf("plan-only: %v", err)
	}
}

func TestProfileFixtureIdentityAndNumericCount(t *testing.T) {
	dir := t.TempDir()
	digest := strings.Repeat("1", 64)
	withFixture := func(name, id string) string {
		data := strings.Replace(exampleProfile, `"rows_returned":"3"`, `"rows_returned":3`, 1)
		if id != "" {
			data = strings.Replace(data, `"complete":true`, `"complete":true,"fixture_sha256":"`+id+`"`, 1)
		}
		path := filepath.Join(dir, name)
		writeTestFile(t, path, data)
		return path
	}
	base := withFixture("baseline", digest)
	for _, tc := range []struct{ id, want string }{
		{digest, "same_digest"}, {strings.Repeat("2", 64), "different"}, {"", "unattested"},
	} {
		candidate := withFixture("candidate", tc.id)
		var out bytes.Buffer
		if err := run([]string{"profile-compare", "--baseline", base, "--candidate", candidate}, &out, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		var report profileComparison
		if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.FixtureComparison != tc.want || report.ResultRows != 3 {
			t.Fatalf("fixture comparison %q, rows %d: %v", report.FixtureComparison, report.ResultRows, err)
		}
	}
}

func TestProfileCompareNodeCounters(t *testing.T) {
	// Include a second, unexecuted scan and two independent joins. Disk
	// usage and spooling cannot stand in for a missing spill count.
	path := editProfileFixture(t, t.TempDir(), "select_base", func(_, stats map[string]any) {
		stats["queryStats"].(map[string]any)["query_plan_cached"] = false
		stats["queryPlan"].(map[string]any)["planNodes"] = []any{
			map[string]any{"index": 0, "kind": "RELATIONAL", "displayName": "Hash Join", "executionStats": map[string]any{
				"HashJoin Extra Build Passes": map[string]any{"total": "2"},
			}},
			map[string]any{"index": 1, "kind": "RELATIONAL", "displayName": "Scan", "metadata": map[string]any{"scan_target": "T"},
				"executionStats": map[string]any{"execution_summary": map[string]any{"num_executions": "3"}}},
			map[string]any{"index": 2, "kind": "RELATIONAL", "displayName": "Hash Join", "executionStats": map[string]any{
				"HashJoin Extra Build Passes": map[string]any{"total": 0},
				"Disk Usage (KBytes)":         map[string]any{"total": "481111.1", "unit": "KiB"},
				"Rows Spooled":                map[string]any{"total": "59999"},
			}},
			map[string]any{"index": 3, "kind": "RELATIONAL", "displayName": "Scan", "metadata": map[string]any{"scan_target": "T"}},
			map[string]any{"index": 4, "kind": "SCALAR", "displayName": "Hash Join"},
		}
	})
	other := editProfileFixture(t, t.TempDir(), "select_base", func(_, stats map[string]any) {
		stats["queryStats"].(map[string]any)["query_plan_cached"] = "true"
		stats["queryPlan"].(map[string]any)["planNodes"] = []any{
			map[string]any{"index": 0, "kind": "RELATIONAL", "displayName": "Hash Join", "executionStats": map[string]any{
				"Rows Spilled": map[string]any{"total": "0"},
			}},
		}
	})
	out, err := runProfileCompareJSON(t, path, other)
	if err != nil {
		t.Fatal(err)
	}
	b, c := out.Baseline, out.Candidate
	if b.QueryPlanCached == nil || b.QueryPlanCached.AsInterface() != false || c.QueryPlanCached.GetStringValue() != "true" {
		t.Fatalf("cached: %v vs %v", b.QueryPlanCached, c.QueryPlanCached)
	}
	if len(b.Scans) != 2 || b.Scans[0].Index != 1 || b.Scans[0].Executions.GetStringValue() != "3" || b.Scans[1].Executions != nil {
		t.Fatalf("scans: %+v", b.Scans)
	}
	if len(b.HashJoins) != 2 || len(c.HashJoins) != 1 {
		t.Fatalf("hash joins: %v vs %v", b.HashJoins, c.HashJoins)
	}
	multi, one, spilled := b.HashJoins[0], b.HashJoins[1], c.HashJoins[0]
	if multi.Index != 0 || multi.ExtraBuildPasses.GetStringValue() != "2" || multi.DiskUsage != nil || multi.RowsSpooled != nil ||
		one.Index != 2 || one.ExtraBuildPasses == nil || one.ExtraBuildPasses.AsInterface() != float64(0) ||
		one.DiskUsage.GetStringValue() != "481111.1" || one.RowsSpooled.GetStringValue() != "59999" || one.RowsSpilled != nil ||
		spilled.RowsSpilled.GetStringValue() != "0" || spilled.RowsSpooled != nil {
		t.Fatalf("joins: %+v %+v %+v", multi, one, spilled)
	}
}

func TestProfileCompareCacheWireValues(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`true`, `true`}, {`false`, `false`}, {`"true"`, `"true"`}, {`"false"`, `"false"`},
		{`"TRUE"`, `null`}, {`"1"`, `null`}, {`1`, `null`}, {`null`, `null`},
	} {
		input := strings.Replace(exampleProfile, `"queryStats":{`, `"queryStats":{"query_plan_cached":`+tc.raw+`,`, 1)
		p, err := decodeProfile([]byte(input))
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(p.metrics().QueryPlanCached)
		if err != nil || string(got) != tc.want {
			t.Errorf("query_plan_cached %s: got %s, %v, want %s", tc.raw, got, err, tc.want)
		}
	}
}

func TestProfileCompareCacheIsNotExecutionEvidence(t *testing.T) {
	p, err := decodeProfile([]byte(exampleProfile))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(p.metrics())
	if err != nil || !bytes.Contains(b, []byte(`"query_plan_cached":null`)) || !bytes.Contains(b, []byte(`"executions":null`)) || bytes.Contains(b, []byte(`"hash_joins"`)) {
		t.Fatalf("absent stats: %s, %v", b, err)
	}
	plan := strings.Replace(exampleProfile, `"scanned_rows":{"total":"4"}`, "", 1)
	plan = strings.Replace(plan, `"rows_returned":"3","rows_scanned":"4"`, `"query_plan_cached":true`, 1)
	if _, err := decodeProfile([]byte(plan)); err == nil || !strings.Contains(err.Error(), "missing PROFILE execution statistics") {
		t.Fatalf("PLAN with cache metadata was accepted: %v", err)
	}
}

func TestProfileMetricsFromOmniFixtures(t *testing.T) {
	path := profileFixture("select_base")
	var inspected, stderr bytes.Buffer
	if code := Inspect("profile", []string{"--input", path}, bytes.NewReader(nil), &inspected, &stderr); code != 0 {
		t.Fatalf("inspect exited %d: %s", code, &stderr)
	}
	compared, err := runProfileCompareJSON(t, path, profileFixture("select_renamed"))
	if err != nil {
		t.Fatal(err)
	}
	comparedMetrics, err := json.Marshal(compared.Baseline)
	if err != nil {
		t.Fatal(err)
	}
	for _, output := range [][]byte{inspected.Bytes(), comparedMetrics} {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(output, &fields); err != nil {
			t.Fatal(err)
		}
		for k, want := range map[string]string{
			"time_to_first_row": `"1.65 msecs"`, "server_queue_delay": `"0 msecs"`,
			"locking_delay": `"0 msecs"`, "filesystem_delay_seconds": `"0 msecs"`,
			"runtime_creation_time": `"0.12 msecs"`, "query_plan_creation_time": `"1.37 msecs"`,
			"memory_peak_usage_bytes": `"27"`, "total_memory_peak_usage_byte": `"27"`,
			"data_bytes_read": `"0"`, "bytes_returned": `"30"`, "remote_server_calls": `"0/0"`,
		} {
			if got := string(fields[k]); got != want {
				t.Errorf("%s: got %q, want %q", k, got, want)
			}
		}
		for _, k := range []string{"runtime_cached", "client_wait_time", "batch_counts", "query_text", "sql", "bindings"} {
			if _, ok := fields[k]; ok {
				t.Errorf("unexpected %s in metrics: %s", k, output)
			}
		}
	}
	zero, err := runProfileCompareJSON(t, profileFixture("update_zero_base"), profileFixture("update_zero_index"))
	if err != nil {
		t.Fatal(err)
	}
	if m := zero.Baseline; m.RuntimeCached.GetStringValue() != "true" || m.BytesReturned.GetStringValue() != "0" ||
		m.TimeToFirstRow != nil {
		t.Fatalf("zero-row fixture metrics: %+v", m)
	}
}
