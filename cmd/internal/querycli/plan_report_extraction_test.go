package querycli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/internal/querygen"
)

func TestExtractionManifestOutputs(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "querygen.yaml")
	writeTestFile(t, config, `version: v1alpha
go:
  package: sample
catalogs:
- name: analytics
  kind: bigquery
queries:
- name: Q
  catalog: analytics
  kind: sql
  sql: SELECT 1 AS value
  result:
    struct: ValueRow
`)
	digest := planReportDigest("SELECT 1 AS value")
	manifest := fmt.Sprintf(`{"version":"v1alpha1","origins":[{"target_id":"query/Q","sql_sha256":"%s","source":"pkg/store.go","lines":{"start":3,"end":8},"fidelity":"substituted","symbol":"Repo.Select","commit":"0123456789abcdef0123456789abcdef01234567","permalink":"https://example.org/repo/blob/0123456789abcdef0123456789abcdef01234567/pkg/store.go#L3","original_sql":"SELECT dynamicProjection","reason":"dynamic ordering"}],"unanalysed":[{"source":"pkg/missing.go","reason":"unknown branches"}]}`, digest)
	path := filepath.Join(dir, "extraction.json")
	writeTestFile(t, path, manifest)
	for _, opts := range [][]string{{"--output", "json"}, {"--summary", "--output", "json"}, {"--output", "yaml"}, {"--output", "markdown"}} {
		args := append([]string{"plan-report", "--stable", "--config", config}, opts...)
		var bare, out bytes.Buffer
		if err := run(args, &bare, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(bare.String(), "extraction") {
			t.Fatal("absent input changed report")
		}
		if err := run(append(args, "--extraction-manifest", "extraction.json"), &out, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{"Repo.Select", "0123456789abcdef0123456789abcdef01234567", "example.org", "pkg/store.go", "unknown branches", "query/Q", "substituted", "skipped"} {
			if !strings.Contains(out.String(), s) {
				t.Errorf("missing %q", s)
			}
		}
		if strings.Contains(out.String(), "dynamicProjection") == (opts[0] == "--summary") {
			t.Fatal("wrong source SQL visibility")
		}
		if !strings.Contains(out.String(), planReportDigest(manifest)) {
			t.Fatal("missing manifest digest")
		}
		if opts[len(opts)-1] == "markdown" {
			const link = "[source](<https://example.org/repo/blob/0123456789abcdef0123456789abcdef01234567/pkg/store.go#L3>)"
			start, target, ok := strings.Cut(out.String(), "## Q\n")
			if !ok || !strings.Contains(start, link) || !strings.Contains(target, link) || !strings.Contains(target, "Repo.Select") || !strings.Contains(target, "pkg/store.go") || !strings.Contains(start, "```sql\n    SELECT dynamicProjection\n    ```") || strings.Contains(target, "dynamicProjection") {
				t.Errorf("incorrect SQL source placement:\n%s", out.String())
			}
		}
		if opts[len(opts)-1] == "json" {
			var a, b map[string]json.RawMessage
			if err := json.Unmarshal(bare.Bytes(), &a); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(out.Bytes(), &b); err != nil {
				t.Fatal(err)
			}
			if len(b) != len(a)+1 || b["extraction"] == nil {
				t.Fatal("expected only extraction to be added")
			}
			for key, v := range a {
				if !bytes.Equal(v, b[key]) {
					t.Errorf("unrelated field %s changed", key)
				}
			}
		}
	}
	for _, invalid := range []string{
		strings.Replace(manifest, "0123456789abcdef0123456789abcdef01234567", strings.Repeat("f", 40), 1),
		strings.ReplaceAll(manifest, "0123456789abcdef0123456789abcdef01234567", "main"),
		strings.Replace(manifest, "https://", "http://", 1),
		strings.Replace(manifest, "https://", "https://secret@example.com/", 1),
		strings.Replace(manifest, "Repo.Select", "  ", 1),
		strings.Replace(manifest, `"symbol":`, `"ſymbol":"Other","symbol":`, 1),
		strings.Replace(manifest, "substituted", "verbatim", 1),
		strings.Replace(manifest, `"Repo.Select"`, `null`, 1),
		strings.Replace(manifest, `"symbol":`, `"symbol":"Other","symbol":`, 1),
		strings.Replace(manifest, `"unanalysed":`, `"unanalysed":[],"unanalysed":`, 1),
		strings.Replace(manifest, `"source":`, `"Source":"elsewhere","source":`, 1),
		strings.Replace(manifest, `"start":3`, `"start":2,"start":3`, 1),
		strings.Replace(manifest, digest, strings.Repeat("a", 64), 1), strings.Replace(manifest, "query/Q", "query/Unknown", 1),
		strings.Replace(manifest, "pkg/store.go", "../store.go", 1), strings.Replace(manifest, "pkg/store.go", "pkg/store.go ", 1),
		strings.Replace(strings.Replace(manifest, "substituted", "verbatim", 1), "dynamic ordering", "  ", 1), strings.Replace(manifest, `"start":3`, `"start":9`, 1),
		strings.Replace(manifest, "substituted", "unverified", 1), strings.Replace(manifest, "dynamic ordering", "", 1), manifest + " {}",
	} {
		writeTestFile(t, path, invalid)
		var out bytes.Buffer
		if err := run([]string{"plan-report", "--config", config, "--extraction-manifest", path}, &out, &bytes.Buffer{}); err == nil || out.Len() != 0 {
			t.Fatal("accepted invalid manifest or emitted partial output")
		}
	}
}

func TestExtractionEnumeratedVariantsAndUnanalysedSources(t *testing.T) {
	dir := t.TempDir()
	plan := &querygen.QueryCodegenPlan{Queries: []querygen.QueryCodegenPlanQuery{{Name: "List", Variants: []querygen.QueryCodegenPlanQueryVariant{
		{Label: "ascending", SQL: "SELECT 1 ORDER BY 1 ASC"}, {Label: "descending", SQL: "SELECT 1 ORDER BY 1 DESC"},
	}}}}
	queries := querygen.ExpandPlanReportQueries(plan.Queries)
	m := extractionManifest{Version: "v1alpha1"}
	for _, q := range queries {
		target, _ := initialReportQuery(q, querygen.QueryCodegenQuery{})
		m.Origins = append(m.Origins, sqlOrigin{sourceLocation: sourceLocation{Source: "app/orders.go"}, TargetID: target.TargetID, SQLSHA256: target.SQLSHA256, Fidelity: "enumerated"})
	}
	check := func(ok bool) {
		t.Helper()
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dir, "manifest.json"), string(data))
		evidence, err := readExtractionManifest(dir, "manifest.json", querygen.QueryCodegenConfig{}, plan)
		if (err == nil) != ok {
			t.Fatalf("unexpected validation: %v", err)
		}
		if ok && len(evidence.Unanalysed) != len(m.Unanalysed) {
			t.Fatal("unanalysed entries were lost")
		}
		if ok && (evidence.ManifestSHA256 != planReportDigest(string(data)) || evidence.Attestation != "caller") {
			t.Fatal("missing caller attestation or byte digest")
		}
	}
	check(true)
	m.Origins = append(m.Origins, m.Origins[0])
	check(false)
	m.Origins = m.Origins[:2]
	m.Origins[1].SQLSHA256 = m.Origins[0].SQLSHA256
	check(false)
	m.Origins = nil
	plan.Queries = nil
	m.Unanalysed = []sourceGap{{sourceLocation: sourceLocation{Source: "app/orders.go"}, Reason: "runtime branch"}}
	m.Unanalysed = append(m.Unanalysed, m.Unanalysed[0])
	check(true)
	gaps := extractionSchema(false)["properties"].(map[string]any)["unanalysed"].(map[string]any)
	if gaps["uniqueItems"] == true {
		t.Fatal("schema rejects identical unanalysed entries")
	}
}

