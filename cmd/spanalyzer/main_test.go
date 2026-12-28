package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func invoke(input string, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(args, strings.NewReader(input), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestHelp(t *testing.T) {
	for _, action := range []string{"analyze", "functions", "codegen generate", "codegen check", "codegen explain", "vet", "plan inspect", "plan report", "plan compare", "observe mask", "observe export", "observe capture", "observe plan", "profile inspect", "profile compare", "profile preflight", "profile assess", "schema inspect", "schema config", "schema plan-contract", "schema plan-report"} {
		t.Run(action, func(t *testing.T) {
			code, out, diag := invoke("", append(strings.Fields(action), "--help")...)
			if code != 0 || !strings.Contains(out+diag, "Usage of spanalyzer "+action+":") {
				t.Fatalf("help status=%d, %s%s", code, out, diag)
			}
		})
	}
	for _, command := range [][]string{nil, {"missing"}, {"plan"}, {"observe"}, {"observe", "profile"}, {"observe", "plan", "--input", "-"}, {"observe", "mask", "--database", "prod"}, {"plan", "generate"}, {"codegen generate"}, {"profile", "compare extra"}, {"plan", "inspect"}, {"profile", "inspect", "--input", "-", "extra"}} {
		if code, out, diag := invoke("", command...); code != 2 || out != "" || diag == "" {
			t.Errorf("%v: status=%d, stdout=%q, stderr=%q", command, code, out, diag)
		}
	}
}

func TestNoWritesOnArgumentFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.go")
	if err := os.WriteFile(path, []byte("prior"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"codegen", "generate", "--config", "../../testdata/querygen.yaml", "--out", path, "extra", "--check"}
	if code, out, diag := invoke("", args...); code == 0 || out != "" || !strings.Contains(diag, "unexpected positional") {
		t.Fatalf("status=%d, stdout=%q, stderr=%q", code, out, diag)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "prior" {
		t.Fatalf("output=%q, err=%v", got, err)
	}
}

func TestObserveOffline(t *testing.T) {
	code, out, diag := invoke("SELECT 'private", "observe", "mask", "--input", "-")
	if code != 0 || diag != "" || strings.TrimSpace(out) != `{"text":"SELECT ?","incomplete":true}` {
		t.Fatalf("mask sql: %d %s %s", code, out, diag)
	}
	code, out, diag = invoke("", "observe", "mask", "--format", "profile", "--input", "testdata/profile_compare/omni_select_base_r4lts3.json")
	if code != 0 || diag != "" || !strings.Contains(out, "LogsByNote") {
		t.Fatalf("mask profile: %d %s %s", code, out, diag)
	}
	for _, field := range []string{`"unit":"msecs"`, `"unit":"rows"`, `IS_NOT_DISTINCT_FROM($Note, ?)`} {
		if !strings.Contains(out, field) {
			t.Errorf("missing %s from projected profile", field)
		}
	}
	for _, field := range []string{"SELECT ", "bindings", "query_text", "auto_parameters", "request_tag", "result_set"} {
		if strings.Contains(out, field) {
			t.Errorf("unexpected %s in projected profile", field)
		}
	}
	for _, cmd := range []string{"plan", "profile"} {
		code, report, diag := invoke(out, cmd, "inspect", "--input", "-")
		if code != 0 || diag != "" || !strings.Contains(report, "LogsByNote") {
			t.Fatalf("%s inspect: %d %s %s", cmd, code, report, diag)
		}
	}
}

func TestInspect(t *testing.T) {
	const plan = `{"planNodes":[{"index":3,"displayName":"Scan","kind":"RELATIONAL","metadata":{"scan_target":"Books","scan_type":"TableScan"},"executionStats":{"scanned_rows":{"total":"0"}}}]}`
	const stats = `{"queryPlan":` + plan + `,"queryStats":{"rows_scanned":"0","optimizer_version":"9"}}`
	for _, input := range []string{plan, stats, `{"stats":` + stats + `}`} {
		for _, kind := range []string{"plan", "profile"} {
			code, out, diag := invoke(input, kind, "inspect", "--input", "-")
			if code != 0 || diag != "" || !json.Valid([]byte(out)) {
				t.Fatalf("%s: %d %s %s", kind, code, out, diag)
			}
			want := `"scan_target":"Books"`
			if kind == "profile" {
				want = `"seek_count":null`
				if !strings.Contains(out, `"scanned_rows":"0"`) {
					t.Errorf("lost zero: %s", out)
				}
			}
			if !strings.Contains(out, want) {
				t.Errorf("missing %s in %s", want, out)
			}
		}
	}
	for _, kind := range []string{"plan", "profile"} {
		code, out, diag := invoke("", kind, "inspect", "--input", "testdata/profile_compare/omni_select_base_r4lts3.json")
		if code != 0 || diag != "" || !strings.Contains(out, "LogsByNote") || strings.Contains(out, "SELECT ") {
			t.Fatalf("%s: %d %s %s", kind, code, out, diag)
		}
	}
}

func TestInspectFailsClosed(t *testing.T) {
	for _, bad := range []struct{ kind, input string }{
		{"plan", `{"planNodes":[]}`},
		{"plan", `{"planNodes":[{"displayName":"Scan"},{"displayName":"Scan"}]}`},
		{"plan", `{"planNodes":[{"displayName":"Scan","childLinks":[{"childIndex":0}]}]}`},
		{"plan", `{"planNodes":[{"displayName":"Scan","childLinks":[{"childIndex":1}]}]}`},
		{"plan", `{"planNodes":[]} {}`},
		{"plan", `{"planNodes":[],"planNodes":[]}`},
		{"profile", `{"stats":{"queryStats":{"optimizer_version":"9","query_text":"sensitive"}}}`},
		{"profile", `{"result_set":{"stats":{"queryStats":{"rows_scanned":"2"}}},"complete":false}`},
		{"profile", `{"queryStats":{"rows_scanned":false}}`},
		{"profile", `{"queryStats":{"rows_scanned":"0"},"queryPlan":{"planNodes":[{"displayName":"Scan"},{"displayName":"Scan"}]}}`},
		{"profile", `{"planNodes":[{"displayName":"Scan","childLinks":[{"childIndex":7}],"executionStats":{"scanned_rows":{"total":"9"}}}]}`},
		{"profile", `{"rowsScanned":true}`},
	} {
		if code, out, diag := invoke(bad.input, bad.kind, "inspect", "--input", "-"); code != 1 || out != "" || diag == "" || strings.Contains(diag, "sensitive") {
			t.Errorf("%s: %d stdout=%q stderr=%q", bad.input, code, out, diag)
		}
	}
}

func TestPlanInspectScanMetadata(t *testing.T) {
	for _, tc := range []struct {
		metadata, method, format string
	}{
		{`{"scan_method":"Batch","scan_format":"Row"}`, "batch", "row"},
		{`{"scan_method":"Batch","execution_method":"Row"}`, "batch", ""},
		{`{"scan_format":"Row"}`, "", "row"},
		{`{}`, "", ""},
		{`{"scan_method":null,"scan_format":""}`, "", ""},
		{`{"scan_method":"","scan_format":null}`, "", ""},
	} {
		t.Run(tc.metadata, func(t *testing.T) {
			plan := `{"planNodes":[{"displayName":"Scan","kind":"RELATIONAL","metadata":` + tc.metadata + `}]}`
			code, out, diag := invoke(plan, "plan", "inspect", "--input", "-")
			if code != 0 || diag != "" {
				t.Fatalf("status=%d stdout=%q stderr=%q", code, out, diag)
			}
			var report struct {
				Operators []map[string]any `json:"operators"`
			}
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatal(err)
			}
			if len(report.Operators) != 1 {
				t.Fatalf("want one operator, got %s", out)
			}
			for key, want := range map[string]string{"scan_method": tc.method, "scan_format": tc.format} {
				got, present := report.Operators[0][key]
				if present != (want != "") || present && got != want {
					t.Errorf("%s = %v (present=%t), want %q (present=%t)", key, got, present, want, want != "")
				}
			}
		})
	}
}

func TestObservePreservesBatchedSeek(t *testing.T) {
	data, err := os.ReadFile("testdata/plan_fixtures/managed_dca_v9.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct{ Plan json.RawMessage }
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	raw := string(fixture.Plan)
	code, masked, diag := invoke(raw, "observe", "mask", "--format", "profile", "--input", "-")
	if code != 0 || diag != "" || !strings.Contains(masked, `"variable":"FirstName'2"`) {
		t.Errorf("masked plan lost its primed binding: code=%d, %s", code, diag)
	}
	for _, input := range []string{raw, masked} {
		code, out, diag := invoke(input, "plan", "inspect", "--input", "-")
		if code != 0 || diag != "" || !strings.Contains(out, `"expression":"($SingerId_1 = $batched_SingerId')"`) || !strings.Contains(out, `"kind":"equality"`) {
			t.Errorf("batched equality not recovered: code=%d, %s", code, diag)
		}
	}
}

func TestProfilePreflightUsage(t *testing.T) {
	status, out, diag := invoke("", "profile", "preflight", "--help")
	if status != 0 || !strings.Contains(out+diag, "Usage of spanalyzer profile preflight:") || !strings.Contains(out+diag, "--fixture") || !strings.Contains(out+diag, "--ddl") || !strings.Contains(out+diag, "--phase-ddl") {
		t.Fatalf("preflight help status=%d, %s%s", status, out, diag)
	}
}
