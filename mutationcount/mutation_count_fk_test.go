package mutationcount

import (
	"slices"
	"testing"
)

// Both FK declarations start with (x,y). Managed Spanner and Omni returned
// different child IndexScan targets. Use opaque names so only the catalog
// can disambiguate them. See the primary GoogleSQL fixture at
// https://github.com/apstndb/spanalyzer-research/blob/6da7ab2e39129d4339d2e87b8875ca1b53a877e7/knowledge/research/runtime-verification/fk-backing-index-resolution-20261118.md
const reversedFKDDL = `
CREATE TABLE pa(id INT64 NOT NULL, a INT64, b INT64) PRIMARY KEY(id);
CREATE TABLE pb(id INT64 NOT NULL, a INT64, b INT64) PRIMARY KEY(id);
CREATE TABLE cc(id INT64 NOT NULL, x INT64, y INT64,
  CONSTRAINT fk_rev FOREIGN KEY(x,y) REFERENCES pa(b,a),
  CONSTRAINT fk_fwd FOREIGN KEY(x,y) REFERENCES pb(a,b)) PRIMARY KEY(id);`

func observedFKIndex(table, name string, unique, filtered bool, keys ...string) IndexObservation {
	return IndexObservation{Table: table, Name: name, Type: "INDEX", State: "READ_WRITE",
		Columns: keys, Unique: unique, NullFiltered: filtered, Managed: true}
}

func checkFKSelectors(t *testing.T, ddl string, snapshot []IndexObservation, want map[string][]string) {
	t.Helper()
	a := mutationTestAnalyzer(t, ddl)
	with, err := a.WithObservedIndexes(a.SchemaSHA256(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	catalog := with.IndexCatalog()
	if len(catalog) != len(snapshot) {
		t.Fatalf("catalog length %d, want %d", len(catalog), len(snapshot))
	}
	for _, i := range catalog {
		if !slices.Equal(i.Constraints, want[i.Name]) {
			t.Errorf("%s %s%v got %v, want %v", i.Name, i.Table, i.Keys, i.Constraints, want[i.Name])
		}
	}
}

func TestObservedFKCompositeOrdering(t *testing.T) {
	indexes := []IndexObservation{
		observedFKIndex("cc", "one", false, true, "x", "y"),
		observedFKIndex("pa", "two", true, true, "a", "b"),
		observedFKIndex("cc", "three", false, true, "y", "x"),
		observedFKIndex("pb", "four", true, true, "a", "b"),
	}
	want := map[string][]string{
		"one": {"fk_fwd:referencing"}, "two": {"fk_rev:referenced"},
		"three": {"fk_rev:referencing"}, "four": {"fk_fwd:referenced"},
	}
	checkFKSelectors(t, reversedFKDDL, indexes, want)
	slices.Reverse(indexes)
	checkFKSelectors(t, reversedFKDDL, indexes, want)

	// A unique managed key observed in a different order takes precedence
	// over any prediction based on the parent table's column declarations.
	indexes[2].Columns = []string{"b", "a"}
	checkFKSelectors(t, reversedFKDDL, indexes, map[string][]string{
		"one": {"fk_rev:referencing", "fk_fwd:referencing"}, "two": {"fk_rev:referenced"},
		"four": {"fk_fwd:referenced"},
	})
}

func TestObservedFKUsesPrimaryKeyOrder(t *testing.T) {
	const ddl = `
CREATE TABLE P(A INT64 NOT NULL, B INT64 NOT NULL) PRIMARY KEY(A,B);
CREATE TABLE C(ID INT64 NOT NULL, X INT64 NOT NULL, Y INT64 NOT NULL,
  CONSTRAINT F FOREIGN KEY(X,Y) REFERENCES P(B,A)) PRIMARY KEY(ID);`
	checkFKSelectors(t, ddl, []IndexObservation{
		observedFKIndex("C", "reverse", false, false, "Y", "X"),
		observedFKIndex("C", "forward", false, false, "X", "Y"),
		observedFKIndex("C", "longer", false, false, "Y", "X", "ID"),
		observedFKIndex("C", "unique", true, false, "Y", "X"),
		observedFKIndex("C", "filtered", false, true, "Y", "X"),
	}, map[string][]string{"reverse": {"F:referencing"}})
}

func TestObservedFKRequiresUnambiguousKeys(t *testing.T) {
	const ddl = `
CREATE TABLE P(id INT64 NOT NULL, a INT64, b INT64) PRIMARY KEY(id);
CREATE TABLE C(id INT64 NOT NULL, x INT64, y INT64,
  CONSTRAINT F FOREIGN KEY(x,y) REFERENCES P(b,a)) PRIMARY KEY(id);`
	child := observedFKIndex("C", "child", false, true, "x", "y")
	parent := observedFKIndex("P", "parent", true, true, "b", "a")
	userIndex := parent
	userIndex.Managed = false
	for _, snapshot := range [][]IndexObservation{
		{child}, {child, userIndex},
		{child, parent, observedFKIndex("P", "other", true, true, "a", "b")},
		{child, observedFKIndex("P", "longer", true, true, "b", "a", "id")},
	} {
		checkFKSelectors(t, ddl, snapshot, nil)
	}
	checkFKSelectors(t, ddl, []IndexObservation{
		child, parent, observedFKIndex("C", "other", false, true, "x", "y"),
	}, map[string][]string{"parent": {"F:referenced"}})
}

func TestObservedFKRejectsAmbiguousColumnSpelling(t *testing.T) {
	// The parser can retain a DDL fragment that a service would reject.
	const ddl = `
CREATE TABLE P(id INT64 NOT NULL) PRIMARY KEY(id);
CREATE TABLE C(id INT64 NOT NULL, x INT64, X INT64,
  CONSTRAINT F FOREIGN KEY(x) REFERENCES P(id)) PRIMARY KEY(id);`
	checkFKSelectors(t, ddl, []IndexObservation{observedFKIndex("C", "ambiguous", false, true, "x")}, nil)
}
