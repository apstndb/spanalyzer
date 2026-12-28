package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDDLOnly(t *testing.T) {
	script := filepath.Join(t.TempDir(), "mixed.sql")
	table := "CREATE TABLE T (Id INT64 NOT NULL, Name STRING(16)) PRIMARY KEY (Id)"
	index := "CREATE INDEX ByName ON T (Name)"
	mixed := table + ";\n/* seed; */ INSERT INTO T(Id,Name) VALUES (4,'a;b');\n" + index + ";\n"
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(script, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(mixed)
	classify := []string{"analyze", "--mode", "classify_sql", "--sql-file", script, "--ddl-only", "--output", "sql"}
	if code, out, err := invoke("", classify...); code != 0 || out != table+";\n"+index+";\n" {
		t.Fatalf("classify %d %q %s", code, out, err)
	}
	for _, args := range [][]string{{"schema", "inspect", "--ddl", script, "--update-budget", "--table", "T"}, {"analyze", "--ddl", script, "--sql", "SELECT Id FROM T", "--output", "json"}} {
		if code, _, _ := invoke("", args...); code == 0 {
			t.Fatalf("accepted seed by default %v", args)
		}
		if code, out, err := invoke("", append(args, "--ddl-only")...); code != 0 || !json.Valid([]byte(out)) || strings.Contains(out, "a;b") {
			t.Fatalf("%v %d %s %s", args, code, out, err)
		}
	}
	if code, _, diag := invoke(mixed, "schema", "inspect", "--ddl", "-", "--ddl-only"); code != 0 {
		t.Fatal(diag)
	}
	for _, bad := range []string{mixed + " SELECT 1", mixed + " UPDATE T SET", mixed + " BEGIN TRANSACTION", "INSERT INTO T (Id) VALUES(1)", ""} {
		write(bad)
		if code, out, diag := invoke("", classify...); code == 0 || out != "" || diag == "" {
			t.Fatalf("accepted %q %d %s %s", bad, code, out, diag)
		}
	}
}
func TestExportObservedConfig(t *testing.T) {
	dir := t.TempDir()
	put := func(path, data string) string {
		t.Helper()
		path = filepath.Join(dir, path)
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	put("t.sql", "CREATE TABLE T(Id INT64 NOT NULL) PRIMARY KEY (Id)")
	code, mask, diag := invoke("SELECT Id FROM T WHERE Id < 2345 AND Id IN UNNEST(@ids)", "observe", "mask", "--input", "-")
	if code != 0 || strings.Contains(mask, "2345") {
		t.Fatal(mask, diag)
	}
	file := put("bindings.json", `{"mask1":{"type":{"code":"INT64"}},"ids":{"type":{"code":"ARRAY","arrayElementType":{"code":"INT64"}}}}`)
	code, config, diag := invoke(mask, "observe", "export", "--input", "-", "--parameterize", "--bindings", file, "--target", "plan", "--ddl", "t.sql")
	if code != 0 || !strings.Contains(config, "@mask1") || strings.Contains(config, "2345") || !strings.Contains(diag, "Substituted 1") {
		t.Fatal(config, diag)
	}
	path := put("config.yaml", config)
	for _, args := range [][]string{{"vet"}, {"codegen", "explain"}} {
		if code, out, diag := invoke("", append(args, "--config", path, "--output", "json")...); code != 0 || !json.Valid([]byte(out)) {
			t.Fatalf("%v: %s %s", args, out, diag)
		}
	}
}
