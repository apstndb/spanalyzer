package spanalyzer

import (
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

const remoteSignatureOptions = `NOT DETERMINISTIC LANGUAGE REMOTE OPTIONS (endpoint = "https://example.test")`

// TestBuildSchemaCatalogRejectsSizedFunctionSignatureTypes covers SQL and
// remote functions with a sized STRING or BYTES argument or return type,
// directly and as an ARRAY element, an ARRAY vector_length, and CREATE OR
// REPLACE.
func TestBuildSchemaCatalogRejectsSizedFunctionSignatureTypes(t *testing.T) {
	for _, tc := range []struct{ name, ddl, want string }{
		{"sql argument STRING(MAX)", "CREATE SCHEMA s; CREATE FUNCTION s.f(x STRING(MAX)) AS (x)",
			"function s.f parameter x type STRING(MAX): STRING(MAX) is not allowed in a function signature; use STRING"},
		{"sql argument STRING(16) with default", "CREATE SCHEMA s; CREATE FUNCTION s.f(x INT64, label STRING(16) DEFAULT NULL) AS (x)",
			"function s.f parameter label type STRING(16): STRING(16) is not allowed in a function signature; use STRING"},
		{"sql return BYTES(32)", "CREATE SCHEMA s; CREATE FUNCTION s.f() RETURNS BYTES(32) AS (b'a')",
			"function s.f return type BYTES(32): BYTES(32) is not allowed in a function signature; use BYTES"},
		{"sql nested argument", "CREATE SCHEMA s; CREATE FUNCTION s.f(xs ARRAY<STRING(16)>) AS (ARRAY_LENGTH(xs))",
			"function s.f parameter xs type ARRAY<STRING(16)>: STRING(16) is not allowed in a function signature; use STRING"},
		{"sql nested return", "CREATE SCHEMA s; CREATE FUNCTION s.f() RETURNS ARRAY<BYTES(MAX)> AS ([b'a'])",
			"function s.f return type ARRAY<BYTES(MAX)>: BYTES(MAX) is not allowed in a function signature; use BYTES"},
		{"sql or replace", "CREATE SCHEMA s; CREATE FUNCTION s.f(x STRING) AS (x); CREATE OR REPLACE FUNCTION s.f(x STRING(MAX)) AS (x)",
			"function s.f parameter x type STRING(MAX): STRING(MAX) is not allowed in a function signature; use STRING"},
		{"remote argument", "CREATE FUNCTION r(x STRING(MAX)) RETURNS STRING " + remoteSignatureOptions,
			"function r parameter x type STRING(MAX): STRING(MAX) is not allowed in a function signature; use STRING"},
		{"remote return", "CREATE FUNCTION r(x STRING) RETURNS BYTES(32) " + remoteSignatureOptions,
			"function r return type BYTES(32): BYTES(32) is not allowed in a function signature; use BYTES"},
		{"remote nested return", "CREATE FUNCTION r(xs ARRAY<STRING>) RETURNS ARRAY<STRING(MAX)> " + remoteSignatureOptions,
			"function r return type ARRAY<STRING(MAX)>: STRING(MAX) is not allowed in a function signature; use STRING"},
		{"sql vector_length argument", "CREATE SCHEMA s; CREATE FUNCTION s.f(v ARRAY<FLOAT32>(vector_length=>3)) AS (ARRAY_LENGTH(v))",
			"function s.f parameter v type ARRAY<FLOAT32>(vector_length => 3): ARRAY<FLOAT32>(vector_length => 3) is not allowed in a function signature; use ARRAY<FLOAT32>"},
		{"sql vector_length return", "CREATE SCHEMA s; CREATE FUNCTION s.f(v ARRAY<FLOAT32>) RETURNS ARRAY<FLOAT32>(vector_length=>3) AS (v)",
			"function s.f return type ARRAY<FLOAT32>(vector_length => 3): ARRAY<FLOAT32>(vector_length => 3) is not allowed in a function signature; use ARRAY<FLOAT32>"},
		{"remote vector_length argument", "CREATE FUNCTION r(v ARRAY<FLOAT64>(vector_length=>2)) RETURNS FLOAT64 " + remoteSignatureOptions,
			"function r parameter v type ARRAY<FLOAT64>(vector_length => 2): ARRAY<FLOAT64>(vector_length => 2) is not allowed in a function signature; use ARRAY<FLOAT64>"},
		{"remote or replace", "CREATE FUNCTION r(x STRING) RETURNS STRING " + remoteSignatureOptions + "; CREATE OR REPLACE FUNCTION r(x BYTES(16)) RETURNS STRING " + remoteSignatureOptions,
			"function r parameter x type BYTES(16): BYTES(16) is not allowed in a function signature; use BYTES"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := BuildSchemaCatalog("schema.sql", tc.ddl)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			// The analyzer builds the same catalog and reports the same error.
			if _, err := NewAnalyzerFromDDL("schema.sql", tc.ddl); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("NewAnalyzerFromDDL() err = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestBuildSchemaCatalogAcceptsUnsizedFunctionSignatureTypes keeps unsized
// signature types, nested ARRAY and STRUCT signatures, and sized table
// columns valid in the same schema.
func TestBuildSchemaCatalogAcceptsUnsizedFunctionSignatureTypes(t *testing.T) {
	const ddl = `CREATE SCHEMA s;
CREATE TABLE Docs (Id INT64 NOT NULL, Title STRING(16), Body BYTES(MAX), Tags ARRAY<STRING(32)>, Embedding ARRAY<FLOAT32>(vector_length=>3)) PRIMARY KEY (Id);
CREATE FUNCTION s.title(x STRING, raw BYTES DEFAULT NULL) RETURNS STRING AS (x);
CREATE FUNCTION s.tags(xs ARRAY<STRING>) RETURNS ARRAY<BYTES> AS (ARRAY(SELECT CAST(x AS BYTES) FROM UNNEST(xs) AS x));
CREATE FUNCTION s.pair(p STRUCT<a STRING, b BYTES>) AS (p.a);
CREATE FUNCTION s.dims(v ARRAY<FLOAT32>) RETURNS ARRAY<FLOAT32> AS (v);
CREATE FUNCTION r(x STRING, ys ARRAY<BYTES>) RETURNS ARRAY<STRING> ` + remoteSignatureOptions + `;
`
	analyzer, err := NewAnalyzerFromDDL("schema.sql", ddl)
	if err != nil {
		t.Fatalf("NewAnalyzerFromDDL() error = %v", err)
	}
	catalog, err := BuildSchemaCatalog("schema.sql", ddl)
	if err != nil {
		t.Fatalf("BuildSchemaCatalog() error = %v", err)
	}
	if embedding := catalog.Tables["Docs"].Columns[4]; embedding.Name != "Embedding" || embedding.Type.Code != spannerpb.TypeCode_ARRAY {
		t.Errorf("Docs.Embedding = %#v, want a vector_length ARRAY column", embedding)
	}
	if title := catalog.Tables["Docs"].Columns[1].Type; title.Code != spannerpb.TypeCode_STRING || title.Length == nil || *title.Length != 16 {
		t.Errorf("Docs.Title type = %#v, want STRING(16)", title)
	}
	for _, tc := range []struct {
		sql  string
		want spannerpb.TypeCode
	}{
		{"SELECT s.title('a') AS v", spannerpb.TypeCode_STRING},
		{"SELECT s.title('a', raw => b'b') AS v", spannerpb.TypeCode_STRING},
		{"SELECT s.tags(['a']) AS v", spannerpb.TypeCode_ARRAY},
		{"SELECT s.pair(STRUCT('a' AS a, b'b' AS b)) AS v", spannerpb.TypeCode_STRING},
		{"SELECT s.title(Title) AS v FROM Docs", spannerpb.TypeCode_STRING},
		{"SELECT r('a', [b'b']) AS v", spannerpb.TypeCode_ARRAY},
		{"SELECT s.dims(Embedding) AS v FROM Docs", spannerpb.TypeCode_ARRAY},
	} {
		row, err := analyzer.RowTypeForStatement(tc.sql)
		if err != nil {
			t.Errorf("RowTypeForStatement(%q) error = %v", tc.sql, err)
			continue
		}
		if got := row.GetFields()[0].GetType().GetCode(); got != tc.want {
			t.Errorf("RowTypeForStatement(%q) = %s, want %s", tc.sql, got, tc.want)
		}
	}
}
