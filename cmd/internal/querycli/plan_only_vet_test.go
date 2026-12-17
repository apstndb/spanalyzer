package querycli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestVetPlanOnly(t *testing.T) {
	config := filepath.Join(t.TempDir(), "queries.yaml")
	const input = `version: v1alpha
go:
  package: example
catalogs:
- { name: app, kind: spanner }
queries:
- name: Unnamed
  catalog: app
  kind: sql
  sql: SELECT COUNT(*) FROM UNNEST([1])
  result: { struct: CountRow }
- name: Struct
  catalog: app
  kind: sql
  sql: SELECT STRUCT(1 AS x) AS value
  result: { struct: StructRow }
`
	writeTestFile(t, config, input)
	args := []string{"vet", "--config", config, "--output", "json", "--plan-only"}
	var out bytes.Buffer
	if err := run(args, &out, &bytes.Buffer{}); err != nil {
		t.Fatalf("vet --plan-only failed: %v %s", err, out.String())
	}
	var report vetReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Diagnostics) != 2 || len(report.Warnings) != 2 {
		t.Fatalf("expected two visible warnings, got %+v", report)
	}
	for i, want := range []string{"unnamed-spanner-result-field", "unsupported-spanner-result-shape"} {
		d := report.Diagnostics[i]
		if d.Rule != want || d.Stage != "result_decoding" || d.Severity != "warning" || d.Suppressed || d.Suppressible {
			t.Fatalf("unexpected plan-only diagnostic: %+v", d)
		}
	}
	var stderr bytes.Buffer
	if err := run([]string{"vet", "--config", config, "--plan-only"}, &bytes.Buffer{}, &stderr); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"warning: query Unnamed: unnamed-spanner-result-field", "warning: query Struct: unsupported-spanner-result-shape"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("vet text missing %q: %s", want, stderr.String())
		}
	}
	writeTestFile(t, config, input+`- name: Missing
  catalog: app
  kind: sql
  sql: SELECT missing
  result: { struct: MissingRow }
`)
	if err := run(args, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("plan-only vet accepted an invalid query")
	}
}
