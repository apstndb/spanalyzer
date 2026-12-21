package mutationcount

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/ddl"
)

// GoogleSQL primary fixture, including two user indexes with matching
// keys. These seven logical layouts deliberately omit the physical names.
// https://github.com/apstndb/spanalyzer-research/blob/6da7ab2e39129d4339d2e87b8875ca1b53a877e7/knowledge/research/runtime-verification/evidence/fk-index-resolution-20261118/receipt.json
const backingFixture = `
CREATE TABLE p(id INT64 NOT NULL, code STRING(10)) PRIMARY KEY(id);
CREATE TABLE q(id INT64 NOT NULL, code STRING(10)) PRIMARY KEY(id);
CREATE TABLE c(id INT64 NOT NULL, code STRING(10)) PRIMARY KEY(id);
CREATE TABLE covered(owner INT64 NOT NULL, id INT64 NOT NULL) PRIMARY KEY(owner,id);
CREATE TABLE pa(id INT64 NOT NULL, a INT64, b INT64) PRIMARY KEY(id);
CREATE TABLE pb(id INT64 NOT NULL, a INT64, b INT64) PRIMARY KEY(id);
CREATE TABLE cc(id INT64 NOT NULL, x INT64, y INT64) PRIMARY KEY(id);
CREATE INDEX ix_c_code ON c(code);
CREATE UNIQUE INDEX ix_p_code ON p(code);
ALTER TABLE c ADD CONSTRAINT fk_p FOREIGN KEY(code) REFERENCES p(code);
ALTER TABLE c ADD CONSTRAINT fk_q FOREIGN KEY(code) REFERENCES q(code);
ALTER TABLE covered ADD CONSTRAINT fk_covered FOREIGN KEY(owner) REFERENCES p(id);
ALTER TABLE cc ADD CONSTRAINT fk_rev FOREIGN KEY(x,y) REFERENCES pa(b,a);
ALTER TABLE cc ADD CONSTRAINT fk_fwd FOREIGN KEY(x,y) REFERENCES pb(a,b);`

func TestPredictBackingIndexesRetainedLayouts(t *testing.T) {
	s, err := ddl.Parse("fixture.sql", backingFixture)
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.IndexNames()) != 2 || len(a.IndexCatalog()) != 2 {
		t.Fatal("predictions leaked into declared indexes")
	}
	p := a.PredictBackingIndexes()
	want := []PredictedBackingIndex{
		{Table: "p", Keys: []string{"code"}, Implicit: []string{"id"}, Unique: true, NullFiltered: true, Constraints: []string{"fk_p:referenced"}},
		{Table: "c", Keys: []string{"code"}, Implicit: []string{"id"}, NullFiltered: true, Constraints: []string{"fk_p:referencing", "fk_q:referencing"}},
		{Table: "q", Keys: []string{"code"}, Implicit: []string{"id"}, Unique: true, NullFiltered: true, Constraints: []string{"fk_q:referenced"}},
		{Table: "pa", Keys: []string{"a", "b"}, Implicit: []string{"id"}, Unique: true, NullFiltered: true, Constraints: []string{"fk_rev:referenced"}},
		{Table: "cc", Keys: []string{"y", "x"}, Implicit: []string{"id"}, NullFiltered: true, Constraints: []string{"fk_rev:referencing"}},
		{Table: "pb", Keys: []string{"a", "b"}, Implicit: []string{"id"}, Unique: true, NullFiltered: true, Constraints: []string{"fk_fwd:referenced"}},
		{Table: "cc", Keys: []string{"x", "y"}, Implicit: []string{"id"}, NullFiltered: true, Constraints: []string{"fk_fwd:referencing"}},
	}
	if len(p.Unresolved) != 0 || !reflect.DeepEqual(p.Indexes, want) {
		t.Fatalf("layouts = %+v, want %+v", p, want)
	}
	p.Indexes[0].Keys[0] = "changed"
	p.Indexes[0].Implicit[0] = "changed"
	p.Indexes[0].Constraints[0] = "changed"
	p.Indexes[1].Table = "changed"
	if !reflect.DeepEqual(a.PredictBackingIndexes().Indexes, want) {
		t.Fatal("returned predictions alias analyzer state")
	}
}

