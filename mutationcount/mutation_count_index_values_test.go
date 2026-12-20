package mutationcount

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"
)

// Omni-only controls keep the non-unique UPDATE rule scoped. Both DML and
// the wire API see identical old images in the single-write comparison.
func TestMutationCountUniqueStoredChanges(t *testing.T) {
	for _, tc := range []struct {
		name, set string
		old       map[string]any
		lo, hi    int64
	}{
		{"one changed", "K='k',V='y',W='w'", map[string]any{"K": "k", "V": "x", "W": "w"}, 7, 7},
		{"two changed", "K='k',V='y',W='z'", map[string]any{"K": "k", "V": "x", "W": "w"}, 8, 8},
		{"key moved", "K='b',V='y'", map[string]any{"K": "k"}, 9, 9},
		{"no key", "V='x',W='w'", map[string]any{"V": "x", "W": "w"}, 7, 7},
		{"partial old", "K='k',V='y',W='w'", map[string]any{"K": "k", "V": "x"}, 7, 8},
		{"unknown key", "K='k',V='y'", map[string]any{"V": "x"}, 6, 9},
		{"unchanged or unknown", "K='k',V='y'", map[string]any{"K": "k"}, 4, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := mutationTestAnalyzer(t, `CREATE TABLE T(P INT64 NOT NULL, Id INT64 NOT NULL, K STRING(4), J STRING(4), V STRING(4), W STRING(4), X STRING(4)) PRIMARY KEY(P,Id);
CREATE UNIQUE INDEX I ON T(K,J) STORING(V,W,X);`)
			r, err := a.AnalyzeDML([]string{"UPDATE T SET " + tc.set + " WHERE P=1 AND Id=2"},
				Options{Facts: []RowFacts{{Rows: mutationTestInt(1), Exists: mutationTestBool(true), Old: tc.old}}})
			if err != nil {
				t.Fatal(err)
			}
			assertMutationInterval(t, r.Effective, tc.lo, mutationTestInt(tc.hi))
		})
	}
}

func TestMutationCountReplaceExistingEntry(t *testing.T) {
	a := mutationTestAnalyzer(t, `CREATE TABLE T(P INT64 NOT NULL, Id INT64 NOT NULL, K STRING(4), V STRING(4), W STRING(4)) PRIMARY KEY(P,Id);
CREATE NULL_FILTERED INDEX I ON T(K) STORING(V,W);`)
	for _, tc := range []struct {
		name, verb  string
		old, newKey any
		want        int64
	}{
		{"replace existing", "replace", "k", "k", 9},
		{"upsert existing", "insertOrUpdate", "k", "k", 5},
		{"outside index", "replace", nil, nil, 5},
		{"removed", "replace", "k", nil, 6},
		{"inserted", "replace", nil, "k", 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, err := json.Marshal(tc.newKey)
			if err != nil {
				t.Fatal(err)
			}
			payload := fmt.Appendf(nil, `[{"%s":{"table":"T","columns":["P","Id","K","V","W"],"values":[["1","2",%s,"v","w"]]}}]`, tc.verb, key)
			r, err := a.AnalyzeMutationsJSON(payload, Options{Facts: []RowFacts{{Exists: mutationTestBool(true), Old: map[string]any{"K": tc.old, "V": "v", "W": "w"}}}})
			if err != nil {
				t.Fatal(err)
			}
			assertMutationInterval(t, r.Effective, tc.want, mutationTestInt(tc.want))
		})
	}
}

