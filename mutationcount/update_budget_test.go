package mutationcount

import (
	"slices"
	"testing"
)

func updateOne(t *testing.T, a *Analyzer, table string, columns ...string) UpdateBudget {
	t.Helper()
	r, err := a.UpdateBudgets(table, columns, MaxMutationsPerCommit)
	if err != nil || len(r.Updates) != 1 {
		t.Fatalf("updates %+v error %v", r, err)
	}
	return r.Updates[0]
}

func TestUpdateBudgetsColumnSet(t *testing.T) {
	a := mutationTestAnalyzer(t, `CREATE TABLE Items(Id INT64 NOT NULL, RefKey INT64,A STRING(MAX),B STRING(MAX)) PRIMARY KEY(Id);
CREATE INDEX ByRef ON Items(RefKey) STORING(A,B);`)
	r, err := a.UpdateBudgets("items", nil, 60_000)
	if err != nil || r.Table != "Items" || len(r.Updates) != 3 || len(r.Excluded) != 1 || r.Excluded[0].Reason != "primary_key" || r.ByteLimitChecked {
		t.Fatalf("report %+v, error %v", r, err)
	}
	for i, want := range []struct {
		column string
		lo, hi int64
	}{{"RefKey", 2, 6}, {"A", 4, 4}, {"B", 4, 4}} {
		b := r.Updates[i]
		if !slices.Equal(b.Columns, []string{want.column}) || len(b.Indexes) != 1 || b.Indexes[0].Name != "ByRef" {
			t.Fatal(b)
		}
		for _, c := range []UpdateCost{b.DML, b.Mutation} {
			assertMutationInterval(t, c.PerRow, want.lo, mutationTestInt(want.hi))
			if *c.RowsAtUpperCost != 60_000/want.hi || *c.RowsAtLowerCost != 60_000/want.lo || c.IfStoredWritten != nil {
				t.Fatal(c)
			}
		}
	}
	// Sharing the key and the same index entry makes the two updates non-additive.
	b := updateOne(t, a, "Items", "b", "A")
	if !slices.Equal(b.Columns, []string{"A", "B"}) || *b.DML.RowsAtUpperCost != 13333 {
		t.Fatal(b)
	}
	assertMutationInterval(t, b.Base, 3, mutationTestInt(3))
	assertMutationInterval(t, b.Indexes[0].Count, 3, mutationTestInt(3))
	assertMutationInterval(t, b.Mutation.PerRow, 6, mutationTestInt(6))
	b.Indexes[0].Keys[0] = "untrusted"
	if updateOne(t, a, "Items", "A").Indexes[0].Keys[0] != "RefKey" {
		t.Fatal("aliased key")
	}
	for _, v := range [][]string{{"Id"}, {"id", "A"}, {"A", "a"}, {"bogus"}, {""}} {
		if _, err := a.UpdateBudgets("Items", v, 10); err == nil {
			t.Fatalf("accepted %q", v)
		}
	}
	for _, n := range []int64{-1, 0, 80001} {
		if _, err := a.UpdateBudgets("Items", nil, n); err == nil {
			t.Fatalf("accepted %d", n)
		}
	}
	if _, err := a.UpdateBudgets("Missing", nil, 10); err == nil {
		t.Fatal("unknown table")
	}
	small, err := a.UpdateBudgets("Items", []string{"A"}, 3)
	if err != nil || *small.Updates[0].DML.RowsAtUpperCost != 0 {
		t.Fatalf("zero rows, not unknown: %+v %v", small, err)
	}
}

func TestUpdateBudgetsGeneratedFlag(t *testing.T) {
	// Existing-row remove and restore controls on managed Spanner and Omni.
	// https://github.com/apstndb/spanalyzer-research/blob/007ec5d3a4cd8c3c83cdd95581a4e5ff8cf380ec/knowledge/research/runtime-verification/group-access-20261224.md
	const ddl = `CREATE TABLE Items(ItemId STRING(36) NOT NULL, RefKey STRING(20) NOT NULL, DeletedAt TIMESTAMP,
IsActive BOOL AS (IF(DeletedAt IS NULL,TRUE,NULL)) STORED) PRIMARY KEY(ItemId);`
	const ordinary = "CREATE INDEX ByDeleted ON Items(DeletedAt,RefKey);"
	const filtered = "CREATE NULL_FILTERED INDEX ByActive ON Items(IsActive,RefKey);"
	for _, tc := range []struct {
		indexes string
		n       int
		dml     int64
	}{{"", 0, 3}, {ordinary, 1, 5}, {filtered, 1, 4}, {ordinary + filtered, 2, 6}} {
		a := mutationTestAnalyzer(t, ddl+tc.indexes)
		if _, err := a.UpdateBudgets("Items", []string{"IsActive"}, 1); err == nil {
			t.Fatal("generated target")
		}
		b := updateOne(t, a, "Items", "DeletedAt")
		if !slices.Equal(b.StoredGenerated, []string{"IsActive"}) || len(b.Indexes) != tc.n {
			t.Fatalf("missing dependency %+v", b)
		}
		for extra, c := range []UpdateCost{b.DML, b.Mutation} {
			assertMutationInterval(t, c.PerRow, 2, nil)
			if c.RowsAtUpperCost != nil || c.IfStoredWritten == nil {
				t.Fatal(c)
			}
			lo := 3 + int64(extra)
			hi := lo + 2*int64(tc.n)
			assertMutationInterval(t, c.IfStoredWritten.PerRow, lo, &hi)
			actual := tc.dml + int64(extra)
			if actual < lo || actual > hi || *c.IfStoredWritten.RowsAtUpperCost != 80000/hi {
				t.Fatalf("missed %d in %+v", actual, c)
			}
		}
	}
}

