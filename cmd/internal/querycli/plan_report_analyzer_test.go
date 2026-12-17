package querycli

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanalyzer/plancontract"
)

// Exercise the CLI's parse and reprint step as well as the catalog selected
// by the standalone module. An empty key must survive both steps.
func TestPlanReportSchemaScanTargetKeys(t *testing.T) {
	dir := t.TempDir()
	schema := querygen.QueryCodegenSchema{Name: "app", Dialect: "spanner", DDL: "schema.sql"}
	for _, tc := range []struct {
		ddl  string
		want []string
	}{
		{"CREATE TABLE T (V INT64)", []string{"rowid"}},
		{"CREATE TABLE T (V INT64) PRIMARY KEY ()", nil},
		{"CREATE TABLE T (K INT64, V INT64, PRIMARY KEY (V DESC, K))", []string{"V", "K"}},
	} {
		writeTestFile(t, filepath.Join(dir, schema.DDL), tc.ddl)
		targets, err := planReportSchemaScanTargets(schema, dir)
		if err != nil {
			t.Fatalf("%s: %v", tc.ddl, err)
		}
		i := slices.IndexFunc(targets, func(target plancontract.ScanTarget) bool { return target.Name == "T" })
		if i < 0 {
			t.Fatalf("%s: no table target", tc.ddl)
		}
		if got := targets[i].KeyColumns; !slices.Equal(got, tc.want) {
			t.Errorf("%s: key %v, want %v", tc.ddl, got, tc.want)
		}
	}
	writeTestFile(t, filepath.Join(dir, schema.DDL), "CREATE TABLE T (V INT64) PRIMARY KEY (Missing)")
	if _, err := planReportSchemaScanTargets(schema, dir); err == nil || !strings.Contains(err.Error(), "Missing") {
		t.Fatalf("unresolved key: %v", err)
	}
}
