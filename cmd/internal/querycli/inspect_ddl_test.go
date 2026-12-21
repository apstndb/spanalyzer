package querycli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/plancontract/plan"
)

func TestPlanInspectWithDDL(t *testing.T) {
	const ddl = `CREATE TABLE Records (Tenant INT64 NOT NULL, Id INT64 NOT NULL, Tag STRING(30), Extra STRING(30)) PRIMARY KEY(Tenant,Id);
CREATE INDEX RecordsByTag ON Records(Tag) STORING(Extra);`
	path := filepath.Join(t.TempDir(), "records.sql")
	writeTestFile(t, path, ddl)
	raw, err := os.ReadFile("../../spanner-query-gen/testdata/scan_relationships/omni_index_back_join_r6.json")
	if err != nil {
		t.Fatal(err)
	}
	type report struct {
		Digest string                    `json:"operator_tree_digest"`
		Schema *profileScanSchemaReceipt `json:"scan_schema"`
		Paths  []plan.AccessPath         `json:"access_paths"`
	}
	read := func(input string, options ...string) report {
		t.Helper()
		var out, diag bytes.Buffer
		if code := Inspect("plan", append([]string{"--input", "-"}, options...), strings.NewReader(input), &out, &diag); code != 0 {
			t.Fatalf("status %d: %s", code, diag.String())
		}
		var r report
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	bare := read(string(raw))
	got := read(string(raw), "--ddl", path)
	if bare.Schema != nil || got.Schema == nil || got.Schema.Source != "local_ddl_unverified" || got.Schema.DDLSHA256 != planReportDigest(ddl) || got.Digest == "" || bare.Digest != got.Digest {
		t.Fatalf("bare %s, with DDL %s, schema %+v", bare.Digest, got.Digest, got.Schema)
	}
	if other := read(`{"stats":{"queryPlan":`+string(raw)+`}}`, "--ddl", path); !reflect.DeepEqual(got, other) {
		t.Fatal("ResultSet paths differ")
	}
	if len(bare.Paths) != 3 || len(got.Paths) != 3 {
		t.Fatalf("paths: %+v", got.Paths)
	}
	for i, p := range got.Paths {
		if p.ScanTargetKind == "batch" {
			if !reflect.DeepEqual(p, bare.Paths[i]) {
				t.Fatal("DDL changed batch access")
			}
			continue
		}
		if bare.Paths[i].DeclaredKeyCount != nil || p.DeclaredKeyCount == nil {
			t.Fatal("unexpected key attribution")
		}
		if p.ScanTarget == "RecordsByTag" {
			if *p.DeclaredKeyCount != 1 || !reflect.DeepEqual(p.KeyColumns, []string{"Tag"}) || !reflect.DeepEqual(p.StoredColumns, []string{"Extra"}) || p.LeadingEqualityPrefix == nil || *p.LeadingEqualityPrefix != 1 || len(p.SeekKeyPredicates) != 1 || p.SeekKeyPredicates[0].KeyPosition == nil || *p.SeekKeyPredicates[0].KeyPosition != 0 {
				t.Errorf("index: %+v", p)
			}
		} else if p.ScanTarget != "Records" || *p.DeclaredKeyCount != 2 {
			t.Errorf("table: %+v", p)
		}
	}
	writeTestFile(t, path, strings.Replace(ddl, "RecordsByTag ON Records(Tag)", "RecordsByTag ON Records((LOWER(Tag)),Id)", 1))
	expr := read(string(raw), "--ddl", path).Paths[0]
	if expr.ScanTarget != "RecordsByTag" || expr.DeclaredKeyCount != nil || expr.LeadingEqualityPrefix != nil || len(expr.SeekKeyPredicates) != 1 || expr.SeekKeyPredicates[0].KeyPosition != nil || len(expr.StoredColumns) != 1 {
		t.Fatalf("expression attributed to its input: %+v", expr)
	}
	for _, args := range [][]string{{"--ddl", "-"}, {"--ddl", ""}, {"--ddl", path, "--ddl", path}} {
		var out, diag bytes.Buffer
		if code := Inspect("plan", append([]string{"--input", "-"}, args...), bytes.NewReader(raw), &out, &diag); code != 2 || out.Len() != 0 {
			t.Errorf("bad flags %v: %d", args, code)
		}
	}
	writeTestFile(t, path, "CREATE TABLE Other (Id INT64 NOT NULL) PRIMARY KEY(Id);")
	if unmatched := read(string(raw), "--ddl", path); !reflect.DeepEqual(unmatched.Paths, bare.Paths) {
		t.Fatal("unrelated schema changed access paths")
	}
	for _, bad := range []string{"", "SELECT 1", "CREATE TABLE T (Id INT64) PRIMARY KEY(Missing)"} {
		writeTestFile(t, path, bad)
		var out, diag bytes.Buffer
		if code := Inspect("plan", []string{"--input", "-", "--ddl", path}, bytes.NewReader(raw), &out, &diag); code != 1 || out.Len() != 0 || !strings.Contains(diag.String(), "--ddl") {
			t.Fatalf("%q: %d %s", bad, code, diag.String())
		}
	}
}
