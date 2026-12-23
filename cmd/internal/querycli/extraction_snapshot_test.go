package querycli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

const (
	sampleRevision = "0123456789abcdef0123456789abcdef01234567"
	otherRevision  = "0123456789abcdef0123456789abcdef01234568"
	sampleSnapshot = `"snapshot":{"github_repository":"example/sql-workload","commit":"` + sampleRevision + `","as_of":"2026-12-23","branch":"release/main","branch_head":"` + otherRevision + `"}`
	sampleSource   = `{"version":"v1alpha1",` + sampleSnapshot + `,
  "origins":[{"target_id":"query/Q","sql_sha256":"%s","source":"db/odd #?%%.go","lines":{"start":3,"end":8},"fidelity":"substituted","reason":"fixed value","original_sql":"SELECT dynamicProjection"}],
  "unanalysed":[{"source":"db/users.go","reason":"runtime only","lines":{"start":9,"end":9}},{"source":"whole.sql","reason":"unknown"}]}`
)

func TestExtractionSnapshotOutputs(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "sample.yaml")
	writeTestFile(t, config, `version: v1alpha
go: {package: demo}
catalogs:
- {name: analytics, kind: bigquery}
queries:
- {name: Q, catalog: analytics, kind: sql, sql: SELECT 1 AS value, result: {struct: ValueRow}}
`)
	src := fmt.Sprintf(sampleSource, planReportDigest("SELECT 1 AS value"))
	writeTestFile(t, filepath.Join(dir, "sample.json"), src)
	const root = "https://github.com/example/sql-workload/blob/" + sampleRevision + "/"
	for _, opts := range [][]string{{"--output", "json"}, {"--summary", "--output", "json"}, {"--output", "yaml"}, {"--output", "markdown"}} {
		args := append([]string{"plan-report", "--config", config, "--stable", "--extraction-manifest", "sample.json"}, opts...)
		var out bytes.Buffer
		if err := run(args, &out, &bytes.Buffer{}); err != nil {
			t.Fatalf("%s: %v", opts, err)
		}
		got := out.String()
		for _, want := range []string{root + "db/odd%20%23%3F%25.go#L3-L8", root + "db/users.go#L9", root + "whole.sql", planReportDigest(src), "2026-12-23", "release/main", otherRevision, "different"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s missing %q", opts, want)
			}
		}
		if strings.Contains(got, "dynamicProjection") == (opts[0] == "--summary") || strings.Contains(got, "blob/release/") || strings.Contains(got, "blob/"+otherRevision) {
			t.Errorf("wrong SQL projection or snapshot for %s", opts)
		}
		if opts[len(opts)-1] == "markdown" && strings.Count(got, "[source](<"+root) != 4 {
			t.Errorf("expected two origins (index and target) and two gaps:\n%s", got)
		}
	}
}

func TestExtractionSnapshotInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "extraction.json")
	valid := fmt.Sprintf(sampleSource, planReportDigest("SELECT 1 AS value"))
	for _, replace := range [][2]string{
		{sampleSnapshot, `"snapshot":null`},
		{sampleSnapshot, `"snapshot":{}`},
		{"example/sql-workload", "example/.."},
		{"example/sql-workload", "https://example.org/sql"},
		{"example/sql-workload", "org/extra/name"},
		{"example/sql-workload", "org/n%2Fame"},
		{sampleRevision, "main"},
		{otherRevision, "abcdef0"},
		{"2026-12-23", "2026-02-30"},
		{"release/main", "../main"},
		{`,"branch":"release/main"`, ""},
		{`,"branch_head":"` + otherRevision + `"`, ""},
		{`"branch_head"`, `"branch_head":null,"branch_head"`},
		{`"branch"`, `"Branch"`},
		{`"target_id"`, `"commit":"` + otherRevision + `","target_id"`},
		{`"target_id"`, `"permalink":"https://example.org/` + sampleRevision + `/other","target_id"`},
		{`"source":"whole.sql"`, `"permalink":"https://example.org/` + sampleRevision + `/other","source":"whole.sql"`},
		{`"source":"whole.sql"`, `"source":"../whole.sql"`},
	} {
		bad := strings.Replace(valid, replace[0], replace[1], 1)
		writeTestFile(t, path, bad)
		if _, err := loadExtraction(path); bad == valid || err == nil {
			t.Errorf("accepted replacement %q", replace)
		}
	}
}

func TestExtractionSnapshotRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bound.json")
	valid := fmt.Sprintf(sampleSource, planReportDigest("SELECT 1 AS value"))
	const root = "https://github.com/example/sql-workload/blob/" + sampleRevision + "/"
	for _, tc := range []struct{ src, relation string }{
		{strings.Replace(valid, otherRevision, sampleRevision, 1), "matches"},
		{strings.Replace(valid, `,"branch":"release/main","branch_head":"`+otherRevision+`"`, "", 1), ""},
	} {
		writeTestFile(t, path, tc.src)
		m, err := loadExtraction(path)
		if err != nil {
			t.Fatal(err)
		}
		if m.BranchRelation != tc.relation || m.Origins[0].Commit != sampleRevision || m.Origins[0].Permalink != root+"db/odd%20%23%3F%25.go#L3-L8" || m.Unanalysed[1].Permalink != root+"whole.sql" {
			t.Fatalf("wrong revision: %+v", m)
		}
		// Explicit metadata matching the generated link is unambiguous.
		bound, err := json.Marshal(m.extractionManifest)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, string(bound))
		reloaded, err := loadExtraction(path)
		if err != nil || reloaded.BranchRelation != tc.relation || reloaded.Origins[0].Permalink != m.Origins[0].Permalink || reloaded.ManifestSHA256 != planReportDigest(string(bound)) {
			t.Fatalf("reload: %v, %v", reloaded, err)
		}
	}
}

func TestExtractionSnapshotMarkdownLines(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manifest.json")
	input := fmt.Sprintf(sampleSource, planReportDigest("SELECT 1 AS value"))
	input = strings.NewReplacer("odd #?%.go", "query?.Md", "users.go", "user.markdown", "whole.sql", "README.md").Replace(input)
	writeTestFile(t, file, input)
	m, err := loadExtraction(file)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "https://github.com/example/sql-workload/blob/" + sampleRevision + "/"
	const want = prefix + "db/query%3F.Md?plain=1#L3-L8"
	if m.Origins[0].Permalink != want || m.Unanalysed[0].Permalink != prefix+"db/user.markdown?plain=1#L9" || m.Unanalysed[1].Permalink != prefix+"README.md" {
		t.Fatalf("unexpected Markdown links: %+v", m.extractionManifest)
	}
	var md strings.Builder
	m.markdown(&md)
	if !strings.Contains(md.String(), "[source](<"+want+">)") {
		t.Fatal(md.String())
	}
	check := func(manifest extractionManifest, ok bool) {
		t.Helper()
		data, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, file, string(data))
		if _, err := loadExtraction(file); (err == nil) != ok {
			t.Errorf("unexpected validation for %s: %v", data, err)
		}
	}
	check(m.extractionManifest, true)
	for _, wrong := range []string{"", "?plain=0", "?plain=1&extra=2"} {
		m.Origins[0].Permalink = strings.Replace(want, "?plain=1", wrong, 1)
		check(m.extractionManifest, false)
	}
	m.Origins[0].Permalink = want
	m.Unanalysed = nil
	m.Snapshot = nil
	check(m.extractionManifest, false)
	m.Origins[0].Permalink = strings.Replace(want, "?plain=1", "", 1)
	check(m.extractionManifest, true)
}