func TestMutationCountTypedStoredComparisons(t *testing.T) {
	negZero := math.Copysign(0, -1)
	for _, tc := range []struct {
		name, typ string
		old, next any
		lo, hi    int64
	}{
		{"rounded", "FLOAT32", 1.00000001, 1.00000002, 4, 4},
		{"distinct", "FLOAT64", 1.00000001, 1.00000002, 8, 8},
		{"zero", "FLOAT64", 0.0, negZero, 4, 4},
		{"nan", "FLOAT32", "NaN", "NaN", 8, 8},
		{"text", "STRING(4)", "NaN", "NaN", 4, 4},
		{"array nan", "ARRAY<FLOAT32>", []any{"NaN"}, []any{"NaN"}, 4, 4},
		{"array zero", "ARRAY<FLOAT64>", []any{0.0}, []any{negZero}, 8, 8},
		{"empty array and null", "ARRAY<INT64>", []any{}, nil, 8, 8},
		{"array null element", "ARRAY<INT64>", []any{nil}, []any{nil}, 4, 4},
		{"JSON spelling", "JSON", `{"x":1}`, `{ "x": 1 }`, 4, 8},
		{"JSON null", "JSON", nil, "null", 8, 8},
		{"known change after unknown", "ARRAY<JSON>", []any{`{"k":1}`, nil}, []any{`{"k":2}`, "null"}, 8, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := mutationTestAnalyzer(t, fmt.Sprintf(`CREATE TABLE T(P INT64 NOT NULL, Id INT64 NOT NULL, K STRING(4), V %s, W STRING(4)) PRIMARY KEY(P,Id);
CREATE INDEX I ON T(K) STORING(V,W);`, tc.typ))
			v, err := json.Marshal(tc.next)
			if err != nil {
				t.Fatal(err)
			}
			payload := fmt.Appendf(nil, `[{"update":{"table":"T","columns":["P","Id","K","V"],"values":[["1","2","a",%s]]}}]`, v)
			r, err := a.AnalyzeMutationsJSON(payload, Options{Facts: []RowFacts{{Exists: mutationTestBool(true), Old: map[string]any{"K": "a", "V": tc.old}}}})
			if err != nil {
				t.Fatal(err)
			}
			assertMutationInterval(t, r.Effective, tc.lo, mutationTestInt(tc.hi))
		})
	}
}

func TestMutationCountTemporalLiterals(t *testing.T) {
	for _, tc := range []struct {
		name, typ, old, literal string
		lo, hi                  int64
	}{
		{"SQL time", "TIMESTAMP", "2020-01-01T00:00:00Z", "2020-01-01 00:00:00+00", 4, 4},
		{"offset", "TIMESTAMP", "2020-01-01T00:00:00Z", "2019-12-31T20:00:00.000-04:00", 4, 4},
		{"later", "TIMESTAMP", "2020-01-01T00:00:00Z", "2020-01-01 00:00:00.000001+00", 7, 7},
		{"implicit zone", "TIMESTAMP", "2020-01-01T00:00:00Z", "2020-01-01 00:00:00", 4, 7},
		{"short date", "DATE", "2020-01-01", "2020-1-1", 4, 4},
		{"different date", "DATE", "2020-01-01", "2020-01-02", 7, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := mutationTestAnalyzer(t, fmt.Sprintf(`CREATE TABLE T(P INT64 NOT NULL, Id INT64 NOT NULL, K STRING(4), V %s) PRIMARY KEY(P,Id);
CREATE INDEX I ON T(K) STORING(V);`, tc.typ))
			r, err := a.AnalyzeDML([]string{"UPDATE T SET K='a',V='" + tc.literal + "' WHERE P=1 AND Id=0"},
				Options{Facts: []RowFacts{{Rows: mutationTestInt(1), Exists: mutationTestBool(true), Old: map[string]any{"K": "a", "V": tc.old}}}})
			if err != nil {
				t.Fatal(err)
			}
			assertMutationInterval(t, r.Effective, tc.lo, mutationTestInt(tc.hi))
		})
	}
}

func TestMutationCountUnknownIndexUniqueness(t *testing.T) {
	a := mutationTestAnalyzer(t, `CREATE TABLE T(P INT64 NOT NULL, Id INT64 NOT NULL, K STRING(4), V STRING(4)) PRIMARY KEY(P,Id);
CREATE INDEX I ON T(K) STORING(V);`)
	// A declaration without an unambiguous name cannot prove either cost.
	a.schema.DeclaredIndexUnique = nil
	r, err := a.AnalyzeDML([]string{"UPDATE T SET K='a',V='y' WHERE P=1 AND Id=0"},
		Options{Facts: []RowFacts{{Rows: mutationTestInt(1), Exists: mutationTestBool(true), Old: map[string]any{"K": "a", "V": "x"}}}})
	if err != nil {
		t.Fatal(err)
	}
	assertMutationInterval(t, r.Effective, 6, mutationTestInt(7))
}
