package shadow

import "testing"

func TestCompare(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		want Result
	}{
		{"no marker", "SELECT 1", Result{Skipped: true}},
		{"marker in literal", "SELECT '|>'", Result{Rejection: "no_pipe"}},
		{"statement list", "FROM T |> SELECT *; SELECT 1", Result{Rejection: "parse_error"}},
		{"write root", "INSERT INTO T FROM U |> SELECT *", Result{Rejection: "not_query"}},
		{"nested lock", "WITH x AS (SELECT 1 FOR UPDATE) FROM x |> SELECT *", Result{Rejection: "lock"}},
		{"nested write", "FROM T |> WHERE EXISTS (SELECT 1 |> INSERT INTO T)", Result{Rejection: "unsupported_pipe"}},
		{"drop", "FROM T |> DROP x |> SELECT y", Result{Rejection: "unsupported_pipe"}},
		{"rename", "FROM T |> AS t |> RENAME a AS b", Result{Rejection: "unsupported_pipe"}},
		{"sample", "FROM T |> TABLESAMPLE BERNOULLI (100 PERCENT)", Result{Rejection: "unsupported_pipe"}},
		{"numeric hint", "@123 FROM T |> SELECT *", Result{Rejection: "unsupported_hint"}},
		{"qualified hints", "/* 雪 */ @{spanner.OPTIMIZER_VERSION=7, OPTIMIZER_STATISTICS_PACKAGE='pkg'} /* note */ FROM T |> SELECT id;", Result{Current: true, Zetajones: true, Hints: "match"}},
		{"plain IN", "FROM T |> WHERE k IN (SELECT k FROM U)", Result{Current: true, Zetajones: true}},
		{"EXISTS hint", "FROM T |> WHERE EXISTS @{JOIN_METHOD=HASH_JOIN} (SELECT k FROM U)", Result{Current: true, Zetajones: true}},
		// Recheck these disagreements when either parser changes. The current
		// path also reparses the statement hint with memefish.
		{"IN hint", "FROM T |> WHERE k IN @{JOIN_METHOD=HASH_JOIN} (SELECT k FROM U)", Result{Current: true, Rejection: "parse_error"}},
		{"NOT IN hint", "FROM T |> WHERE k NOT IN @{JOIN_METHOD=HASH_JOIN} (SELECT k FROM U)", Result{Current: true, Rejection: "parse_error"}},
		{"qualify", "SELECT ROW_NUMBER() OVER() AS x QUALIFY x = 1 |> SELECT *", Result{Zetajones: true}},
		{"hint key", "@{hash = 1} FROM T |> SELECT 1", Result{Zetajones: true}},
		{"parentheses", "@{OPTIMIZER_VERSION=(7)} FROM T |> ORDER BY k", Result{Current: true, Zetajones: true, Hints: "different"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Compare(tt.sql); got != tt.want {
				t.Errorf("Compare(%q) = %+v, want %+v", tt.sql, got, tt.want)
			}
		})
	}
}