func TestExtractionFederatedInnerSQL(t *testing.T) {
	dir := t.TempDir()
	config := querygen.QueryCodegenConfig{Queries: []querygen.QueryCodegenQuery{{Name: "Lookup", Federated: querygen.QueryCodegenFederatedQuery{InnerSQL: "SELECT 1"}}}}
	plan := &querygen.QueryCodegenPlan{Queries: []querygen.QueryCodegenPlanQuery{{Name: "Lookup", SQL: "SELECT outer_col"}}}
	for _, sql := range []string{"SELECT 1", "SELECT outer_col"} {
		data := fmt.Sprintf(`{"version":"v1alpha1","origins":[{"target_id":"query/Lookup#inner","sql_sha256":"%s","source":"app.sql","fidelity":"verbatim"}]}`, planReportDigest(sql))
		writeTestFile(t, filepath.Join(dir, "manifest.json"), data)
		_, err := readExtractionManifest(dir, "manifest.json", config, plan)
		if (err == nil) != (sql == "SELECT 1") {
			t.Fatalf("SQL %q: %v", sql, err)
		}
	}
}

func TestExtractionTemplateOrigin(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "schema.sql"), "CREATE TABLE Logs (Id INT64 NOT NULL, Note STRING(MAX)) PRIMARY KEY (Id)")
	config, err := querygen.ParseQueryCodegenConfigYAML([]byte(`version: v1alpha
go:
  package: sample
catalogs:
- { name: app, kind: spanner, ddl: schema.sql }
queries:
- name: List
  catalog: app
  kind: sql
  sql: |
    SELECT Id FROM Logs WHERE TRUE /*?optional:note*/ AND Note = @note /*?end*/
  params:
  - { name: note, type: STRING, optional: omit_when_null }
  result: { struct: Row }
`))
	if err != nil {
		t.Fatal(err)
	}
	plan := querygen.BuildQueryCodegenReportPlan(config, dir)
	if len(plan.Queries) != 1 || len(plan.Queries[0].Variants) != 2 {
		t.Fatalf("expected two SQL shapes: %+v", plan.Queries)
	}
	digest := planReportDigest(config.Queries[0].SQL)
	for _, tt := range []struct {
		name   string
		origin string
		ok     bool
	}{
		{"parent template", fmt.Sprintf(`"target_id":"query/List","template_sha256":"%s"`, digest), true},
		{"wrong digest", fmt.Sprintf(`"target_id":"query/List","template_sha256":"%s"`, planReportDigest("changed")), false},
		{"wrong parent", fmt.Sprintf(`"target_id":"query/Other","template_sha256":"%s"`, digest), false},
		{"noncanonical variant", fmt.Sprintf(`"target_id":"query/List/variant/off","template_sha256":"%s"`, digest), false},
		{"template passed as expanded SQL", fmt.Sprintf(`"target_id":"query/List","sql_sha256":"%s"`, digest), false},
		{"two digest scopes", fmt.Sprintf(`"target_id":"query/List","sql_sha256":"%s","template_sha256":"%s"`, digest, digest), false},
		{"empty SQL digest with template digest", fmt.Sprintf(`"target_id":"query/List","sql_sha256":"","template_sha256":"%s"`, digest), false},
		{"null SQL digest with template digest", fmt.Sprintf(`"target_id":"query/List","sql_sha256":null,"template_sha256":"%s"`, digest), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := `{"version":"v1alpha1","origins":[{"source":"app/list.go","fidelity":"enumerated",` + tt.origin + `}]}`
			writeTestFile(t, filepath.Join(dir, "manifest.json"), data)
			evidence, err := readExtractionManifest(dir, "manifest.json", config, plan)
			if (err == nil) != tt.ok {
				t.Fatalf("readExtractionManifest: %v", err)
			}
			if tt.ok {
				var b strings.Builder
				evidence.markdown(&b)
				if !strings.Contains(b.String(), "`query/List` (SQL template)") || evidence.Origins[0].SQLSHA256 != "" {
					t.Fatalf("expected template-scoped evidence, got %s", b.String())
				}
			}
		})
	}

	for _, expanded := range querygen.ExpandPlanReportQueries(plan.Queries) {
		target, _ := initialReportQuery(expanded, config.Queries[0])
		t.Run(target.TargetID, func(t *testing.T) {
			manifest := fmt.Sprintf(`{"version":"v1alpha1","origins":[
				{"target_id":"query/List","template_sha256":%q,"source":"app/template.go","fidelity":"enumerated"},
				{"target_id":%q,"sql_sha256":%q,"source":"app/variant.go","fidelity":"verbatim"}
			]}`, digest, target.TargetID, target.SQLSHA256)
			writeTestFile(t, filepath.Join(dir, "manifest.json"), manifest)
			_, err := readExtractionManifest(dir, "manifest.json", config, plan)
			if target.TargetID == "query/List" {
				if err == nil || !strings.Contains(err.Error(), "duplicate extraction target") {
					t.Fatalf("expected duplicate origin for the canonical ID, got %v", err)
				}
			} else if err != nil {
				t.Fatalf("expected the template and distinct variant to coexist: %v", err)
			}
		})
	}
}

