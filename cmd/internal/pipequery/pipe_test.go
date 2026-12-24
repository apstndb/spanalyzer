package pipequery

import "testing"

func TestParse(t *testing.T) {
	for _, sql := range []string{
		"FROM X |> ORDER BY k",
		"FROM X |> AS x |> SET k = x.k + 1",
		"FROM X |> AGGREGATE COUNT(*) AS n",
		"FROM X |> SELECT k |> DISTINCT",
		"FROM X |> WHERE k = 1 |> LIMIT 1",
		"FROM X |> LEFT JOIN Y USING (k)",
		"FROM X |> UNION ALL (FROM Y)",
		"FROM X |> EXTEND x+1 AS y",
		"WITH c AS (FROM X |> EXTEND 1 AS k) SELECT k FROM c",
		"SELECT 1 AS x |> ORDER BY x |> LIMIT 1",
		"FROM T |> EXTEND TIMESTAMP_ADD(ts, INTERVAL @days + 1 DAY) AS x",
	} {
		if hint, ok := Parse(sql); !ok || hint != nil {
			t.Errorf("expected query: %s", sql)
		}
	}
	if hint, ok := Parse("/* 雪 */ @{OPTIMIZER_VERSION=7} FROM X |> ORDER BY k;"); !ok || hint == nil || len(hint.Records) != 1 {
		t.Fatalf("hint %v, %t", hint, ok)
	}
	for _, sql := range []string{
		"SELECT 1", "SELECT '|>'", "SELECT 1 /* |> ORDER BY 1 */",
		"FROM T |> ORDER BY k FOR UPDATE", "FROM T |> ORDER BY k |> DROP k",
		"FROM T |> INSERT INTO T", "FROM T |> CREATE TABLE X",
		"FROM T |> EXPORT DATA OPTIONS(uri='test')", "FROM T |> TEE (|> INSERT INTO T)",
		"FROM T |> FORK (|> INSERT INTO T), (|> SELECT *)",
		"FROM T |> ORDER BY 1 |> UNION ALL (FROM X |> INSERT INTO T)",
		"WITH a AS (FROM X |> INSERT INTO T) SELECT * FROM a",
		"INSERT INTO X FROM T |> EXTEND k+1 AS v",
		"FROM T |> ORDER BY", "FROM T |> EXTEND 1 AS K; DELETE FROM Foo WHERE TRUE",
	} {
		if _, ok := Parse(sql); ok {
			t.Errorf("unexpected fallback: %s", sql)
		}
	}
}
