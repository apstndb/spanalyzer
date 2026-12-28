package spanalyzer

import (
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

func TestAnalyzerTokenizeBoolSignature(t *testing.T) {
	const ddl = "CREATE TABLE Flags (Id INT64 NOT NULL, Flag BOOL, FlagsArray ARRAY<BOOL>) PRIMARY KEY (Id)"
	analyzer, err := NewAnalyzerFromDDL("schema.sql", ddl)
	if err != nil {
		t.Fatal(err)
	}

	// DEBUG_TOKENLIST keeps the output decodable while testing just the tokenizer input.
	for _, tc := range []struct {
		name    string
		arg     string
		wantErr bool
	}{
		{"true", "TRUE", false},
		{"false", "FALSE", false},
		{"typed_null", "CAST(NULL AS BOOL)", false},
		{"column", "Flag", false},
		{"array", "[TRUE, FALSE]", true},
		{"array_null", "CAST(NULL AS ARRAY<BOOL>)", true},
		{"array_empty", "ARRAY<BOOL>[]", true},
		{"array_column", "FlagsArray", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := "SELECT DEBUG_TOKENLIST(TOKENIZE_BOOL(" + tc.arg + ")) AS Tokens FROM Flags"
			got, err := analyzer.RowTypeForStatement(sql)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "TOKENIZE_BOOL(BOOL)") {
					t.Fatalf("RowTypeForStatement() error = %v, want TOKENIZE_BOOL(BOOL) signature mismatch", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Fields) != 1 {
				t.Fatalf("len(Fields) = %d, want 1", len(got.Fields))
			}
			assertField(t, got.Fields[0], "Tokens", spannerpb.TypeCode_STRING)
		})
	}
}