func TestExtractionMarkdownDelimiters(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	o := sqlOrigin{
		sourceLocation: sourceLocation{Source: "dir/a`.go"},
		Symbol:         "`symbol`", TargetID: "query/Q", Commit: commit, Fidelity: "substituted",
		Reason: "reason\n# fake", OriginalSQL: "SELECT 'x';\r\n```\r# fake",
		Permalink: "https://example.org/" + commit + "/q#L4>)[more](<https://example.net",
	}
	bad := o
	bad.Permalink += "\\"
	if err := bad.validate(nil); err == nil {
		t.Fatal("trailing backslash would escape the Markdown link terminator")
	}
	if err := o.validate(nil); err != nil {
		t.Fatal(err)
	}
	e := extractionEvidence{extractionManifest: extractionManifest{Origins: []sqlOrigin{o}}}
	var b strings.Builder
	e.markdown(&b)
	got := b.String()
	for _, s := range []string{"`` `symbol` ``", "````sql\n    SELECT 'x';\n    ```\n    # fake\n    ````", "%3E)[more](%3C", "reason\\n# fake"} {
		if !strings.Contains(got, s) {
			t.Errorf("missing %q in %s", s, got)
		}
	}
	if strings.Contains(got, "\n# fake") || strings.Contains(got, ">)[more](<") {
		t.Error("unsafe Markdown from caller")
	}
}

func TestExtractionMarkdownWhitespace(t *testing.T) {
	for value, want := range map[string]string{
		" padded ": "`  padded  `",
		" one":     "` one`",
		"  ":       "`  `",
		"a`b":      "``a`b``",
	} {
		if got := extractionCode(value); got != want {
			t.Errorf("code for %q = %q, want %q", value, got, want)
		}
	}
}