func TestPredictBackingIndexesConstraintLifetime(t *testing.T) {
	const first = "ALTER TABLE c DROP CONSTRAINT fk_p;"
	const last = "ALTER TABLE c DROP CONSTRAINT fk_q;"
	const info = "ALTER TABLE c ADD CONSTRAINT fk_info FOREIGN KEY(code) REFERENCES p(code) NOT ENFORCED;"
	for _, tc := range []struct {
		changes   string
		n         int
		selectors []string
	}{
		{first, 6, []string{"fk_q:referencing"}},
		{first + last, 4, nil},
		{first + last + info, 5, []string{"fk_info:referenced"}},
	} {
		a := mutationTestAnalyzer(t, backingFixture+tc.changes)
		p := a.PredictBackingIndexes()
		var selectors []string
		for _, idx := range p.Indexes {
			if idx.Table == "p" || idx.Table == "c" {
				selectors = append(selectors, idx.Constraints...)
			}
		}
		if len(p.Unresolved) != 0 || len(p.Indexes) != tc.n || !slices.Equal(selectors, tc.selectors) {
			t.Errorf("after %s got %+v", tc.changes, p)
		}
	}
	for _, bad := range []string{first + first, info + info, "ALTER TABLE c ADD CONSTRAINT num CHECK(id>0);"} {
		if _, err := NewFromDDL(backingFixture + bad); err == nil {
			t.Errorf("accepted invalid or unmodeled change %q", bad)
		}
	}
}

func TestPredictBackingIndexesKeyOrder(t *testing.T) {
	// A gap at B ends the matched PK prefix. C follows D in the table.
	const ddlText = `CREATE SCHEMA NS;
CREATE TABLE NS.P(D INT64 NOT NULL, C INT64, A INT64 NOT NULL, B INT64 NOT NULL) PRIMARY KEY(A,B,C);
CREATE TABLE NS.C(Id INT64 NOT NULL, X INT64 NOT NULL, Y INT64 NOT NULL, Z INT64 NOT NULL,
  FOREIGN KEY(X,Y,Z) REFERENCES NS.P(C,A,D)) PRIMARY KEY(X,Id);`
	p := mutationTestAnalyzer(t, ddlText).PredictBackingIndexes()
	want := []PredictedBackingIndex{
		{Table: "NS.P", Keys: []string{"A", "D", "C"}, Implicit: []string{"B"}, Unique: true, NullFiltered: true},
		{Table: "NS.C", Keys: []string{"Y", "Z", "X"}, Implicit: []string{"Id"}},
	}
	if len(p.Unresolved) != 0 || !reflect.DeepEqual(p.Indexes, want) {
		t.Fatalf("got %+v, want %+v", p, want)
	}
}

