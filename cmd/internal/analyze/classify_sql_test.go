package analyze

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cloudspannerecosystem/memefish"
	"github.com/goccy/go-yaml"
)

func TestClassifySQLFilePreservesStatementOrderAndSource(t *testing.T) {
	const create = "CREATE TABLE Events (Id INT64 NOT NULL, Note STRING(MAX)) PRIMARY KEY (Id)"
	const insert = "@{OPTIMIZER_VERSION=7} INSERT INTO Events (Id, Note) VALUES (1, '雪;a\tb')"
	const selectSQL = "SELECT /* keep ; comment */\r\n\tNote FROM Events"
	const alter = "ALTER TABLE Events ADD COLUMN Extra STRING(MAX)"
	const graph = "GRAPH G MATCH (n) RETURN n.Id"
	const call = "CALL ProcedureName()"
	source := "-- setup; ignored\r\n  " + create + ";\r\n" + insert + "; " + selectSQL +
		"; -- line comment; ignored\n\t" + alter + ";\n" + graph + ";\n" + call + "; -- trailing comment\n"

	path := filepath.Join(t.TempDir(), "mixed.sql")
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	text, err := runClassifySQLCLI(path, "json")
	if err != nil {
		t.Fatal(err)
	}
	var report sqlFileReport
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatal(err)
	}
	expected := []struct {
		kind, sql    string
		line, column int
	}{
		{"ddl", create, 2, 3},
		{"dml", insert, 3, 1},
		{"query", selectSQL, 3, len(insert) + 3},
		{"ddl", alter, 5, 2},
		{"query", graph, 6, 1},
		{"other", call, 7, 1},
	}
	if report.Source != path || len(report.Statements) != len(expected) {
		t.Fatalf("unexpected inventory: %+v", report)
	}
	for i, want := range expected {
		start := strings.Index(source, want.sql)
		got := report.Statements[i]
		if got != (sqlFileStatement{
			Ordinal: i + 1, Kind: want.kind, StartByte: start, EndByte: start + len(want.sql),
			Line: want.line, Column: want.column, SQL: want.sql,
		}) {
			t.Fatalf("statement %d: %+v", i+1, got)
		}
	}
	yamlText, err := runClassifySQLCLI(path, "yaml")
	if err != nil {
		t.Fatal(err)
	}
	data, err := yaml.YAMLToJSON([]byte(yamlText))
	if err != nil {
		t.Fatal(err)
	}
	var yamlReport sqlFileReport
	if err := json.Unmarshal(data, &yamlReport); err != nil || !reflect.DeepEqual(report, yamlReport) {
		t.Fatalf("YAML inventory differs from JSON: %+v, %v", yamlReport, err)
	}
}

func TestClassifySQLStatementSpansIncludeAllTokens(t *testing.T) {
	const create = "CREATE CHANGE STREAM cs FOR ALL"
	const query = "SELECT 1, 2,"
	const alter = "ALTER CHANGE STREAM cs SET FOR ALL"
	src := ";; " + create + ";\n" + query + " /* trailing ; */;\r\n" + alter
	got, err := classifySQLStatements("spans.sql", src)
	if err != nil {
		t.Fatal(err)
	}
	want := []sqlFileStatement{
		{Ordinal: 1, Kind: "ddl", StartByte: 3, EndByte: 3 + len(create), Line: 1, Column: 4, SQL: create},
		{Ordinal: 2, Kind: "query", StartByte: 5 + len(create), EndByte: 5 + len(create) + len(query), Line: 2, Column: 1, SQL: query},
		{Ordinal: 3, Kind: "ddl", StartByte: len(src) - len(alter), EndByte: len(src), Line: 3, Column: 1, SQL: alter},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("incorrect statement spans: got %+v, want %+v", got, want)
	}
}

func TestClassifySQLDoesNotReturnPartialInventoryOnParseError(t *testing.T) {
	if got, err := classifySQLStatements("mixed.sql", "SELECT 1; SELECT FROM;"); err == nil || got != nil || !strings.Contains(err.Error(), "mixed.sql") {
		t.Fatalf("partial inventory or missing diagnostic: %v, %v", got, err)
	}
	if got, err := classifySQLStatements("mixed.sql", "-- invalid UTF-8: \xff\nSELECT 1"); err == nil || got != nil {
		t.Fatalf("invalid UTF-8: got %v, %v", got, err)
	}
	if got, err := classifySQLStatements("bom.sql", "\uFEFFSELECT 1"); err == nil || got != nil || !strings.Contains(err.Error(), "byte-order mark") {
		t.Fatalf("UTF-8 BOM: got %v, %v", got, err)
	}
	if got, err := classifySQLStatements("empty.sql", "-- no statements\n"); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty inventory: got %v, %v", got, err)
	}
}

func TestClassifySQLFlagsRejectOtherAnalysisInputs(t *testing.T) {
	flags := flag.NewFlagSet("test", flag.ContinueOnError)
	flags.String("sql-file", "", "")
	flags.String("ddl", "", "")
	if err := flags.Parse([]string{"--sql-file=mixed.sql", "--ddl=schema.sql"}); err != nil {
		t.Fatal(err)
	}
	if err := validateClassifySQLFlags(flags); err == nil || !strings.Contains(err.Error(), "--ddl") {
		t.Fatalf("conflicting flags: %v", err)
	}
}