func TestUpdateBudgetsDependencies(t *testing.T) {
	a := mutationTestAnalyzer(t, `CREATE TABLE T(Shard INT64,Id INT64 NOT NULL,V STRING(MAX),G INT64 AS (LENGTH(V)),H INT64 AS (G+1) STORED) PRIMARY KEY(Shard,Id);
CREATE INDEX ById ON T(Id) STORING(H);`)
	b := updateOne(t, a, "T", "V")
	assertMutationInterval(t, b.Base, 3, nil)
	assertMutationInterval(t, b.Indexes[0].Count, 0, mutationTestInt(2))
	assertMutationInterval(t, b.Mutation.IfStoredWritten.PerRow, 6, mutationTestInt(8))
	a = mutationTestAnalyzer(t, `CREATE TABLE T(Id INT64 NOT NULL,V STRING(MAX),Stamp TIMESTAMP DEFAULT (PENDING_COMMIT_TIMESTAMP()) ON UPDATE (PENDING_COMMIT_TIMESTAMP()) OPTIONS(allow_commit_timestamp=true)) PRIMARY KEY(Id);
CREATE INDEX ByStamp ON T(Stamp);`)
	b = updateOne(t, a, "T", "V")
	if !slices.Equal(b.OnUpdate, []string{"Stamp"}) || b.DML.RowsAtUpperCost != nil || b.Mutation.IfStoredWritten != nil || len(b.Indexes) != 1 {
		t.Fatal(b)
	}
	b = updateOne(t, a, "T", "Stamp", "V")
	assertMutationInterval(t, b.Mutation.PerRow, 3, mutationTestInt(5))
	a = mutationTestAnalyzer(t, `CREATE TABLE T(Id INT64 NOT NULL,J INT64 GENERATED BY DEFAULT AS IDENTITY (BIT_REVERSED_POSITIVE),V INT64) PRIMARY KEY(Id);`)
	if _, err := a.UpdateBudgets("T", []string{"J"}, 1); err == nil {
		t.Fatal("identity target")
	}
	b = updateOne(t, a, "T", "V")
	if b.DML.RowsAtUpperCost != nil || !slices.Contains(b.Uncertainties, "identity_generation") {
		t.Fatal(b)
	}
}

func TestUpdateBudgetsBacking(t *testing.T) {
	a := mutationTestAnalyzer(t, `CREATE TABLE P(Id INT64 NOT NULL) PRIMARY KEY(Id);
CREATE TABLE C(Id INT64 NOT NULL, Pid INT64, V INT64,
CONSTRAINT F1 FOREIGN KEY (Pid) REFERENCES P(Id),
CONSTRAINT F2 FOREIGN KEY (Pid) REFERENCES P(Id)) PRIMARY KEY(Id);`)
	b := updateOne(t, a, "C", "V")
	assertMutationInterval(t, b.DML.PerRow, 2, mutationTestInt(2))
	b = updateOne(t, a, "C", "Pid")
	if len(b.Indexes) != 1 || b.Indexes[0].Name != "" || !b.Indexes[0].Managed || b.Indexes[0].Origin != "predicted_fk" {
		t.Fatal(b)
	}
	assertMutationInterval(t, b.Mutation.PerRow, 2, mutationTestInt(4))
	observed, err := a.WithObservedIndexes(a.SchemaSHA256(), []IndexObservation{{Table: "C", Name: "Physical", Columns: []string{"Pid", "Id"}, Managed: true, Type: "INDEX", State: "READ_WRITE", NullFiltered: true}})
	if err != nil {
		t.Fatal(err)
	}
	b = updateOne(t, observed, "C", "Pid")
	if len(b.Indexes) != 1 || b.Indexes[0].Name != "Physical" || b.Indexes[0].Origin != "observed_snapshot" {
		t.Fatal(b)
	}
	assertMutationInterval(t, b.Mutation.PerRow, 2, mutationTestInt(4))
}

