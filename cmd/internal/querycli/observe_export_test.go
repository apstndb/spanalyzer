package querycli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestObserveExportWorkload(t *testing.T) {
	b := filepath.Join(t.TempDir(), "bindings.json")
	base := []string{"--target", "profile", "--input", "-"}
	const typed = `{"type":{"code":"INT64"},"value":"54321"}`
	bind := func(s string) {
		t.Helper()
		if err := os.WriteFile(b, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out, diag bytes.Buffer
	run := func(src string, args ...string) int {
		t.Helper()
		out.Reset()
		diag.Reset()
		return ExportObservation(append(base, args...), strings.NewReader(src), &out, &diag)
	}
	masked := func(sql string) string {
		m, err := json.Marshal(structuralMask.text(sql, false))
		if err != nil {
			t.Fatal(err)
		}
		return string(m)
	}
	const prefix = `{"version":"v1alpha1","dialect":"GOOGLE_STANDARD_SQL","query_stats":{"status":"partial","rows":[{"text_truncated":true},{"text_truncated":false,"sql":`
	const suffix = `}]}}`
	doc := prefix + masked("SELECT `a?b` FROM T WHERE C BETWEEN 43 AND 43 AND F IS NULL AND Z=@id") + suffix
	bind(`{"id":` + typed + `,"mask1":` + typed + `,"mask2":` + typed + `}`)
	full := []string{"--row", "2", "--parameterize", "--bindings", b}
	if code := run(doc, full...); code != 0 {
		t.Fatalf("%d %s %s", code, diag.String(), out.String())
	}
	p, err := readProfileWorkload(out.Bytes(), false)
	if err != nil || len(p) != 1 || p[0].Baseline != "SELECT `a?b` FROM T WHERE C BETWEEN @mask1 AND @mask2 AND F IS NULL AND Z=@id" || p[0].Baseline != p[0].Candidate {
		t.Fatalf("workload %s %v", out.String(), err)
	}
	if run(masked("SELECT Id FROM T")) != 0 {
		t.Fatal(diag.String())
	}
	for _, bad := range []string{
		strings.Replace(doc, "false", "true", 1), strings.Replace(doc, "false", "null", 1),
		strings.Replace(doc, "partial", "denied", 1), strings.Replace(doc, "GOOGLE_STANDARD_SQL", "POSTGRESQL", 1),
		strings.Replace(doc, "v1alpha1", "other", 1), strings.Replace(doc, `"incomplete":false`, `"incomplete":true`, 1),
		doc + "null", strings.Replace(doc, `"sql":`, `"SQL":null,"sql":`, 1),
	} {
		if run(bad, full...) == 0 || out.Len() != 0 {
			t.Fatalf("accepted %s", bad)
		}
	}
	for _, args := range [][]string{{}, {"--row", "1"}, {"--row", "2"}, {"--row", "3"}, {"--row", "2", "--bindings", b}, {"--row", "-1"}, {"--row", "2", "--database", "private"}} {
		if run(doc, args...) == 0 || out.Len() != 0 {
			t.Fatalf("accepted %v", args)
		}
	}
	bind(`{"mask1":` + typed + `}`)
	for _, bad := range []string{
		masked("SELECT F, COUNT(*) FROM T GROUP BY ROLLUP(1)"),
		masked("SELECT F FROM T ORDER BY 1 DESC"), masked("SELECT F, COUNT(*) FROM T GROUP BY 1"),
		masked("SELECT * FROM (SELECT F FROM T ORDER BY (1))"), masked("SELECT @MASK1 + 1"), masked("SELECT * FROM T@{FORCE_INDEX=I} WHERE C = 4"),
		masked("SELECT F FROM T WHERE F = 1 FOR UPDATE"), masked("UPDATE T SET a = 4 WHERE TRUE"),
		masked("SELECT 4; SELECT F FROM T"), masked("SELECT 'private"),
		`{"text":"SELECT 'private'", "incomplete":false}`, `{"text":"SELECT ?"}`, `{"text":"SELECT ?","incomplete":true}`,
	} {
		if run(bad, "--parameterize", "--bindings", b) == 0 || out.Len() != 0 || strings.Contains(diag.String(), "private") || strings.Contains(diag.String(), "54321") {
			t.Fatalf("accepted/leaked %s: %s %s", bad, out.String(), diag.String())
		}
	}
	for _, s := range []string{`{"mask1":{"type":{"code":"INT64"}}}`, `{"mask1":` + typed + `,"mask1":` + typed + `}`, `{"mask1":` + typed + `,"Mask1":` + typed + `}`, "null", "{}", "{}]"} {
		bind(s)
		if run(masked("SELECT 1"), "--parameterize", "--bindings", b) == 0 || out.Len() != 0 {
			t.Fatal(s)
		}
	}
}

func TestExportObservationOptionalArrays(t *testing.T) {
	for _, text := range []string{"SELECT Id FROM T", "SELECT `?` FROM T"} {
		doc, err := json.Marshal(structuralMask.text(text, false))
		if err != nil {
			t.Fatal(err)
		}
		var out, diag bytes.Buffer
		status := ExportObservation([]string{"--input", "-", "--target", "plan", "--ddl", "file.sql"}, bytes.NewReader(doc), &out, &diag)
		if status != 0 || !json.Valid(out.Bytes()) || strings.Contains(out.String(), `"params"`) || strings.Contains(out.String(), "null") || strings.Contains(out.String(), "[]") {
			t.Fatalf("%d %s %s", status, out.String(), diag.String())
		}
	}
	if _, _, ok := exportSQL(exportText{Text: "SELECT ?alias"}, true); ok {
		t.Error("accepted merged parameter name")
	}
}
