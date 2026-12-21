package querycli

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/apstndb/spanalyzer/internal/querygen"
)

func TestQualifiedSchemaStatements(t *testing.T) {
	const statement = "CREATE INDEX app.ByTime ON app.Events(Id, Seen), INTERLEAVE IN `app` /* ; */ . `Owners`"
	const input = `CREATE SCHEMA app;
CREATE TABLE app.Owners(Id INT64 NOT NULL) PRIMARY KEY(Id);
CREATE TABLE app.Events(Id INT64 NOT NULL, Seq INT64, Seen TIMESTAMP)
    PRIMARY KEY(Id, Seq), INTERLEAVE IN PARENT app.Owners;
` + statement + "; ALTER TABLE app.Events ADD ROW DELETION POLICY (OLDER_THAN(Seen, INTERVAL 30 DAY));"
	dir := t.TempDir()
	path := filepath.Join(dir, "app.sql")
	writeTestFile(t, path, input)
	plan, err := planReportDDLs(querygen.QueryCodegenSchema{DDL: "app.sql"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := readProfileSchemaDDL("--baseline-ddl", path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan, profile.statements) || len(plan) != 5 || plan[3] != statement || profile.digest != planReportDigest(input) {
		t.Fatalf("plan: %v, profile: %+v", plan, profile)
	}
	writeTestFile(t, path, input+" NOT DDL;")
	if _, err := readProfileSchemaDDL("--baseline-ddl", path); err == nil {
		t.Fatal("accepted malformed DDL")
	}
}
