package mutationcount

import (
	"encoding/json"
	"fmt"
	"testing"
)

// These cases pair rows in the Q14 replay with the same mutation and old row.
// K is always supplied, even when it is NULL or identical to its previous value.
func TestMutationCountIndexEntryUpdates(t *testing.T) {
	for _, tc := range []struct {
		name, index string
		rewritten   int64
	}{
		{"Single", "INDEX J ON T(K) STORING(V)", 7},
		{"Double", "INDEX J ON T(K,J) STORING(V,W)", 8},
		{"Partial", "NULL_FILTERED INDEX J ON T(K,J) STORING(V,W)", 8},
		{"NoStore", "INDEX J ON T(K,J)", 4},
	} {
		a := mutationTestAnalyzer(t, `CREATE TABLE T(P INT64 NOT NULL,Id INT64 NOT NULL,K STRING(4),J STRING(4),V STRING(4),W STRING(4),X STRING(4)) PRIMARY KEY(P,Id);
CREATE `+tc.index+";")
		for _, k := range []any{"a", nil} {
			for _, v := range []string{"y", "x"} {
				id := 0
				if k == nil {
					id += 58
				}
				if v == "x" {
					id += 2
				}
				t.Run(fmt.Sprintf("%s-%d", tc.name, id), func(t *testing.T) {
					row, err := json.Marshal([]any{"1", fmt.Sprint(id), k, v})
					if err != nil {
						t.Fatal(err)
					}
					payload := []byte(`[{"update":{"table":"T","columns":["P","Id","K","V"],"values":[` + string(row) + `]}}]`)
					opts := Options{Facts: []RowFacts{{Exists: mutationTestBool(true), Old: map[string]any{"K": k, "J": "d", "V": "x", "W": "w", "X": "o"}}}}
					r, err := a.AnalyzeMutationsJSON(payload, opts)
					if err != nil {
						t.Fatal(err)
					}
					want := tc.rewritten
					if v == "x" || (tc.name == "Partial" && k == nil) {
						want = 4
					}
					assertMutationInterval(t, r.Effective, want, mutationTestInt(want))
					assertMutationInterval(t, r.OldRows.Results[0].IndexEffects[0].Count, want-4, mutationTestInt(want-4))
					if len(r.Disagreements) != 0 || r.Bounds.Count.Lower != 4 || r.Bounds.Count.Upper == nil || *r.Bounds.Count.Upper < want {
						t.Fatal(r)
					}
				})
			}
		}
	}
}

func TestMutationCountPartialStoredFacts(t *testing.T) {
	a := mutationTestAnalyzer(t, `CREATE TABLE T(P INT64 NOT NULL,Id INT64 NOT NULL,K STRING(4),J STRING(4),V STRING(4),W STRING(4)) PRIMARY KEY(P,Id);
CREATE INDEX ByK ON T(K,J) STORING(V,W);`)
	for _, tc := range []struct {
		name, set string
		old       map[string]any
		lo, hi    int64
	}{
		{"only stored unchanged", "V='x'", map[string]any{"V": "x"}, 5, 5},
		{"only stored nullable", "V=NULL,W=NULL", map[string]any{"V": nil, "W": nil}, 7, 7},
		{"untouched columns omitted", "K='a',V='x'", map[string]any{"K": "a", "V": "x"}, 4, 4},
		{"unknown old value", "K='a',V='x'", map[string]any{"K": "a", "J": "d"}, 4, 8},
		{"unknown old key", "K='a',V='x'", map[string]any{"V": "x"}, 4, 8},
		{"unknown new expression", "K='a',V=LOWER(V)", map[string]any{"K": "a", "J": "d", "V": "x"}, 4, 8},
		{"stored change decides", "K='a',V=NULL", map[string]any{"V": "x"}, 8, 8},
		{"key change decides", "K='b',V='x'", map[string]any{"K": "a"}, 8, 8},
		{"explicit null", "K='a',V=NULL", map[string]any{"K": "a", "V": nil}, 4, 4},
		{"last stored column decides", "K='a',V=NULL,W='y'", map[string]any{"W": "x"}, 9, 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := a.AnalyzeDML([]string{"UPDATE T SET " + tc.set + " WHERE P=1 AND Id=0"}, Options{Facts: []RowFacts{{Rows: mutationTestInt(1), Exists: mutationTestBool(true), Old: tc.old}}})
			if err != nil {
				t.Fatal(err)
			}
			assertMutationInterval(t, r.Effective, tc.lo, mutationTestInt(tc.hi))
		})
	}
}

func TestMutationCountBufferedEntryComparison(t *testing.T) {
	a := mutationTestAnalyzer(t, mutationTestDDL)
	changeKey := `{"update":{"table":"Events","columns":["Shard","Id","Active"],"values":[["1","2","a"]]}}`
	changeStored := `{"update":{"table":"Events","columns":["Shard","Id","Note"],"values":[["1","2","y"]]}}`
	restore := `{"update":{"table":"Events","columns":["Shard","Id","Note"],"values":[["1","2","x"]]}}`
	for _, tc := range []struct {
		name, writes string
		want         int64
	}{
		{"key first", changeKey + "," + changeStored, 9},
		{"stored first", changeStored + "," + changeKey, 9},
		{"key and restored stored", changeKey + "," + changeStored + "," + restore, 9},
		{"restored stored only", changeStored + "," + restore, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ops []json.RawMessage
			payload := []byte("[" + tc.writes + "]")
			if err := json.Unmarshal(payload, &ops); err != nil {
				t.Fatal(err)
			}
			facts := make([]RowFacts, len(ops))
			facts[0] = RowFacts{Exists: mutationTestBool(true), Old: map[string]any{"Active": "a", "Note": "x"}}
			r, err := a.AnalyzeMutationsJSON(payload, Options{Facts: facts})
			if err != nil {
				t.Fatal(err)
			}
			assertMutationInterval(t, r.Effective, tc.want, mutationTestInt(tc.want))
		})
	}
}
