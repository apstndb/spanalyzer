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

func fkRef(table string, index int, side, name string) ForeignKeyRef {
	return ForeignKeyRef{DeclaringTable: table, ForeignKeyIndex: index, Side: side, Constraint: name}
}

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
		{Table: "p", Keys: []string{"code"}, Implicit: []string{"id"}, Unique: true, NullFiltered: true, Constraints: []string{"fk_p:referenced"},
			Sources: []ForeignKeyRef{fkRef("c", 0, "referenced", "fk_p")}},
		{Table: "c", Keys: []string{"code"}, Implicit: []string{"id"}, NullFiltered: true, Constraints: []string{"fk_p:referencing", "fk_q:referencing"},
			Sources: []ForeignKeyRef{fkRef("c", 0, "referencing", "fk_p"), fkRef("c", 1, "referencing", "fk_q")}},
		{Table: "q", Keys: []string{"code"}, Implicit: []string{"id"}, Unique: true, NullFiltered: true, Constraints: []string{"fk_q:referenced"},
			Sources: []ForeignKeyRef{fkRef("c", 1, "referenced", "fk_q")}},
		{Table: "pa", Keys: []string{"a", "b"}, Implicit: []string{"id"}, Unique: true, NullFiltered: true, Constraints: []string{"fk_rev:referenced"},
			Sources: []ForeignKeyRef{fkRef("cc", 0, "referenced", "fk_rev")}},
		{Table: "cc", Keys: []string{"y", "x"}, Implicit: []string{"id"}, NullFiltered: true, Constraints: []string{"fk_rev:referencing"},
			Sources: []ForeignKeyRef{fkRef("cc", 0, "referencing", "fk_rev")}},
		{Table: "pb", Keys: []string{"a", "b"}, Implicit: []string{"id"}, Unique: true, NullFiltered: true, Constraints: []string{"fk_fwd:referenced"},
			Sources: []ForeignKeyRef{fkRef("cc", 1, "referenced", "fk_fwd")}},
		{Table: "cc", Keys: []string{"x", "y"}, Implicit: []string{"id"}, NullFiltered: true, Constraints: []string{"fk_fwd:referencing"},
			Sources: []ForeignKeyRef{fkRef("cc", 1, "referencing", "fk_fwd")}},
	}
	if len(p.Unresolved) != 0 || !reflect.DeepEqual(p.Indexes, want) {
		t.Fatalf("layouts = %+v, want %+v", p, want)
	}
	p.Indexes[0].Keys[0] = "changed"
	p.Indexes[0].Implicit[0] = "changed"
	p.Indexes[0].Constraints[0] = "changed"
	p.Indexes[0].Sources[0].DeclaringTable = "changed"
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
		{Table: "NS.P", Keys: []string{"A", "D", "C"}, Implicit: []string{"B"}, Unique: true, NullFiltered: true,
			Sources: []ForeignKeyRef{fkRef("NS.C", 0, "referenced", "")}},
		{Table: "NS.C", Keys: []string{"Y", "Z", "X"}, Implicit: []string{"Id"},
			Sources: []ForeignKeyRef{fkRef("NS.C", 0, "referencing", "")}},
	}
	if len(p.Unresolved) != 0 || !reflect.DeepEqual(p.Indexes, want) {
		t.Fatalf("got %+v, want %+v", p, want)
	}
}