// Both PK orders below contradict a prefix-only test on managed Spanner
// and Omni. The inverse case did not yield a successful CommitStats sample.
// https://github.com/apstndb/spanalyzer-research/blob/6da7ab2e39129d4339d2e87b8875ca1b53a877e7/knowledge/research/runtime-verification/evidence/fk-backing-index-20261112/managed.jsonl
func TestPredictBackingIndexesPKPermutation(t *testing.T) {
	const tmpl = `CREATE TABLE P(A INT64 NOT NULL,B INT64 NOT NULL,C INT64 NOT NULL) PRIMARY KEY(A,B,C);
CREATE TABLE T(CA INT64 NOT NULL, CB INT64 NOT NULL, CC INT64 NOT NULL,
 CONSTRAINT F FOREIGN KEY(CA,CB,CC) REFERENCES P(%s)) PRIMARY KEY(%s);`
	for _, order := range []string{"CC,CA,CB", "CB,CC,CA"} {
		a := mutationTestAnalyzer(t, fmt.Sprintf(tmpl, "B,C,A", order))
		p := a.PredictBackingIndexes()
		want := UnresolvedBackingIndex{Table: "T", Constraint: "F", Side: "referencing", Reason: "cyclic_pk_permutation"}
		if len(p.Indexes) != 0 || !slices.Equal(p.Unresolved, []UnresolvedBackingIndex{want}) {
			t.Fatalf("PK %s: %+v", order, p)
		}
		p.Unresolved[0].Reason = "changed"
		report, err := a.AnalyzeDML([]string{"INSERT INTO T(CA,CB,CC) VALUES(2,3,1)"}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if report.BackingIndexPrediction == nil || !slices.Equal(report.BackingIndexPrediction.Unresolved, []UnresolvedBackingIndex{want}) {
			t.Fatalf("report %v", report.BackingIndexPrediction)
		}
		assertMutationInterval(t, report.Bounds.Count, 3, mutationTestInt(4))
	}
	// A known physical index still resolves to its FK, even when DDL
	// alone cannot tell whether the referencing PK covers it.
	checkFKSelectors(t, fmt.Sprintf(tmpl, "B,C,A", "CC,CA,CB"), []IndexObservation{
		observedFKIndex("T", "physical", false, false, "CC", "CA", "CB"),
	}, map[string][]string{"physical": {"F:referencing"}})
	// A simple swap is its own inverse and can be covered.
	swap := mutationTestAnalyzer(t, fmt.Sprintf(tmpl, "B,A,C", "CB,CA,CC")).PredictBackingIndexes()
	if len(swap.Unresolved)+len(swap.Indexes) != 0 {
		t.Fatalf("swap: %+v", swap)
	}
}

func TestPredictionDoesNotSupplyPhysicalEvidence(t *testing.T) {
	const schema = `CREATE TABLE P(Id INT64 NOT NULL) PRIMARY KEY(Id);
CREATE TABLE Q(Id INT64 NOT NULL) PRIMARY KEY(Id);
CREATE TABLE T(Id INT64 NOT NULL, X INT64,
 CONSTRAINT OneRef FOREIGN KEY(X) REFERENCES P(Id),
 CONSTRAINT TwoRef FOREIGN KEY(X) REFERENCES Q(Id)) PRIMARY KEY(Id);`
	a := mutationTestAnalyzer(t, schema)
	statements := []string{"INSERT INTO T(Id,X) VALUES(1,2)"}
	r, err := a.AnalyzeDML(statements, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Indexes) != 0 || r.BackingIndexPrediction == nil || len(r.BackingIndexPrediction.Indexes) != 1 {
		t.Fatalf("expected one shared forecast: %+v", r)
	}
	assertMutationInterval(t, r.Bounds.Count, 2, mutationTestInt(3))
	raw, err := json.Marshal(r.BackingIndexPrediction)
	if err != nil || strings.Contains(string(raw), `"name":`) {
		t.Fatalf("physical name in %s: %v", raw, err)
	}
	b, err := a.WithObservedIndexes(a.SchemaSHA256(), []IndexObservation{observedFKIndex("T", "observed", false, true, "X")})
	if err != nil {
		t.Fatal(err)
	}
	observed, err := b.AnalyzeDML(statements, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if observed.BackingIndexPrediction != nil || len(observed.Indexes) != 1 || !slices.Equal(observed.Indexes[0].Constraints, []string{"OneRef:referencing", "TwoRef:referencing"}) {
		t.Fatalf("expected one physical index, got %+v", observed)
	}
	assertMutationInterval(t, observed.Bounds.Count, 3, mutationTestInt(3))
}

func TestPredictBackingIndexesActiveTables(t *testing.T) {
	const create = `CREATE TABLE P(Id INT64 NOT NULL) PRIMARY KEY(Id);
CREATE TABLE C(Id INT64 NOT NULL, Kid INT64, CONSTRAINT F FOREIGN KEY(Kid) REFERENCES P(Id)) PRIMARY KEY(Id);`
	for _, tc := range []struct {
		sql   string
		table string
	}{
		{"ALTER TABLE P RENAME TO P2; RENAME TABLE C TO C2;", "C2"},
		{"DROP TABLE C; CREATE TABLE C(Id INT64 NOT NULL) PRIMARY KEY(Id);", ""},
	} {
		a := mutationTestAnalyzer(t, create+tc.sql)
		got := a.PredictBackingIndexes()
		want := []PredictedBackingIndex{}
		if tc.table != "" {
			want = []PredictedBackingIndex{{
				Table: tc.table, Keys: []string{"Kid"}, Implicit: []string{"Id"},
				NullFiltered: true, Constraints: []string{"F:referencing"},
			}}
		}
		if len(got.Unresolved) != 0 || !reflect.DeepEqual(got.Indexes, want) {
			t.Errorf("%s: got %+v, want %+v", tc.sql, got, want)
		}
	}
}

func TestPredictBackingIndexesUnresolved(t *testing.T) {
	const parent = "CREATE TABLE P(Id INT64 NOT NULL) PRIMARY KEY(Id);"
	for _, tc := range []struct {
		ddl, reason string
		n           int
	}{
		{parent + "CREATE TABLE C(Id INT64 NOT NULL, X INT64, FOREIGN KEY(X) REFERENCES P(Id)) PRIMARY KEY(Id DESC);", "descending_primary_key", 1},
		{"CREATE TABLE C(X INT64, FOREIGN KEY(X) REFERENCES Missing(Id)) PRIMARY KEY(X);", "unresolved_fk_columns", 2},
		{parent + "CREATE TABLE C(Id INT64 NOT NULL, X INT64, x INT64, FOREIGN KEY(X) REFERENCES P(Id)) PRIMARY KEY(Id);", "unresolved_fk_columns", 2},
		{parent + "CREATE TABLE C(Id INT64 NOT NULL, X INT64, FOREIGN KEY(X,X) REFERENCES P(Id)) PRIMARY KEY(Id);", "unresolved_fk_columns", 2},
	} {
		got := mutationTestAnalyzer(t, tc.ddl).PredictBackingIndexes()
		if len(got.Indexes) != 0 || len(got.Unresolved) != tc.n {
			t.Errorf("%s: %+v", tc.ddl, got)
		}
		for _, u := range got.Unresolved {
			if u.Reason != tc.reason || u.Constraint != "" {
				t.Errorf("%s: %+v", tc.ddl, u)
			}
		}
	}
}

func TestBackingIndexAfterConstraintReplacement(t *testing.T) {
	const create = `CREATE TABLE P(Id INT64 NOT NULL) PRIMARY KEY(Id);
CREATE TABLE C(Id INT64 NOT NULL, X INT64, CONSTRAINT OldRef FOREIGN KEY(X) REFERENCES P(Id)) PRIMARY KEY(Id);
ALTER TABLE C DROP CONSTRAINT oldref;`
	const replace = create + "ALTER TABLE C ADD CONSTRAINT NewRef FOREIGN KEY(X) REFERENCES P(Id);"
	got := mutationTestAnalyzer(t, replace).PredictBackingIndexes()
	if len(got.Unresolved) != 0 || len(got.Indexes) != 1 || !slices.Equal(got.Indexes[0].Constraints, []string{"NewRef:referencing"}) {
		t.Fatalf("unexpected final constraints: %+v", got)
	}
	checkFKSelectors(t, replace, []IndexObservation{
		observedFKIndex("C", "child", false, true, "X"),
	}, map[string][]string{"child": {"NewRef:referencing"}})
}

func TestBackingIndexDescendingCoverage(t *testing.T) {
	for _, tc := range []struct {
		parent, child string
		unresolved    []string
	}{
		{"Id DESC", "X,Id", []string{"referenced"}},
		{"Id", "X DESC,Id", []string{"referencing"}},
		{"Id DESC", "X DESC,Id", []string{"referenced", "referencing"}},
		{"Id", "X,Id DESC", nil}, // The trailing key does not participate in coverage.
	} {
		ddl := fmt.Sprintf(`CREATE TABLE P(Id INT64 NOT NULL) PRIMARY KEY(%s);
CREATE TABLE C(Id INT64 NOT NULL, X INT64 NOT NULL, CONSTRAINT F FOREIGN KEY(X) REFERENCES P(Id)) PRIMARY KEY(%s);`, tc.parent, tc.child)
		a := mutationTestAnalyzer(t, ddl)
		got := a.PredictBackingIndexes()
		if len(got.Indexes) != 0 || len(got.Unresolved) != len(tc.unresolved) {
			t.Errorf("for %s got %+v", ddl, got)
			continue
		}
		for i, side := range got.Unresolved {
			if side.Side != tc.unresolved[i] || side.Reason != "descending_primary_key" || side.Constraint != "F" {
				t.Errorf("for %s got %+v", ddl, side)
			}
		}
	}
}
