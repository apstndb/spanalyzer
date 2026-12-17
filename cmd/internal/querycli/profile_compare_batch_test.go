package querycli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfileCompareBatch(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "batch.json")
	absolute := func(name string) string {
		t.Helper()
		full, err := filepath.Abs(profileFixture(name))
		if err != nil {
			t.Fatal(err)
		}
		return full
	}
	rel, err := filepath.Rel(dir, absolute("update_zero_base"))
	if err != nil {
		t.Fatal(err)
	}
	pairs := [...]profilePairFiles{
		{absolute("update_base"), absolute("update_index")},
		{rel, absolute("update_zero_index")},
	}
	write := func() {
		t.Helper()
		data, err := json.Marshal(profileBatchManifest{Version: "v1alpha1", Pairs: pairs[:]})
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, manifest, string(data))
	}
	write()
	var out bytes.Buffer
	args := []string{"profile-compare", "--batch", manifest}
	if err := run(args, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var report profileBatchComparison
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Version != "v1alpha1" || len(report.Comparisons) != 2 {
		t.Fatalf("invalid batch report: %+v", report)
	}
	for i, count := range []int64{2, 0} {
		got := report.Comparisons[i].AffectedRows
		if got == nil || *got != count {
			t.Fatalf("pair %d affected_rows = %v", i+1, got)
		}
	}
	pairs[1].Candidate = absolute("update_index")
	write()
	out.Reset()
	if err := run(args, &out, &bytes.Buffer{}); err == nil ||
		!strings.Contains(err.Error(), "PROFILE pair 2") || out.Len() != 0 {
		t.Fatalf("expected failed pair and no partial output, got %v, %s", err, out.String())
	}

	writeTestFile(t, manifest, `{"version":"v1alpha1","pairs":[{"baseline":"first.json","Baseline":"second.json","candidate":"third.json"}]}`)
	if err := run(args, &out, &bytes.Buffer{}); err == nil ||
		!strings.Contains(err.Error(), "pair 1: duplicate field") || out.Len() != 0 {
		t.Fatalf("expected duplicate path error and no report, got %v, %s", err, out.String())
	}
}

