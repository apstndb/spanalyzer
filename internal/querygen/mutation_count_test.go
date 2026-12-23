package querygen

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestWritePlanMutationCountBounds(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "schema.sql"), `CREATE TABLE Events(Shard INT64 NOT NULL,Id INT64 NOT NULL,Active STRING(MAX),Note STRING(MAX),Extra STRING(MAX)) PRIMARY KEY(Shard,Id); CREATE INDEX ByActive ON Events(Active) STORING(Note);`)
	config := QueryCodegenConfig{Package: "db", Client: GoStructTargetSpanner, Schemas: []QueryCodegenSchema{{Name: "app", DDL: "schema.sql"}}}
	for _, column := range []string{"Active", "Note", "Extra"} {
		config.Writes = append(config.Writes, QueryCodegenWrite{Name: "Update" + column, Catalog: "app", Table: "Events", Operation: "update", InputStruct: column + "Input", Update: QueryCodegenWriteUpdate{Columns: []string{column}}, Methods: []string{"mutation", "dml"}})
	}
	plan, err := BuildQueryCodegenPlan(config, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, write := range plan.Writes {
		if write.MutationCountError != "" {
			t.Fatal(write.MutationCountError)
		}
		if len(write.MutationCounts) != 2 {
			t.Fatal("missing per-API accounting")
		}
		m := write.MutationCounts["mutation"].Bounds.Count
		d := write.MutationCounts["dml"].Bounds.Count
		if d.Lower != 0 {
			t.Fatal("generated full-key DML can match no row")
		}
		switch write.Name {
		case "UpdateActive":
			if m.Lower != 3 || m.Upper == nil || *m.Upper != 6 {
				t.Fatal(m)
			}
		case "UpdateNote":
			if m.Lower != 5 || m.Upper == nil || *m.Upper != 5 {
				t.Fatal(m)
			}
		case "UpdateExtra":
			if m.Lower != 3 || m.Upper == nil || *m.Upper != 3 {
				t.Fatal(m)
			}
		}
	}
	b, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"mutation_counts"`) || !strings.Contains(string(b), `"index_effects"`) {
		t.Fatal("structured explain projection lost count evidence")
	}
}

func TestWritePlanKeepsUnavailableCountDiagnostic(t *testing.T) {
	dir := t.TempDir()
	// The first T is the sole effective declaration. Only genuinely
	// conflicting final names should make the count unavailable.
	const ddl = `CREATE TABLE T(Id INT64 NOT NULL,V STRING(MAX)) PRIMARY KEY(Id);
CREATE TABLE IF NOT EXISTS T(Id INT64 NOT NULL,V STRING(MAX)) PRIMARY KEY(Id);`
	writeTestFile(t, filepath.Join(dir, "schema.sql"), ddl)
	config := QueryCodegenConfig{Package: "db", Client: GoStructTargetSpanner, Schemas: []QueryCodegenSchema{{Name: "app", DDL: "schema.sql"}}, Writes: []QueryCodegenWrite{{Name: "Insert", Catalog: "app", Table: "T", Operation: "insert", InputStruct: "Input", Insert: QueryCodegenWriteInsert{Columns: []string{"Id", "V"}}, Methods: []string{"mutation"}}}}
	plan, err := BuildQueryCodegenPlan(config, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Writes) != 1 || plan.Writes[0].MutationCountError != "" || len(plan.Writes[0].MutationCounts) == 0 {
		t.Fatal("a skipped declaration must not prevent mutation accounting")
	}
	writeTestFile(t, filepath.Join(dir, "schema.sql"), ddl+`
CREATE TABLE Other(Id INT64 NOT NULL) PRIMARY KEY(Id);
CREATE TABLE other(Id INT64 NOT NULL) PRIMARY KEY(Id);`)
	plan, err = BuildQueryCodegenPlan(config, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Writes) != 1 || !strings.Contains(plan.Writes[0].MutationCountError, "ambiguous table spelling") {
		t.Fatal("unsupported count catalog must remain explicit without breaking valid DTO planning")
	}
}

func TestWritePlanOmittedKeyCounts(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "schema.sql"), generatedKeyDDL+`
CREATE TABLE T(K INT64, Id INT64 NOT NULL, V INT64 NOT NULL) PRIMARY KEY(K, Id);`)
	config := QueryCodegenConfig{Package: "db", Client: GoStructTargetSpanner, Schemas: []QueryCodegenSchema{{Name: "app", DDL: "schema.sql"}},
		Writes: []QueryCodegenWrite{
			{Name: "Add", Table: "T", InputStruct: "AddRow", Operation: "insert", Insert: QueryCodegenWriteInsert{Columns: []string{"Id", "V"}}},
			{Name: "Save", Table: "Singers", InputStruct: "SaveRow", Operation: "insert_or_update", Insert: QueryCodegenWriteInsert{Columns: []string{"SingerId", "Name"}}, Update: QueryCodegenWriteUpdate{Columns: []string{"Name"}}},
			{Name: "Update", Table: "Singers", InputStruct: "UpdateRow", Operation: "update", Update: QueryCodegenWriteUpdate{Columns: []string{"Name"}}},
		},
	}
	plan, err := BuildQueryCodegenPlan(config, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Writes) != 3 {
		t.Fatalf("got %d writes", len(plan.Writes))
	}
	for _, write := range plan.Writes {
		if write.MutationCountError != "" || len(write.MutationCounts) != 2 {
			t.Fatalf("%s: missing write costs (%s)", write.Name, write.MutationCountError)
		}
		for _, channel := range []string{"mutation", "dml"} {
			got := write.MutationCounts[channel].Effective
			want := int64(2)
			if write.Name == "Update" || (write.Name == "Save" && channel == "dml") {
				want = 3
			}
			if got.Lower > want || got.Upper == nil || *got.Upper < want {
				t.Errorf("%s %s got %+v, want interval containing %d", write.Name, channel, got, want)
			}
		}
	}
}
