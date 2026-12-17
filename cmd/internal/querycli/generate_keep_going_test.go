package querycli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateKeepGoingReportsEveryFailedTarget(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "queries.yaml")
	output := filepath.Join(dir, "out.go")
	writeTestFile(t, cfg, `version: v1alpha
go: {package: db, out: out.go}
catalogs:
- {name: app, kind: spanner}
queries:
- {name: First, catalog: app, kind: sql, sql: SELECT 1, result: {struct: FirstRow}}
- {name: Good, catalog: app, kind: sql, sql: SELECT 1 AS x, result: {struct: GoodRow}}
- {name: Last, catalog: app, kind: sql, sql: SELECT 2, result: {struct: LastRow}}
`)
	writeTestFile(t, output, "sentinel")
	for _, cmd := range []string{"generate", "check"} {
		for _, target := range []string{output, "-"} {
			var out, stderr bytes.Buffer
			err := run([]string{cmd, "--keep-going", "--config", cfg, "--out", target}, &out, &stderr)
			if err == nil || strings.Count(err.Error(), "query First:") != 1 || strings.Count(err.Error(), "query Last:") != 1 || strings.Contains(err.Error(), "query Good:") || out.Len() != 0 {
				t.Fatalf("%s: stdout %q, error %v", cmd, out.String(), err)
			}
		}
		err := run([]string{cmd, "--config", cfg}, &bytes.Buffer{}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "query First:") || strings.Contains(err.Error(), "query Last:") {
			t.Fatalf("default %s: %v", cmd, err)
		}
	}
	data, err := os.ReadFile(output)
	if err != nil || string(data) != "sentinel" {
		t.Fatalf("output %q, %v", data, err)
	}
	src, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, cfg, strings.NewReplacer("sql: SELECT 1,", "sql: SELECT 1 AS first,", "sql: SELECT 2,", "sql: SELECT 2 AS last,").Replace(string(src)))
	if err := run([]string{"check", "--keep-going", "--config", cfg}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("stale output accepted")
	}
	for _, cmd := range []string{"generate", "check"} {
		if err := run([]string{cmd, "--keep-going", "--config", cfg}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}
}
