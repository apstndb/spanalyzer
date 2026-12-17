package analyze

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/protobuf/encoding/protojson"
)

// TestRunDialectSQLFunctionRowType loads SQL UDFs from a DDL file through the
// normal spanner-analyzer entry and infers the row type of a query that calls
// them with an omitted default, a named argument, a dependency and a view.
func TestRunDialectSQLFunctionRowType(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.sql")
	writeSQLFunctionTestFile(t, path, `CREATE SCHEMA app;
CREATE FUNCTION app.score(base INT64, bonus INT64 DEFAULT 10, note STRING DEFAULT NULL) AS (base + bonus + IFNULL(LENGTH(note), 0));
CREATE FUNCTION app.label(base INT64) RETURNS STRING AS (CAST(app.score(base) AS STRING));
CREATE TABLE Players (Id INT64 NOT NULL, Points INT64) PRIMARY KEY (Id);
CREATE VIEW PlayerScores SQL SECURITY INVOKER AS SELECT Players.Id, app.score(Players.Points) AS Score FROM Players;
`)
	ddlPath, ddl, err := readDDL(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := runDialect("spanner", ddlPath, ddl,
		"SELECT app.score(1) AS defaulted, app.score(1, note => 'x') AS named, app.label(2) AS label, (SELECT MAX(Score) FROM PlayerScores) AS viewed",
		[]string{"spanner_type"}, "query", "json", nil, nil, nil, nil, nil, defaultGoStructOptionsForTest())
	if err != nil {
		t.Fatalf("runDialect() error = %v", err)
	}
	var row spannerpb.StructType
	if err := protojson.Unmarshal([]byte(out), &row); err != nil {
		t.Fatalf("unmarshal row type: %v\n%s", err, out)
	}
	want := []spannerpb.TypeCode{spannerpb.TypeCode_INT64, spannerpb.TypeCode_INT64, spannerpb.TypeCode_STRING, spannerpb.TypeCode_INT64}
	if len(row.Fields) != len(want) {
		t.Fatalf("fields = %v", row.Fields)
	}
	for i, code := range want {
		if got := row.Fields[i].GetType().GetCode(); got != code {
			t.Errorf("field %s = %s, want %s", row.Fields[i].GetName(), got, code)
		}
	}
}

func writeSQLFunctionTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestRunDialectRejectsSizedFunctionSignature reports a sized BYTES return
// type nested in ARRAY with the function name and the return location.
func TestRunDialectRejectsSizedFunctionSignature(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.sql")
	writeSQLFunctionTestFile(t, path, `CREATE SCHEMA app;
CREATE FUNCTION app.blobs() RETURNS ARRAY<BYTES(MAX)> AS ([b'a']);
`)
	ddlPath, ddl, err := readDDL(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = runDialect("spanner", ddlPath, ddl, "SELECT 1 AS v",
		[]string{"spanner_type"}, "query", "json", nil, nil, nil, nil, nil, defaultGoStructOptionsForTest())
	const want = "function app.blobs return type ARRAY<BYTES(MAX)>: BYTES(MAX) is not allowed in a function signature; use BYTES"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("runDialect() err = %v, want %q", err, want)
	}
}
