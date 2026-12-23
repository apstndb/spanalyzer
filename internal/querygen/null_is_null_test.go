package querygen

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSQLNullIsNull(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "schema.sql"), `CREATE TABLE Singers (SingerId INT64 NOT NULL, Name STRING(MAX)) PRIMARY KEY(SingerId);`)
	const head = "SELECT SingerId FROM Singers WHERE "
	const marker = "/*?null_is_null:name*/ Name = @name /*?end*/"
	for _, tc := range []struct {
		label, predicate string
		ok               bool
	}{
		{"plain", "Name = @name", false},
		{"reversed", "@name = Name", false},
		{"marker", marker, true},
		{"explicit", "Name IS NOT DISTINCT FROM @name", true},
		{"upper", "Name IS NOT DISTINCT FROM @NAME", true},
		{"terminated", "Name IS NOT DISTINCT FROM @name; -- done", true},
		{"nested", "Name IS NOT DISTINCT FROM LOWER(@name)", false},
		{"parenthesized", "((@name)) is not distinct from Name", true},
		{"comments", "Name IS NOT /*safe*/ DISTINCT FROM @name", true},
		{"not equal", "Name IS DISTINCT FROM @name", false},
		{"prefix", "Name IS NOT DISTINCT FROM @name || 'a'", false},
		{"mixed", marker + " OR Name = @name", false},
		{"manual null test", "Name = @name OR (Name IS NULL AND @name IS NULL)", false},
		{"explicit and plain", "Name IS NOT DISTINCT FROM @name AND @name = Name", false},
		{"quoted", "Name = @name AND 'IS NOT DISTINCT FROM @name' != ''", false},
		{"comment", "Name = @name -- Name IS NOT DISTINCT FROM @name", false},
		{"unused", "Name IS NULL", false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			cfg := QueryCodegenConfig{Package: "db", Client: GoStructTargetSpanner,
				Schemas: []QueryCodegenSchema{{Name: "app", Dialect: "spanner", DDL: "schema.sql"}},
				Queries: []QueryCodegenQuery{{Name: "Find", Kind: "sql", Catalog: "app", ResultStruct: "Singer",
					SQL:    head + tc.predicate,
					Params: []QueryCodegenParam{{Name: "name", Type: "STRING", Optional: "null_is_null"}},
				}},
			}
			code, genErr := GenerateQueryCode(cfg, dir)
			_, planErr := BuildQueryCodegenPlan(cfg, dir)
			if tc.ok {
				if genErr != nil || planErr != nil || code == "" {
					t.Fatalf("generate=%v plan=%v bytes=%d", genErr, planErr, len(code))
				}
				return
			}
			if code != "" {
				t.Errorf("generated %d bytes for unsafe predicate", len(code))
			}
			for _, err := range []error{genErr, planErr} {
				if err == nil || !strings.Contains(err.Error(), "query Find") || !strings.Contains(err.Error(), "/*?null_is_null:name*/") || !strings.Contains(err.Error(), "IS NOT DISTINCT FROM") {
					t.Errorf("expected null-safe comparison diagnostic, got %v", err)
				}
			}
		})
	}
}

func TestSQLNullIsNullVariants(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "schema.sql"), `CREATE TABLE Singers (SingerId INT64 NOT NULL, Name STRING(MAX)) PRIMARY KEY(SingerId);`)
	cfg := QueryCodegenConfig{Package: "db", Client: GoStructTargetSpanner,
		Schemas: []QueryCodegenSchema{{Name: "app", Dialect: "spanner", DDL: "schema.sql"}},
		Queries: []QueryCodegenQuery{{Name: "Find", Catalog: "app", ResultStruct: "Singer",
			Params: []QueryCodegenParam{
				{Name: "name", Type: "STRING", Optional: "null_is_null"},
				{Name: "other", Type: "STRING", Optional: "null_is_null"},
				{Name: "extra", Type: "INT64", Optional: "omit_when_null"},
			},
		}},
	}
	const prefix = `SELECT SingerId FROM Singers WHERE Name IS NOT DISTINCT FROM @name
		OR Name IS NOT DISTINCT FROM @other
		/*?optional:extra*/ AND SingerId = @extra AND `
	for _, tc := range []struct{ condition, want string }{
		{"Name IS NOT DISTINCT FROM @OTHER", ""},
		{"Name = @OTHER", `variant extra: param "other"`},
		{"Name = @name", `variant extra: param "name"`},
	} {
		cfg.Queries[0].SQL = prefix + tc.condition + " /*?end*/"
		_, err := BuildQueryCodegenPlan(cfg, dir)
		if tc.want == "" {
			if err != nil {
				t.Errorf("condition %q: %v", tc.condition, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("condition %q: got %v, want diagnostic %q", tc.condition, err, tc.want)
		}
	}

	// The safe use disappears when the optional block is absent.
	cfg.Queries[0].SQL = `SELECT SingerId FROM Singers WHERE Name IS NOT DISTINCT FROM @name
		/*?optional:extra*/ AND SingerId = @extra AND Name IS NOT DISTINCT FROM @other /*?end*/`
	_, err := BuildQueryCodegenPlan(cfg, dir)
	if err == nil || !strings.Contains(err.Error(), `variant (none): param "other"`) || !strings.Contains(err.Error(), "must appear in every variant") {
		t.Errorf("expected an absent-parameter diagnostic, got %v", err)
	}
}