func TestProfileReadWorkloadValidation(t *testing.T) {
	const base = `{"version":"v1alpha1","pairs":[{
		"case_id":"wide",
		"baseline_sql":"SELECT @id AS id",
		"candidate_sql":"SELECT @id AS renamed",
		"bindings":{"id":{"type":{"code":"INT64"},"value":"1"}}
	}]}`
	for _, tt := range []struct{ name, manifest, want string }{
		{"valid", base, ""},
		{"reject write", strings.Replace(base, "SELECT @id AS renamed", "DELETE FROM T WHERE Id=@id", 1), "read-only queries"},
		{"reject wrong bindings", strings.Replace(base, "SELECT @id AS renamed", "SELECT @other AS id", 1), "binding"},
		{"reject multi-statement", strings.Replace(base, "SELECT @id AS renamed", "SELECT @id; SELECT @id", 1), "one parseable"},
		{"reject duplicate binding", strings.Replace(base, `"id":{"type"`, `"id":{},"id":{"type"`, 1), "pair 1: duplicate field"},
		{"reject duplicate manifest field", strings.Replace(base, `"pairs":`, `"PAIRS":[],"pairs":`, 1), "duplicate field"},
		{"reject malformed typed value", strings.Replace(base, `"value":"1"`, `"value":"x"`, 1), "invalid typed binding"},
		{"execution SQL", strings.Replace(base, `"bindings"`, `"baseline_execution_sql":"@{OPTIMIZER_VERSION=9} SELECT @id AS id","candidate_execution_sql":"SELECT @ID AS renamed","bindings"`, 1), ""},
		{"reject blank execution SQL", strings.Replace(base, `"bindings"`, `"candidate_execution_sql":" ","bindings"`, 1), "empty candidate_execution_sql"},
		{"reject write execution SQL", strings.Replace(base, `"bindings"`, `"baseline_execution_sql":"DELETE FROM T WHERE Id=@id","bindings"`, 1), "read-only queries"},
		{"reject execution binding drift", strings.Replace(base, `"bindings"`, `"candidate_execution_sql":"SELECT @id AS renamed, @extra AS x","bindings"`, 1), "binding"},
		{"reject unparseable execution SQL", strings.Replace(base, `"bindings"`, `"baseline_execution_sql":"SELECT FROM","bindings"`, 1), "one parseable"},
		{"reject duplicate execution field", strings.Replace(base, `"bindings"`, `"baseline_execution_sql":"SELECT @id AS id","Baseline_Execution_SQL":"SELECT @id AS id","bindings"`, 1), "duplicate field"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readProfileWorkload([]byte(tt.manifest), false)
			if tt.want == "" {
				if err != nil || len(got) != 1 || len(got[0].params) != 1 {
					t.Fatalf("valid pair: %v, %v", got, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want %q, got %v", tt.want, err)
			}
		})
	}
}

func TestProfileCompareCaptureFlags(t *testing.T) {
	for _, tt := range []struct {
		flags []string
		want  string
	}{
		{[]string{"--capture", "workload.json"}, "--capture requires --database"},
		{[]string{"--capture", "workload.json", "--batch", "batch.json"}, "--capture cannot be combined"},
		{[]string{"--batch", "batch.json", "--baseline", "summary.json"}, "--batch cannot be combined"},
		{[]string{"--database", "projects/p/instances/i/databases/d"}, "--database requires --capture"},
		{[]string{"--batch", "batch.json", "--repeat", "2"}, "--warmup and --repeat require --capture"},
		{[]string{"--baseline", "a.json", "--candidate", "b.json", "--warmup", "0"}, "--warmup and --repeat require --capture"},
		{[]string{"--capture", "workload.json", "--repeat", "0"}, "--repeat at least 1"},
		{[]string{"--capture", "workload.json", "--warmup", "-1"}, "--warmup must be at least 0"},
		{[]string{"--capture", "workload.json", "--repeat", "99999999999999999999"}, "invalid value"},
	} {
		if err := run(append([]string{"profile-compare"}, tt.flags...), &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("%v: want %q, got %v", tt.flags, tt.want, err)
		}
	}
}

func TestProfileSameRowsAcrossRounds(t *testing.T) {
	first, err := loadProfile(profileFixture("select_base"))
	if err != nil {
		t.Fatal(err)
	}
	// Column names may differ; types and the row multiset may not.
	renamed, err := loadProfile(profileFixture("select_renamed"))
	if err != nil {
		t.Fatal(err)
	}
	if err := sameProfileRows(first, renamed); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, tc := range []struct {
		label string
		edit  func(capture, stats map[string]any)
		want  string
	}{
		{"dropped row", func(capture, stats map[string]any) {
			rs := capture["result_set"].(map[string]any)
			rs["rows"] = rs["rows"].([]any)[:1]
			stats["queryStats"].(map[string]any)["rows_returned"] = "1"
		}, "row multiset differs from the first measured round (2 rows, now 1)"},
		{"changed value", func(capture, _ map[string]any) {
			rows := capture["result_set"].(map[string]any)["rows"].([]any)
			rows[0].([]any)[0] = "99"
		}, "row multiset differs"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			edited, err := loadProfile(editProfileFixture(t, dir, "select_renamed", tc.edit))
			if err != nil {
				t.Fatal(err)
			}
			if err := sameProfileRows(first, edited); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
	edited, err := loadProfile(editProfileFixture(t, dir, "select_renamed", func(capture, _ map[string]any) {
		fields := capture["result_set"].(map[string]any)["metadata"].(map[string]any)["rowType"].(map[string]any)["fields"].([]any)
		fields[0].(map[string]any)["type"] = map[string]any{"code": "STRING"}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := sameProfileRows(first, edited); err == nil || !strings.Contains(err.Error(), "row type differs") {
		t.Fatalf("changed row type: %v", err)
	}
}

// Unscheduled reports keep their earlier shape.
func TestProfileUnscheduledReportShape(t *testing.T) {
	data, err := json.Marshal(profileBatchComparison{Version: "v1alpha1", Comparisons: []profileComparison{{CaseID: "c"}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "schedule") || strings.Contains(string(data), "samples") || strings.Contains(string(data), "sample_summary") {
		t.Fatalf("unscheduled report: %s", data)
	}
}
