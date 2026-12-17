package querygen

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateQueryCodeWithExpressionIndex(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "schema.sql"), `CREATE TABLE Singers (SingerId INT64 NOT NULL, LastName STRING(50)) PRIMARY KEY(SingerId);
CREATE INDEX ByName ON Singers((LOWER(LastName)));`)
	cfg := QueryCodegenConfig{
		Package: "db", Client: GoStructTargetSpanner,
		Schemas: []QueryCodegenSchema{{Name: "app", Dialect: "spanner", DDL: "schema.sql"}},
		Queries: []QueryCodegenQuery{{Name: "GetSingers", Catalog: "app", ResultStruct: "SingerRow", Kind: "sql", SQL: "SELECT SingerId, LastName FROM Singers"}},
	}
	t.Run("sql", func(t *testing.T) {
		code, err := GenerateQueryCode(cfg, dir)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(code, "type SingerRow struct") {
			t.Fatal("missing generated SingerRow")
		}
	})
	t.Run("index", func(t *testing.T) {
		cfg.Queries = []QueryCodegenQuery{{Name: "GetSingers", Catalog: "app", ResultStruct: "SingerRow", Kind: "index", Index: "ByName"}}
		code, err := GenerateQueryCode(cfg, dir)
		if err == nil || !strings.Contains(err.Error(), "index ByName: expression keys are unsupported") || code != "" {
			t.Fatalf("generated %d bytes, error = %v, want expression key diagnostic", len(code), err)
		}
	})
}
