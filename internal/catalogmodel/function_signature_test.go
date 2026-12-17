package catalogmodel

import (
	"strings"
	"testing"

	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

// TestSizedSchemaTypeAdmittedPaths records the parser boundary: memefish
// admits a size on a direct signature type and on an ARRAY element, and an
// ARRAY named argument, and rejects a size inside STRUCT at parse time,
// before catalog validation runs.
func TestSizedSchemaTypeAdmittedPaths(t *testing.T) {
	for _, tc := range []struct{ ddl, want string }{
		{"CREATE FUNCTION s.f(x STRING(0x10)) AS (x)", "STRING(0x10)"},
		{"CREATE FUNCTION s.f(x ARRAY<BYTES(MAX)>) AS (x)", "BYTES(MAX)"},
		{"CREATE FUNCTION s.f(x ARRAY<FLOAT32>(vector_length=>3)) AS (x)", "ARRAY<FLOAT32>(vector_length => 3)"},
		{"CREATE FUNCTION s.f(x ARRAY<FLOAT32>) AS (x)", ""},
		{"CREATE FUNCTION s.f(x ARRAY<STRUCT<a STRING>>) AS (x)", ""},
		{"CREATE FUNCTION s.f(x STRUCT<a BYTES>) AS (x)", ""},
	} {
		stmt, err := memefish.ParseDDL("schema.sql", tc.ddl)
		if err != nil {
			t.Fatalf("ParseDDL(%q) error = %v", tc.ddl, err)
		}
		got := ""
		if found := parameterizedSchemaType(stmt.(*ast.CreateFunction).Params[0].Type); found != nil {
			got = found.SQL()
		}
		if got != tc.want {
			t.Errorf("parameterizedSchemaType(%q) = %q, want %q", tc.ddl, got, tc.want)
		}
	}
	for _, ddl := range []string{
		"CREATE FUNCTION s.f(x STRUCT<a STRING(16)>) AS (x)",
		"CREATE FUNCTION s.f() RETURNS ARRAY<STRUCT<a BYTES(MAX)>> AS ([])",
	} {
		if _, err := memefish.ParseDDL("schema.sql", ddl); err == nil || !strings.Contains(err.Error(), "syntax error") {
			t.Errorf("ParseDDL(%q) err = %v, want a syntax error", ddl, err)
		}
	}
}
