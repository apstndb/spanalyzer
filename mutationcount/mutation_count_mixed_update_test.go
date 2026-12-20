package mutationcount

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestMutationCountMixedUpdateBoundaries(t *testing.T) {
	const ddl = `CREATE TABLE T(P INT64 NOT NULL,Id INT64 NOT NULL,K STRING(4),V STRING(4)) PRIMARY KEY(P,Id);
 CREATE NULL_FILTERED INDEX I ON T(K) STORING(V);`
	a := mutationTestAnalyzer(t, ddl)
	fact := func(k any, v string) RowFacts {
		return RowFacts{Exists: mutationTestBool(true), Old: map[string]any{"K": k, "V": v}}
	}
	first, second := fact("a", "x"), fact("b", "x")
	first.Rows, second.Rows = mutationTestInt(1), mutationTestInt(1)
	input := Transaction{
		Statements: []string{"UPDATE T SET K='b' WHERE P=1 AND Id=2", "UPDATE T SET K=NULL WHERE P=1 AND Id=2"},
		Mutations: json.RawMessage(`[
  {"update":{"table":"T","columns":["P","Id","V"],"values":[["1","2","y"]]}},
  {"update":{"table":"T","columns":["P","Id","K"],"values":[["1","2","a"]]}}
 ]`),
	}
	r, err := a.AnalyzeTransaction(input, Options{Facts: []RowFacts{first, second, fact(nil, "x"), fact(nil, "x")}})
	if err != nil {
		t.Fatal(err)
	}
	// Two separate DML boundaries (move, remove), then one buffered insert.
	assertMutationInterval(t, r.Effective, 18, mutationTestInt(18))
	assertMutationInterval(t, r.OldRows.Statements[0].Count, 6, mutationTestInt(6))
	assertMutationInterval(t, r.OldRows.Statements[1].Count, 4, mutationTestInt(4))
	assertMutationInterval(t, r.OldRows.BufferedCommit.Count, 8, mutationTestInt(8))
	assertMutationInterval(t, r.Bounds.Count, 0, nil)
	assertMutationInterval(t, r.Bounds.BufferedCommit.Count, 0, nil)
	if r.Bounds.LimitVerdict != "indeterminate" || r.OldRows.GateEligible || !slices.Contains(r.OldRows.Reasons, "mixed_stage_same_row_update_sum") {
		t.Fatal(r)
	}
}

func TestMutationCountMixedUpdateGuards(t *testing.T) {
	const base = `CREATE TABLE T(P INT64 NOT NULL,Id INT64 NOT NULL,K STRING(4),V STRING(4)) PRIMARY KEY(P,Id);`
	const statement = "UPDATE T SET K='b' WHERE P=1 AND Id=2"
	const update = `[{"update":{"table":"T","columns":["P","Id","K"],"values":[["1","2","a"]]}}]`
	a := mutationTestAnalyzer(t, base+"CREATE INDEX I ON T(K);")
	facts := func() []RowFacts {
		return []RowFacts{
			{Rows: mutationTestInt(1), Exists: mutationTestBool(true), Old: map[string]any{"K": "a", "V": "x"}},
			{Exists: mutationTestBool(true), Old: map[string]any{"K": "b", "V": "x"}},
		}
	}
	check := func(t *testing.T, a *Analyzer, stmt, wire string, rows []RowFacts, exact bool) {
		t.Helper()
		r, err := a.AnalyzeTransaction(Transaction{Statements: []string{stmt}, Mutations: json.RawMessage(wire)}, Options{Facts: rows})
		if err != nil {
			t.Fatal(err)
		}
		if exact {
			assertMutationInterval(t, r.Effective, 10, mutationTestInt(10))
			return
		}
		assertMutationInterval(t, r.Effective, 0, nil)
		if r.OldRows != nil && !slices.Contains(r.OldRows.Reasons, "mixed_stage_related_writes_not_calibrated") {
			t.Fatal(r)
		}
	}
	check(t, a, statement, update, facts(), true)
	check(t, a, statement, update, nil, false)
	snapshot, err := a.WithObservedIndexes(a.SchemaSHA256(), []IndexObservation{
		{Table: "T", Name: "I", Type: "INDEX", State: "READ_WRITE", Columns: []string{"K"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	check(t, snapshot, statement, update, facts(), false)
	nullable := mutationTestAnalyzer(t, "CREATE TABLE T(P INT64,Id INT64 NOT NULL,K STRING(4),V STRING(4)) PRIMARY KEY(P,Id);CREATE INDEX I ON T(K);")
	check(t, nullable, "UPDATE T SET K='b' WHERE P=NULL AND Id=2",
		`[{"update":{"table":"T","columns":["P","Id","K"],"values":[[null,"2","a"]]}}]`, facts(), false)
	for _, wire := range []string{
		`[{"update":{"table":"T","columns":["P","Id","K"],"values":[["1","2","a"],["1","3","a"]]}}]`,
		`[{"update":{"table":"T","columns":["P","Id","K"],"values":[["1","3","a"],["1","2","a"]]}}]`,
	} {
		check(t, a, statement, wire, append(facts(), facts()[1]), false)
	}
	for _, stmt := range []string{"UPDATE T SET K='b' WHERE Id=2", "UPDATE T SET K='b' WHERE P=1 OR Id=2", "UPDATE T SET K=LOWER('B') WHERE P=1 AND Id=2"} {
		check(t, a, stmt, update, facts(), false)
	}
	for _, change := range []func([]RowFacts){
		func(f []RowFacts) { f[1].Old["K"] = "a" },
		func(f []RowFacts) { f[1].Old["Id"] = "3" },
		func(f []RowFacts) { delete(f[0].Old, "V") },
		func(f []RowFacts) { delete(f[1].Old, "V") },
		func(f []RowFacts) { f[0].Rows = nil },
		func(f []RowFacts) { f[0].Rows = mutationTestInt(0) },
		func(f []RowFacts) { f[1].Exists = nil },
		func(f []RowFacts) { f[0].Old["P"] = "3" },
	} {
		f := facts()
		change(f)
		check(t, a, statement, update, f, false)
	}
	check(t, a, statement, `[{"replace":{"table":"T","columns":["P","Id","K"],"values":[["1","2","a"]]}}]`, facts(), false)
	for _, extra := range []string{
		"CREATE UNIQUE INDEX I ON T(K);",
		"CREATE TABLE Child(P INT64 NOT NULL, Id INT64 NOT NULL, FOREIGN KEY (P,Id) REFERENCES T(P,Id)) PRIMARY KEY(P,Id);",
		"CREATE TABLE Child(P INT64 NOT NULL, Id INT64 NOT NULL) PRIMARY KEY(P,Id), INTERLEAVE IN PARENT T;",
	} {
		check(t, mutationTestAnalyzer(t, base+extra), statement, update, facts(), false)
	}
}