func TestUpdateBudgetsUnresolvedForeignKey(t *testing.T) {
	// A descending parent key leaves its supporting layout unresolved.
	a := mutationTestAnalyzer(t, `CREATE TABLE P(Id INT64 NOT NULL,V INT64) PRIMARY KEY(Id DESC);
CREATE TABLE C(Id INT64 NOT NULL, Pid INT64, FOREIGN KEY (Pid) REFERENCES P(Id)) PRIMARY KEY(Id);`)
	b := updateOne(t, a, "P", "V")
	if b.Mutation.RowsAtUpperCost != nil || !slices.Contains(b.Uncertainties, "unresolved_fk_layout:descending_primary_key") {
		t.Fatal(b)
	}
}

func TestUpdateBudgetsCombinedWrite(t *testing.T) {
	const ddl = `CREATE TABLE Parents (Id INT64 NOT NULL) PRIMARY KEY (Id);
CREATE TABLE Items (Id INT64 NOT NULL, Pid INT64 NOT NULL, RefKey INT64 NOT NULL,
A STRING(50) NOT NULL, B STRING(50) NOT NULL, DeletedAt TIMESTAMP,
IsActive BOOL AS (IF(DeletedAt IS NULL, TRUE, NULL)) STORED) PRIMARY KEY (Id);
CREATE INDEX ByRef ON Items(RefKey) STORING (A, B);
CREATE NULL_FILTERED INDEX ByActive ON Items(IsActive, RefKey);
ALTER TABLE Items ADD CONSTRAINT Link FOREIGN KEY (Pid) REFERENCES Parents(Id);`
	a := mutationTestAnalyzer(t, ddl)
	// One PK, five updated values and one generated flag. A key move on
	// ByRef can charge four. ByActive and the FK each contribute 0..2.
	b := updateOne(t, a, "Items", "Pid", "RefKey", "A", "B", "DeletedAt")
	if len(b.Indexes) != 3 {
		t.Fatal(b)
	}
	assertMutationInterval(t, b.DML.PerRow, 6, nil)
	assertMutationInterval(t, b.DML.IfStoredWritten.PerRow, 7, mutationTestInt(15))
	assertMutationInterval(t, b.Mutation.IfStoredWritten.PerRow, 8, mutationTestInt(16))
}

func TestUpdateBudgetIndependentChannels(t *testing.T) {
	b := updateOne(t, mutationTestAnalyzer(t, mutationTestDDL), "Events", "Active")
	*b.Mutation.PerRow.Upper = 0
	*b.Mutation.RowsAtLowerCost = 0
	*b.Mutation.RowsAtUpperCost = 0
	if *b.DML.PerRow.Upper != 6 || *b.DML.RowsAtLowerCost != 26666 || *b.DML.RowsAtUpperCost != 13333 {
		t.Fatal("coupled DML and Mutation API estimates")
	}
}

func TestUpdateBudgetLimits(t *testing.T) {
	for _, c := range []struct{ ddl, reason string }{
		{`CREATE TABLE T(Id INT64 AS (V+1) STORED, V INT64 NOT NULL) PRIMARY KEY(Id);`, "generated_update_dependency_not_evaluated"},
		{`CREATE TABLE T(Id INT64 NOT NULL,V STRING(MAX),Tokens TOKENLIST AS (TOKENIZE_FULLTEXT(V)) HIDDEN) PRIMARY KEY(Id);
CREATE SEARCH INDEX SearchTitle ON T(Tokens);`, "search_index_accounting"},
		{`CREATE TABLE P(A INT64 NOT NULL,B INT64 NOT NULL,C INT64 NOT NULL) PRIMARY KEY(A,B,C);
CREATE TABLE T(X INT64 NOT NULL,Y INT64 NOT NULL,Z INT64 NOT NULL,V INT64,
 FOREIGN KEY (X,Y,Z) REFERENCES P(B,C,A)) PRIMARY KEY(Y,Z,X);`, "cyclic_pk_permutation"},
	} {
		b := updateOne(t, mutationTestAnalyzer(t, c.ddl), "T", "V")
		if b.DML.PerRow.Upper != nil || b.DML.IfStoredWritten != nil || b.Mutation.IfStoredWritten != nil || !slices.Contains(b.Uncertainties, c.reason) {
			t.Fatalf("expected %s: %+v", c.reason, b)
		}
	}
	a := mutationTestAnalyzer(t, `CREATE TABLE T(Id INT64 NOT NULL, V INT64) PRIMARY KEY(Id);
CREATE INDEX ByV ON T(V) WHERE V IS NOT NULL;`)
	b := updateOne(t, a, "T", "V")
	assertMutationInterval(t, b.Mutation.PerRow, 2, mutationTestInt(4))
	if !slices.Contains(b.Uncertainties, "index_predicate_not_evaluated:ByV") {
		t.Fatal(b)
	}
}