func TestClassifySQLIntervalOperands(t *testing.T) {
	const ddl = "CREATE TABLE Events (Id INT64 NOT NULL, ts TIMESTAMP) PRIMARY KEY (Id)"
	const dml = "INSERT INTO Events (Id, ts) SELECT n, TIMESTAMP_ADD(CURRENT_TIMESTAMP(), INTERVAL /* 雪; */ n MINUTE) FROM UNNEST([1,2]) AS n"
	const query = "SELECT TIMESTAMP_SUB(ts, INTERVAL DIV(Id, 5) MINUTE), TIMESTAMP_ADD(ts, INTERVAL (Id+1) SECOND) FROM Events"
	src := "-- 雪\r\n" + ddl + ";\r\n  " + dml + "; -- ;\n" + query + ";"
	got, err := classifySQLStatements("mixed.sql", src)
	if err != nil || len(got) != 3 {
		t.Fatalf("classification = %+v, err = %v", got, err)
	}
	for i, want := range []sqlFileStatement{
		{Kind: "ddl", SQL: ddl, Line: 2, Column: 1},
		{Kind: "dml", SQL: dml, Line: 3, Column: 3},
		{Kind: "query", SQL: query, Line: 4, Column: 1},
	} {
		want.Ordinal = i + 1
		want.StartByte = strings.Index(src, want.SQL)
		want.EndByte = want.StartByte + len(want.SQL)
		if got[i] != want {
			t.Errorf("statement %d = %+v, want %+v", i+1, got[i], want)
		}
	}
	for _, bad := range []string{
		"SELECT FROM Events",
		"SELECT TIMESTAMP_ADD(ts, INTERVAL Id FORTNIGHT) FROM Events",
		"SELECT INTERVAL CONCAT('1', '') DAY TO SECOND",
	} {
		got, err := classifySQLStatements("mixed.sql", src+"\n"+bad)
		if got != nil || err == nil || !strings.Contains(err.Error(), "mixed.sql:5:") || !strings.Contains(err.Error(), "statement 4") {
			t.Errorf("bad SQL %q: statements = %v, err = %v", bad, got, err)
		}
	}
}

func TestClassifySQLIntervalErrorPositions(t *testing.T) {
	const good = "SELECT DATE_ADD(d, INTERVAL n DAY)"
	const bad = "SELECT FROM Events"
	const path = "mixed.sql"
	src := good + "; /* 雪 */ " + bad
	want := fmt.Sprintf("%s:1:%d:", path, strings.Index(src, "FROM")+1)
	if got, err := classifySQLStatements(path, src); got != nil || err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("result = %v, error = %v, want original byte column %s", got, err, want)
	}

	src = bad + "; " + good
	_, original := memefish.ParseStatements(path, src)
	if got, err := classifySQLStatements(path, src); got != nil || err == nil || original == nil || err.Error() != original.Error() {
		t.Fatalf("result = %v, error = %v, want original diagnostic %v", got, err, original)
	}
}

func TestClassifySQLPipeFile(t *testing.T) {
	const ddl = "CREATE TABLE T (ID INT64) PRIMARY KEY(ID)"
	const dml = "INSERT INTO T (ID) VALUES (1)"
	const pipe = "FROM T |> ORDER BY ID |> EXTEND ';' AS value |> LEFT JOIN X USING (ID) |> UNION ALL (FROM X)"
	const prefix = ddl + ";\r\n-- 雪; ignored\r\n  "
	result, err := classifySQLStatements("mixed.sql", prefix+pipe+"; "+dml+";")
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 3 || result[0].Kind != "ddl" || result[2].Kind != "dml" ||
		result[1] != (sqlFileStatement{Ordinal: 2, Kind: "query", StartByte: len(prefix), EndByte: len(prefix + pipe), Line: 3, Column: 3, SQL: pipe}) {
		t.Fatalf("got %+v", result)
	}
	for _, sql := range []string{pipe + ";\nSELECT FROM", "SELECT FROM;\n" + pipe, "FROM X |> INSERT INTO T", "FROM X |> ORDER BY"} {
		if got, err := classifySQLStatements("bad.sql", sql); err == nil || got != nil || !strings.Contains(err.Error(), "bad.sql:") {
			t.Errorf("%s: got %v, %v", sql, got, err)
		}
	}
}

func TestFilterDDLKeepsSourcePositions(t *testing.T) {
	const src = "-- title\r\nINSERT INTO T (Id) VALUES (1);\r\nCREATE TABLE T (Id INT64) PRIMARY KEY(Id) /* ; */ ;\nDELETE FROM T WHERE Id=2; /* ; */\n\tCREATE INDEX Ix ON T(Id)"
	out, err := filterDDL("input.sql", src, false)
	if err != nil || len(out) != len(src) || strings.Index(out, "CREATE INDEX") != strings.Index(src, "CREATE INDEX") || strings.Contains(out, "DELETE") || strings.Count(out, "\n") != strings.Count(src, "\n") {
		t.Fatalf("%q %v", out, err)
	}
	ddl, err := memefish.ParseDDLs("input.sql", out)
	if err != nil || len(ddl) != 2 {
		t.Fatalf("filtered DDL: %q %v", out, err)
	}
}