// For a cycle the PK which suppresses the child index differs from the
// order of an index actually built for that FK. The first layout failed at
// DML execution on both engines, so it has no successful count to calibrate.
// https://github.com/apstndb/spanalyzer-research/blob/6da7ab2e39129d4339d2e87b8875ca1b53a877e7/knowledge/research/runtime-verification/evidence/fk-backing-index-20261112/managed.jsonl
func TestPredictBackingIndexesPKPermutation(t *testing.T) {
	const tmpl = `CREATE TABLE P(A INT64 NOT NULL,B INT64 NOT NULL,C INT64 NOT NULL) PRIMARY KEY(A,B,C);
CREATE TABLE T(CA INT64 NOT NULL, CB INT64 NOT NULL, CC INT64 NOT NULL,
 CONSTRAINT F FOREIGN KEY(CA,CB,CC) REFERENCES P(%s)) PRIMARY KEY(%s);`
	for _, tc := range []struct {
		order         string
		indexed, risk bool
	}{
		{"CB,CC,CA", false, true},
		{"CC,CA,CB", true, false},
		{"CA,CB,CC", true, false},
	} {
		a := mutationTestAnalyzer(t, fmt.Sprintf(tmpl, "B,C,A", tc.order))
		p := a.PredictBackingIndexes()
		want := []PredictedBackingIndex{}
		if tc.indexed {
			want = append(want, PredictedBackingIndex{Table: "T", Keys: []string{"CC", "CA", "CB"}, Constraints: []string{"F:referencing"},
				Sources: []ForeignKeyRef{fkRef("T", 0, "referencing", "F")}})
		}
		if len(p.Unresolved) != 0 || !reflect.DeepEqual(p.Indexes, want) {
			t.Errorf("PK %s: %+v, want %+v", tc.order, p, want)
		}
		report, err := a.AnalyzeDML([]string{"INSERT INTO T(CA,CB,CC) VALUES(2,3,1)"}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(report.BackingIndexPrediction, &p) || len(report.Indexes) != 0 {
			t.Fatalf("unexpected catalog %+v", report)
		}
		if got := report.Bounds.Results[0].Reasons; slices.Contains(got, "cyclic_pk_permutation") != tc.risk {
			t.Errorf("PK %s: reasons %v, want risk %t", tc.order, got, tc.risk)
		}
		assertMutationInterval(t, report.Bounds.Count, 3, mutationTestInt(4))
	}
	// Observed selectors follow the actual key, not the PK omission test.
	checkFKSelectors(t, fmt.Sprintf(tmpl, "B,C,A", "CC,CA,CB"), []IndexObservation{
		observedFKIndex("T", "physical", false, false, "CC", "CA", "CB"),
	}, map[string][]string{"physical": {"F:referencing"}})
	swap := mutationTestAnalyzer(t, fmt.Sprintf(tmpl, "B,A,C", "CB,CA,CC")).PredictBackingIndexes()
	if len(swap.Unresolved)+len(swap.Indexes) != 0 {
		t.Fatalf("swap: %+v", swap)
	}
}

func TestCyclicPKRiskScope(t *testing.T) {
	const schema = `CREATE TABLE P(A INT64 NOT NULL,B INT64 NOT NULL,C INT64 NOT NULL) PRIMARY KEY(A,B,C);
CREATE TABLE T(X INT64 NOT NULL,Y INT64 NOT NULL,Z INT64 NOT NULL,
 FOREIGN KEY(X,Y,Z) REFERENCES P(B,C,A)) PRIMARY KEY(Y,Z,X);`
	a := mutationTestAnalyzer(t, schema)
	// This snapshot describes a catalog with no secondary indexes. Counts
	// remain conditional on success for both sources of schema data.
	observed, err := a.WithObservedIndexes(a.SchemaSHA256(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		analyzer *Analyzer
		target   string
		risk     bool
		upper    int64
	}{
		{a, "t (X,Y,Z)", true, 4},
		{a, "P (A,B,C)", false, 3},
		{observed, "T (X,Y,Z)", false, 3},
	} {
		sql := "INSERT INTO " + tc.target + " VALUES(2,3,1)"
		r, err := tc.analyzer.AnalyzeDML([]string{sql}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if got := r.Bounds.Results[0].Reasons; slices.Contains(got, "cyclic_pk_permutation") != tc.risk {
			t.Errorf("%s: reasons %v, want risk %t", sql, got, tc.risk)
		}
		assertMutationInterval(t, r.Bounds.Count, 3, mutationTestInt(tc.upper))
	}
}

func TestCyclicPKAllowanceReasons(t *testing.T) {
	const schema = `CREATE TABLE P(A INT64 NOT NULL,B INT64 NOT NULL,C INT64 NOT NULL) PRIMARY KEY(A,B,C);
CREATE TABLE TopLevel(Y INT64 NOT NULL) PRIMARY KEY(Y);
CREATE TABLE T(X INT64 NOT NULL,Y INT64 NOT NULL,Z INT64 NOT NULL,Id INT64 NOT NULL,
 FOREIGN KEY(X,Y,Z) REFERENCES P(B,C,A)) PRIMARY KEY(Y,Z,X), INTERLEAVE IN PARENT TopLevel ON DELETE CASCADE;`
	a := mutationTestAnalyzer(t, schema)
	observed, err := a.WithObservedIndexes(a.SchemaSHA256(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const reason = "cyclic_pk_permutation"
	check := func(target string, r Report, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		if !slices.Contains(r.Bounds.Results[0].Reasons, reason) {
			t.Errorf("%s: no cycle allowance reason in %v", target, r.Bounds.Results[0].Reasons)
		}
	}
	for _, sql := range []string{
		"INSERT OR UPDATE INTO T(X,Y,Z,Id) VALUES(2,3,1,42)",
		"UPDATE T SET Id=41 WHERE X=2 AND Y=3 AND Z=1",
		"DELETE FROM T WHERE X=2 AND Y=3 AND Z=1",
		"DELETE FROM TopLevel WHERE Y=3",
	} {
		r, err := a.AnalyzeDML([]string{sql}, Options{})
		check(sql, r, err)
	}
	// If the old row is absent, the refined estimate of this DML
	// update is zero and no cycle allowance applies.
	for _, exists := range []bool{false, true} {
		r, err := a.AnalyzeDML([]string{"UPDATE T SET Id=41 WHERE X=2 AND Y=3 AND Z=1"},
			Options{Facts: []RowFacts{{Exists: &exists}}})
		check("update with existence assertion", r, err)
		if r.OldRows == nil || slices.Contains(r.OldRows.Results[0].Reasons, reason) != exists {
			t.Errorf("exists=%t: unexpected row image result %+v", exists, r.OldRows)
		}
	}
	for _, kind := range []string{"insert", "insertOrUpdate", "update", "replace", "delete"} {
		data := []byte(`[{"` + kind + `":{"table":"T","columns":["X","Y","Z","Id"],"values":[["2","3","1","42"]]}}]`)
		if kind == "delete" {
			data = []byte(`[{"delete":{"table":"T","keySet":{"keys":[["3","1","2"]]}}}]`)
		}
		r, err := a.AnalyzeMutationsJSON(data, Options{})
		check(kind, r, err)
		physical, err := observed.AnalyzeMutationsJSON(data, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(physical.Bounds.Results[0].Reasons, reason) || r.Bounds.Count.Upper == nil || physical.Bounds.Count.Upper == nil || *r.Bounds.Count.Upper <= *physical.Bounds.Count.Upper {
			t.Errorf("%s: expected extra allowance only for DDL, got %+v and %+v", kind, r.Bounds, physical.Bounds)
		}
	}
}

// Each pair is (positions in the parent key, observed child index order).
// Use letters for ordinals so the same 24 observations apply to all three
// parent layouts. The two PK variants coincide on ten of the 24 permutations.
// https://github.com/apstndb/spanalyzer-research/blob/a4efb09cf663a34f1b119338750625787800ace2/knowledge/research/runtime-verification/fk-key-permutations-20261221.md
func TestPredictBackingIndexesFourColumnMatrix(t *testing.T) {
	const ddlText = `CREATE TABLE P(A INT64 NOT NULL,B INT64 NOT NULL,C INT64 NOT NULL,D INT64 NOT NULL) PRIMARY KEY(%s);
CREATE TABLE T(CA INT64 NOT NULL,CB INT64 NOT NULL,CC INT64 NOT NULL,CD INT64 NOT NULL,Id INT64 NOT NULL,
 FOREIGN KEY(CA,CB,CC,CD) REFERENCES P(%s)) PRIMARY KEY(%s);`
	childColumns := func(order string) []string {
		cols := strings.Split(order, "")
		for i := range cols {
			cols[i] = "C" + cols[i]
		}
		return cols
	}
	layouts := []struct{ positions, index string }{
		{"ABCD", "ABCD"}, {"ABDC", "ABDC"}, {"ACBD", "ACBD"}, {"ACDB", "ADBC"},
		{"ADBC", "ACDB"}, {"ADCB", "ADCB"}, {"BACD", "BACD"}, {"BADC", "BADC"},
		{"BCAD", "CABD"}, {"BCDA", "DABC"}, {"BDAC", "CADB"}, {"BDCA", "DACB"},
		{"CABD", "BCAD"}, {"CADB", "BDAC"}, {"CBAD", "CBAD"}, {"CBDA", "DBAC"},
		{"CDAB", "CDAB"}, {"CDBA", "DCAB"}, {"DABC", "BCDA"}, {"DACB", "BDCA"},
		{"DBAC", "CBDA"}, {"DBCA", "DBCA"}, {"DCAB", "CDBA"}, {"DCBA", "DCBA"},
	}
	for _, parent := range []string{"A,B,C", "A,B,C,D", "D,A,B,C"} {
		physical := strings.Split(parent, ",")
		var base []PredictedBackingIndex
		if len(physical) == 3 {
			physical = append(physical, "D")
			base = []PredictedBackingIndex{{Table: "P", Keys: physical, Unique: true,
				Sources: []ForeignKeyRef{fkRef("T", 0, "referenced", "")}}}
		}
		for _, order := range layouts {
			var refs []string
			for _, p := range order.positions {
				refs = append(refs, physical[p-'A'])
			}
			index := PredictedBackingIndex{Table: "T", Keys: childColumns(order.index),
				Sources: []ForeignKeyRef{fkRef("T", 0, "referencing", "")}}
			surrogate := index
			surrogate.Implicit = []string{"Id"}
			var inverse *PredictedBackingIndex
			if order.positions != order.index {
				inverse = &index
			}
			for _, child := range []struct {
				pk    string
				extra *PredictedBackingIndex
			}{
				{strings.Join(childColumns(order.positions), ","), nil},
				{strings.Join(index.Keys, ","), inverse},
				{"Id", &surrogate},
			} {
				ddl := fmt.Sprintf(ddlText, parent, strings.Join(refs, ","), child.pk)
				got := mutationTestAnalyzer(t, ddl).PredictBackingIndexes()
				want := append([]PredictedBackingIndex{}, base...)
				if child.extra != nil {
					want = append(want, *child.extra)
				}
				if len(got.Unresolved) != 0 || !reflect.DeepEqual(got.Indexes, want) {
					t.Fatalf("P(%s) references %v child PK(%s): got %+v, want %+v", parent, refs, child.pk, got, want)
				}
			}
		}
	}
}

// Reordering the declared pairs keeps the logical relation. The built index
// pair must follow it, even though the pair order decides whether a child
// primary key can take the place of the referencing index.
func TestPredictBackingIndexesPairedReorder(t *testing.T) {
	const ddlText = `CREATE TABLE P(A INT64 NOT NULL,B INT64 NOT NULL,C INT64 NOT NULL,D INT64 NOT NULL,Id INT64 NOT NULL) PRIMARY KEY(Id);
CREATE TABLE T(CA INT64 NOT NULL,CB INT64 NOT NULL,CC INT64 NOT NULL,CD INT64 NOT NULL,Id INT64 NOT NULL,
 FOREIGN KEY(%s) REFERENCES P(%s)) PRIMARY KEY(%s);`
	relation := map[string]string{"CA": "B", "CB": "C", "CC": "D", "CD": "A"}
	for _, tc := range []struct {
		columns, references string
		cycleKeyCovers      bool // for child PRIMARY KEY(CB,CC,CD,CA)
	}{
		{"CA,CB,CC,CD", "B,C,D,A", true},
		{"CD,CA,CB,CC", "A,B,C,D", false},
	} {
		for _, childPK := range []string{"Id", "CB,CC,CD,CA"} {
			got := mutationTestAnalyzer(t, fmt.Sprintf(ddlText, tc.columns, tc.references, childPK)).PredictBackingIndexes()
			want := 2
			if childPK != "Id" && tc.cycleKeyCovers {
				want = 1
			}
			if len(got.Unresolved) != 0 || len(got.Indexes) != want {
				t.Fatalf("FK(%s) child PK(%s): %+v", tc.columns, childPK, got)
			}
			if want == 1 {
				continue
			}
			parent, child := got.Indexes[0], got.Indexes[1]
			if parent.Table != "P" || child.Table != "T" || len(parent.Keys) != 4 || len(child.Keys) != 4 {
				t.Fatalf("FK(%s): %+v", tc.columns, got)
			}
			for i, column := range child.Keys {
				if relation[column] != parent.Keys[i] {
					t.Errorf("FK(%s) child PK(%s): %v does not correspond to %v", tc.columns, childPK, child.Keys, parent.Keys)
					break
				}
			}
		}
	}
}

func TestPredictBackingIndexesChildDeclarationOrder(t *testing.T) {
	const schema = `CREATE TABLE P(A INT64 NOT NULL,B INT64 NOT NULL,C INT64 NOT NULL) PRIMARY KEY(A,B,C);
CREATE TABLE T(Id INT64 NOT NULL,X INT64 NOT NULL,Y INT64 NOT NULL,Z INT64 NOT NULL,
 FOREIGN KEY(z,x,y) REFERENCES P(b,c,a)) PRIMARY KEY(%s);`
	// The order of the child FK list (Z,X,Y), not the table declaration,
	// supplies the slots. A trailing PK column does not affect coverage.
	for _, tc := range []struct {
		pk   string
		want []PredictedBackingIndex
	}{
		{"X,Y,Z,Id", []PredictedBackingIndex{}},
		{"Y,Z,X,Id", []PredictedBackingIndex{{Table: "T", Keys: []string{"Y", "Z", "X"}, Implicit: []string{"Id"},
			Sources: []ForeignKeyRef{fkRef("T", 0, "referencing", "")}}}},
		{"X,Id,Y,Z", []PredictedBackingIndex{{Table: "T", Keys: []string{"Y", "Z", "X"}, Implicit: []string{"Id"},
			Sources: []ForeignKeyRef{fkRef("T", 0, "referencing", "")}}}},
	} {
		got := mutationTestAnalyzer(t, fmt.Sprintf(schema, tc.pk)).PredictBackingIndexes()
		if len(got.Unresolved) != 0 || !reflect.DeepEqual(got.Indexes, tc.want) {
			t.Errorf("PK %s: %+v", tc.pk, got)
		}
	}
}

// On fresh Omni tables, a user index in the physical key order did not
// reproduce the effect of reordering the same FK pairs (2026.r4-lts.3).
func TestPredictBackingIndexesPairOrder(t *testing.T) {
	const tables = `CREATE TABLE P(A INT64 NOT NULL,B INT64 NOT NULL,C INT64 NOT NULL) PRIMARY KEY(A,B,C);
CREATE TABLE T(CA INT64 NOT NULL,CB INT64 NOT NULL,CC INT64 NOT NULL,Id INT64 NOT NULL) PRIMARY KEY(CB,CC,CA);`
	const cycle = "ALTER TABLE T ADD CONSTRAINT F FOREIGN KEY(CA,CB,CC) REFERENCES P(B,C,A);"
	const ordered = "ALTER TABLE T ADD CONSTRAINT F FOREIGN KEY(CC,CA,CB) REFERENCES P(A,B,C);"
	const index = "CREATE INDEX IX ON T(CC,CA,CB);"
	for _, tc := range []struct {
		ddl      string
		declared int
		risk     bool
	}{
		{cycle, 0, true},
		{index + cycle, 1, true},
		{cycle + index, 1, true},
		{ordered, 0, false},
	} {
		a := mutationTestAnalyzer(t, tables+tc.ddl)
		report, err := a.AnalyzeDML([]string{"INSERT INTO T(CA,CB,CC,Id) VALUES(2,3,1,100)"}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		got := report.BackingIndexPrediction
		want := []PredictedBackingIndex{}
		if !tc.risk {
			want = append(want, PredictedBackingIndex{Table: "T", Keys: []string{"CC", "CA", "CB"}, Constraints: []string{"F:referencing"},
				Sources: []ForeignKeyRef{fkRef("T", 0, "referencing", "F")}})
		}
		if got == nil || len(got.Unresolved) != 0 || !reflect.DeepEqual(got.Indexes, want) {
			t.Errorf("%s: forecast %+v, want %+v", tc.ddl, got, want)
		}
		if len(report.Indexes) != tc.declared {
			t.Errorf("%s: declared indexes %+v", tc.ddl, report.Indexes)
		}
		if reasons := report.Bounds.Results[0].Reasons; slices.Contains(reasons, "cyclic_pk_permutation") != tc.risk {
			t.Errorf("%s: reasons %v, want risk %t", tc.ddl, reasons, tc.risk)
		}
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
				NullFiltered: true, Constraints: []string{"F:referencing"}, Sources: []ForeignKeyRef{fkRef(tc.table, 0, "referencing", "F")},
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

func TestForeignKeyRefsInFinalCatalog(t *testing.T) {
	const ddlText = `CREATE TABLE P(Id INT64, V INT64) PRIMARY KEY(Id);
CREATE TABLE Q(Id INT64, V INT64) PRIMARY KEY(Id);
CREATE TABLE R(Id INT64) PRIMARY KEY(Id);
CREATE TABLE C(Id INT64, X INT64, Y INT64,
  CONSTRAINT Removed FOREIGN KEY(Y) REFERENCES R(Id),
  FOREIGN KEY(X) REFERENCES P(V),
  CONSTRAINT Middle FOREIGN KEY(X) REFERENCES R(Id),
  FOREIGN KEY(X) REFERENCES Q(V)) PRIMARY KEY(Id);
ALTER TABLE C DROP CONSTRAINT Removed;
ALTER TABLE C RENAME TO Child;`
	a := mutationTestAnalyzer(t, ddlText)
	p := a.PredictBackingIndexes()
	want := map[string][]ForeignKeyRef{
		"P":     {fkRef("Child", 0, "referenced", "")},
		"Q":     {fkRef("Child", 2, "referenced", "")},
		"Child": {fkRef("Child", 0, "referencing", ""), fkRef("Child", 1, "referencing", "Middle"), fkRef("Child", 2, "referencing", "")},
	}
	if len(p.Indexes) != len(want) || len(p.Unresolved) != 0 {
		t.Fatalf("unexpected prediction %+v", p)
	}
	for _, idx := range p.Indexes {
		if !slices.Equal(idx.Sources, want[idx.Table]) {
			t.Errorf("unexpected sources for %s: %+v", idx.Table, idx.Sources)
		}
		if idx.Table == "Child" && !slices.Equal(idx.Constraints, []string{"Middle:referencing"}) {
			t.Errorf("unexpected selectors %+v", idx)
		}
	}
	data, err := json.Marshal(p)
	if err != nil || !strings.Contains(string(data), `"declaring_table":"Child","foreign_key_index":0`) || strings.Contains(string(data), "unnamed") {
		t.Fatalf("missing position or invented name: %s %v", data, err)
	}
	p.Indexes[1].Sources[1].Constraint = "overwritten"
	if !slices.Equal(a.PredictBackingIndexes().Indexes[1].Sources, want["Child"]) {
		t.Fatal("shared sources alias analyzer state")
	}
}

func TestUnresolvedForeignKeyRefs(t *testing.T) {
	const ddlText = `CREATE TABLE T(Id INT64 NOT NULL, A INT64, B INT64, C INT64,
 FOREIGN KEY(A) REFERENCES T(Id),
 FOREIGN KEY(B) REFERENCES T(Id),
 FOREIGN KEY(C) REFERENCES T(Id)) PRIMARY KEY(Id DESC);`
	a := mutationTestAnalyzer(t, ddlText)
	got := a.PredictBackingIndexes()
	if len(got.Unresolved) != 6 || len(got.Indexes) != 0 {
		t.Fatalf("unexpected prediction %+v", got)
	}
	for i, u := range got.Unresolved {
		side := []string{"referenced", "referencing"}[i%2]
		if u.Source != fkRef("T", i/2, side, "") || u.Side != side || u.Reason != "descending_primary_key" {
			t.Errorf("entry %d: %+v", i, u)
		}
	}
	got.Unresolved[0].Reason = "changed"
	if a.PredictBackingIndexes().Unresolved[0].Reason == "changed" {
		t.Fatal("unresolved reasons alias analyzer state")
	}
}

func TestSharedReferencedSourcesAcrossTables(t *testing.T) {
	const ddlText = `CREATE TABLE P(Id INT64, V INT64) PRIMARY KEY(Id);
CREATE TABLE Z(Id INT64, X INT64, FOREIGN KEY(X) REFERENCES P(V)) PRIMARY KEY(Id);
CREATE TABLE A(Id INT64, X INT64, CONSTRAINT F FOREIGN KEY(X) REFERENCES P(V) NOT ENFORCED) PRIMARY KEY(Id);`
	p := mutationTestAnalyzer(t, ddlText).PredictBackingIndexes()
	want := []ForeignKeyRef{fkRef("A", 0, "referenced", "F"), fkRef("Z", 0, "referenced", "")}
	if len(p.Indexes) != 2 || !slices.Equal(p.Indexes[0].Sources, want) || !slices.Equal(p.Indexes[0].Constraints, []string{"F:referenced"}) {
		t.Fatalf("unexpected sources %+v", p)
	}
}

func TestForeignKeyRefsInMutationReport(t *testing.T) {
	const schema = `CREATE TABLE ParentT(Id INT64 NOT NULL) PRIMARY KEY(Id);
CREATE TABLE ChildT(Id INT64 NOT NULL, X INT64, Y INT64,
 FOREIGN KEY(X) REFERENCES ParentT(Id),
 FOREIGN KEY(Y) REFERENCES ParentT(Id)) PRIMARY KEY(Id DESC);`
	a := mutationTestAnalyzer(t, schema)
	report, err := a.AnalyzeDML([]string{"INSERT INTO ChildT(Id,X,Y) VALUES(1,2,3)"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	prediction := report.BackingIndexPrediction
	if prediction == nil || len(prediction.Unresolved) != 2 {
		t.Fatalf("missing unresolved sides: %+v", prediction)
	}
	for i, u := range prediction.Unresolved {
		if u.Source != fkRef("ChildT", i, "referencing", "") {
			t.Errorf("entry %d: %+v", i, u)
		}
	}
}
