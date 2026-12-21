package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSchemaColumnExpressionsAndPlacement(t *testing.T) {
	const ddl = `CREATE TABLE Owners(Id INT64 NOT NULL) PRIMARY KEY(Id);
CREATE TABLE Events(Id INT64 NOT NULL,Seq INT64 NOT NULL,Owner INT64,Note STRING(64) DEFAULT ('hidden value'),
 Stamp TIMESTAMP DEFAULT (PENDING_COMMIT_TIMESTAMP()) ON UPDATE (PENDING_COMMIT_TIMESTAMP()) OPTIONS(allow_commit_timestamp=true),
 Normalized STRING(64) AS (LOWER(Note)) STORED) PRIMARY KEY(Id,Seq), INTERLEAVE IN PARENT Owners ON DELETE CASCADE;
CREATE INDEX ByStamp ON Events(Stamp);
CREATE INDEX OwnerStamp ON Events(Id,Stamp), INTERLEAVE IN Owners;
ALTER TABLE Events ADD CONSTRAINT OwnerFK FOREIGN KEY(Owner) REFERENCES Owners(Id);
ALTER TABLE Events ADD ROW DELETION POLICY (OLDER_THAN(Stamp, INTERVAL 30 DAY));
ALTER TABLE Events REPLACE ROW DELETION POLICY (OLDER_THAN(Stamp, INTERVAL 7 DAY));`
	args := []string{"schema", "inspect", "--ddl", "-", "--table", "Events"}
	code, out, diag := invoke(ddl, args...)
	if code != 0 || diag != "" || !json.Valid([]byte(out)) {
		t.Fatalf("inspect %d %s %s", code, out, diag)
	}
	for _, field := range []string{`"allow_commit_timestamp":true`, `"has_default":true`, `"has_on_update":true`,
		`"generated":true`, `"global":true`, `"global":false,"interleave_in":"Owners"`,
		`"interleave":{"parent":"Owners","enforced":true,"delete_action":"ON DELETE CASCADE"}`,
		`"row_deletion_policy":{"column":"Stamp","days":7}`, `"foreign_keys":[{"name":"OwnerFK","columns":["Owner"],"referenced_table":"Owners","referenced_columns":["Id"],"enforced":true}]`} {
		if !strings.Contains(out, field) {
			t.Errorf("missing %s: %s", field, out)
		}
	}
	for _, s := range []string{"default_sql", "generated_sql", "on_update_sql", "PENDING_COMMIT_TIMESTAMP", "hidden value", "LOWER(Note)", "backing_index_prediction", "index_overlaps"} {
		if strings.Contains(out, s) {
			t.Errorf("leaked %s: %s", s, out)
		}
	}
	code, out, diag = invoke(ddl, append(args, "--include-expressions", "--predict-backing-indexes")...)
	if code != 0 || diag != "" || !json.Valid([]byte(out)) {
		t.Fatalf("opt-in %d %s %s", code, out, diag)
	}
	for _, field := range []string{`"default_sql":"\"hidden value\""`, `"generated_sql":"LOWER(Note)"`, `"on_update_sql":"PENDING_COMMIT_TIMESTAMP()"`,
		`"backing_index_prediction":{"indexes":[{"table":"Events","keys":["Owner"],"implicit":["Id","Seq"]`} {
		if !strings.Contains(out, field) {
			t.Errorf("missing %s: %s", field, out)
		}
	}
	code, out, diag = invoke(ddl, "schema", "inspect", "--ddl", "-", "--table", "Owners", "--predict-backing-indexes")
	if code != 0 || diag != "" || !strings.Contains(out, `"backing_index_prediction":{"indexes":[]}`) || strings.Contains(out, "Events") {
		t.Fatalf("table scope: %d %s %s", code, out, diag)
	}
}

func TestSchemaPredictUnsupportedExpression(t *testing.T) {
	code, out, diag := invoke("CREATE TABLE T(Id INT64, V STRING(64)) PRIMARY KEY(Id); CREATE INDEX Ix ON T((LOWER(V)));", "schema", "inspect", "--ddl", "-", "--predict-backing-indexes")
	if code != 1 || out != "" || !strings.Contains(diag, "--predict-backing-indexes") {
		t.Fatalf("unsupported: %d %s %s", code, out, diag)
	}
}

func TestSchemaInspectionRetainsUnresolvedReferenceByTable(t *testing.T) {
	const ddl = `CREATE TABLE Owners(Id INT64 NOT NULL) PRIMARY KEY(Id DESC);
CREATE TABLE Child(CID INT64, Ref INT64,
 CONSTRAINT FKEdge FOREIGN KEY(Ref) REFERENCES owners(Id)) PRIMARY KEY(CID);`
	code, out, diag := invoke(ddl, "schema", "inspect", "--ddl", "-", "--table", "Owners", "--predict-backing-indexes")
	if code != 0 || diag != "" || !json.Valid([]byte(out)) ||
		!strings.Contains(out, `"constraint":"FKEdge","side":"referenced","reason":"descending_primary_key"`) ||
		strings.Contains(out, `"table":"Child"`) {
		t.Fatalf("unresolved side lost or child leaked: %d %s %s", code, out, diag)
	}
}
