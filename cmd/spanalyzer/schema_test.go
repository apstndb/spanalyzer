package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectSchema(t *testing.T) {
	const schema = `CREATE TABLE Contacts(Tenant INT64,Id INT64,Email STRING(64),Note STRING(MAX) DEFAULT('do not copy')) PRIMARY KEY (Tenant,Id DESC);
CREATE INDEX ByName ON Contacts (Tenant, (LOWER(Email))) STORING(Note);
CREATE TABLE Other(Id INT64) PRIMARY KEY(Id);`
	code, out, diag := invoke(schema, "schema", "inspect", "--ddl", "-", "--table", "Contacts", "--column", "id", "--column", "Note", "--column", "Email")
	if code != 0 || diag != "" || !json.Valid([]byte(out)) || strings.Contains(out, "do not copy") || strings.Contains(out, "Other") {
		t.Fatalf("status %d: %s %s", code, out, diag)
	}
	for _, part := range []string{`"implicit":[{"name":"Id","desc":true}]`, `"expression":"LOWER(Email)"`, `"stored":["Note"]`, `"missing":["Email"]`, `"type":{"code":"INT64"}`} {
		if !strings.Contains(out, part) {
			t.Errorf("missing %s in %s", part, out)
		}
	}
	code, out, diag = invoke(schema, "schema", "inspect", "--ddl", "-")
	if code != 0 || diag != "" || strings.Contains(out, `"coverage"`) || !strings.Contains(out, `"regular_indexes":[]`) {
		t.Fatalf("unfiltered: %d %s %s", code, out, diag)
	}
	for _, args := range [][]string{{"--column", "Email"}, {"--table", "absent"}, {"--table", "Other", "--column", "absent"}, {"trailing"}} {
		if code, out, diag := invoke(schema, append([]string{"schema", "inspect", "--ddl", "-"}, args...)...); code == 0 || out != "" || diag == "" {
			t.Errorf("unexpected success %v: %d %s %s", args, code, out, diag)
		}
	}
}

func TestAnalyzeWithExpressionKey(t *testing.T) {
	file := filepath.Join(t.TempDir(), "schema.sql")
	if err := os.WriteFile(file, []byte(`CREATE TABLE T(Id INT64 NOT NULL, Email STRING(MAX)) PRIMARY KEY(Id);
        CREATE INDEX ByEmail ON T((LOWER(Email)));`), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, diag := invoke("", "analyze", "--ddl", file, "--sql", "SELECT Id FROM T WHERE LOWER(Email) = @address", "--param", "address=STRING", "--output", "json")
	if code != 0 || diag != "" || !strings.Contains(out, "INT64") {
		t.Fatalf("logical analysis: %d %s %s", code, out, diag)
	}
	code, out, diag = invoke("", "analyze", "--ddl", file, "--sql", "UPDATE T SET Email = 'a' WHERE Id=1", "--mode", "mutation_count", "--output", "json")
	if code == 0 || out != "" || !strings.Contains(diag, "expression keys are unsupported") {
		t.Fatalf("write estimate without expression accounting: %d %s %s", code, out, diag)
	}
}
