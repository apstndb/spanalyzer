package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Keep these checks in cmd as well as the root module. A workspace build
// alone cannot tell when a standalone installation still sees old signatures.
func TestStandaloneAnalysisSignatures(t *testing.T) {
	file := filepath.Join(t.TempDir(), "schema.sql")
	if err := os.WriteFile(file, []byte("CREATE TABLE Flags (Id INT64, Flag BOOL) PRIMARY KEY(Id);"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql, want string
		reject    bool
	}{
		{"SELECT DEBUG_TOKENLIST(TOKENIZE_BOOL(Flag)) AS Tokens FROM Flags", "Tokens", false},
		{"SELECT DEBUG_TOKENLIST(TOKENIZE_BOOL([TRUE])) AS Tokens FROM Flags", "TOKENIZE_BOOL(BOOL)", true},
		{"SELECT SPANNER_SYS.DISTRIBUTION_AGG(LATENCY_DISTRIBUTION_JSON_STRING) AS D FROM SPANNER_SYS.QUERY_STATS_TOP_MINUTE", "STRING", false},
		{"SELECT (SPANNER_SYS.DISTRIBUTION_AGG(LATENCY_DISTRIBUTION[SAFE_OFFSET(0)])).COUNT AS Samples FROM SPANNER_SYS.QUERY_STATS_TOP_MINUTE", "INT64", false},
	} {
		code, out, diag := invoke("", "analyze", "--ddl", file, "--sql", tc.sql, "--output", "json")
		if (code != 0) != tc.reject || !strings.Contains(out+diag, tc.want) {
			t.Fatalf("%s: code %d %s %s", tc.sql, code, out, diag)
		}
	}
}
