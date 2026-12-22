package mutationcount

import (
	"fmt"
	"strings"
	"testing"
)

const omittedKeyTable = "CREATE TABLE T(K INT64, Id INT64 NOT NULL, V INT64 NOT NULL) PRIMARY KEY(K, Id);"

func TestMutationOmittedNullableKey(t *testing.T) {
	a := mutationTestAnalyzer(t, omittedKeyTable)
	for _, kind := range []string{"insert", "replace", "insertOrUpdate", "update"} {
		t.Run(kind, func(t *testing.T) {
			for _, tc := range []struct {
				columns []string
				row     string
				want    int64
			}{
				{[]string{"Id", "V"}, `["17","29"]`, 2},
				{[]string{"id", "v", "k"}, `["17","29",null]`, 3},
			} {
				payload := fmt.Sprintf(`[{"%s":{"table":"T","columns":["%s"],"values":[%s]}}]`, kind, strings.Join(tc.columns, `","`), tc.row)
				r, err := a.AnalyzeMutationsJSON([]byte(payload), Options{})
				if err != nil {
					t.Fatal(err)
				}
				assertMutationInterval(t, r.Effective, tc.want, mutationTestInt(tc.want))
				operation := kind
				if kind == "insertOrUpdate" {
					operation = "insert_or_update"
				}
				r, err = a.AnalyzeWriteShape(WriteShape{Table: "T", Operation: operation, Columns: tc.columns}, Options{})
				if err != nil {
					t.Fatal(err)
				}
				assertMutationInterval(t, r.Effective, tc.want, mutationTestInt(tc.want))
			}
		})
	}
	_, err := a.AnalyzeMutationsJSON([]byte(`[{"insert":{"table":"T","columns":["V"],"values":[["29"]]}}]`), Options{})
	if err == nil || !strings.Contains(err.Error(), `missing primary key "Id"`) {
		t.Fatalf("missing required key: %v", err)
	}
}

func TestMutationOmittedKeyDML(t *testing.T) {
	a := mutationTestAnalyzer(t, omittedKeyTable)
	for _, tc := range []struct {
		sql  string
		want int64
	}{
		{"INSERT INTO T(Id,V) VALUES(17,29)", 2},
		{"INSERT OR UPDATE INTO T(Id,V) VALUES(17,29)", 2},
		{"INSERT INTO T(K,Id,V) VALUES(NULL,17,29)", 3},
		{"UPDATE T SET V=29 WHERE Id=17", 3},
	} {
		r, err := a.AnalyzeDML([]string{tc.sql}, Options{Facts: []RowFacts{{Rows: mutationTestInt(1)}}})
		if err != nil {
			t.Fatal(err)
		}
		assertMutationInterval(t, r.Effective, tc.want, mutationTestInt(tc.want))
	}
}

func TestMutationOmittedKeyIndexes(t *testing.T) {
	for _, tc := range []struct {
		index string
		want  int64
	}{
		{"CREATE INDEX ByV ON T(V);", 3},
		{"CREATE NULL_FILTERED INDEX ByK ON T(K,V);", 2},
	} {
		a := mutationTestAnalyzer(t, omittedKeyTable+tc.index)
		r, err := a.AnalyzeMutationsJSON([]byte(`[{"insert":{"table":"T","columns":["Id","V"],"values":[["17","29"]]}}]`), Options{})
		if err != nil {
			t.Fatal(err)
		}
		assertMutationInterval(t, r.Effective, tc.want, mutationTestInt(tc.want))
	}
}

func TestMutationAutomaticPrimaryKey(t *testing.T) {
	for _, clause := range []string{"NOT NULL DEFAULT (42)", "AS (MOD(Id,4)) STORED"} {
		a := mutationTestAnalyzer(t, strings.Replace(omittedKeyTable, "K INT64,", "K INT64 "+clause+",", 1))
		for _, calibration := range []string{"", "omni-2026.r4-lts.2"} {
			options := Options{Calibration: calibration, Facts: []RowFacts{{Exists: mutationTestBool(false)}}}
			r, err := a.AnalyzeMutationsJSON([]byte(`[{"insert":{"table":"T","columns":["Id","V"],"values":[["17","29"]]}}]`), options)
			if err != nil {
				t.Fatal(err)
			}
			if r.Effective.Lower != 2 || r.Effective.Upper == nil || *r.Effective.Upper <= 2 {
				t.Fatalf("%s with %q: expected a bounded interval from 2, got %+v", clause, calibration, r.Effective)
			}
			r, err = a.AnalyzeDML([]string{"INSERT INTO T(Id,V) VALUES(17,29)"}, options)
			if err != nil {
				t.Fatal(err)
			}
			if r.Effective.Lower != 3 || r.Effective.Upper == nil || *r.Effective.Upper < 3 {
				t.Fatalf("%s with %q: got %+v", clause, calibration, r.Effective)
			}
		}
	}
}

func TestMutationComputedKeyAsUpdateSelector(t *testing.T) {
	a := mutationTestAnalyzer(t, strings.Replace(omittedKeyTable, "K INT64,", "K INT64 AS (MOD(Id,4)) STORED,", 1))
	for _, kind := range []string{"insert", "replace", "insertOrUpdate", "update"} {
		payload := fmt.Sprintf(`[{"%s":{"table":"T","columns":["K","Id","V"],"values":[["1","17","29"]]}}]`, kind)
		r, err := a.AnalyzeMutationsJSON([]byte(payload), Options{})
		if kind != "update" {
			if err == nil {
				t.Errorf("%s accepted a generated column", kind)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		assertMutationInterval(t, r.Effective, 3, mutationTestInt(3))
	}
	for _, channel := range []string{"mutation", "dml"} {
		r, err := a.AnalyzeWriteShape(WriteShape{Table: "T", Columns: []string{"K", "Id", "V"}, Operation: "update", Channel: channel}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		assertMutationInterval(t, r.Effective, 3, mutationTestInt(3))
	}
	if _, err := a.AnalyzeDML([]string{"UPDATE T SET K=2 WHERE Id=17"}, Options{}); err == nil {
		t.Fatal("accepted a generated assignment")
	}
}

func TestMutationOmittedKeySharesRowWithExplicitNull(t *testing.T) {
	a := mutationTestAnalyzer(t, omittedKeyTable+"CREATE INDEX ByV ON T(V);")
	r, err := a.AnalyzeMutationsJSON([]byte(`[
      {"update":{"table":"T","columns":["Id","V"],"values":[["17","5"]]}},
      {"update":{"table":"T","columns":["K","Id","V"],"values":[[null,"17","29"]]}}
    ]`), Options{Facts: []RowFacts{{Old: map[string]any{"V": "1"}}, {Old: map[string]any{"V": "5"}}}})
	if err != nil {
		t.Fatal(err)
	}
	// Both base writes count, but the single index entry changes once.
	assertMutationInterval(t, r.Effective, 7, mutationTestInt(7))
}

func TestMutationUpdateCannotOmitDefaultedKey(t *testing.T) {
	for _, ddl := range []string{"INT64 DEFAULT (42)", "INT64 NOT NULL DEFAULT (42)"} {
		a := mutationTestAnalyzer(t, strings.Replace(omittedKeyTable, "K INT64,", "K "+ddl+",", 1))
		_, err := a.AnalyzeMutationsJSON([]byte(`[{"update":{"table":"T","columns":["Id","V"],"values":[["17","29"]]}}]`), Options{})
		if err == nil || !strings.Contains(err.Error(), `missing primary key "K"`) {
			t.Errorf("%s: got %v", ddl, err)
		}
	}
}

func TestMutationShapeListedKeyIsUnknownUntilBound(t *testing.T) {
	a := mutationTestAnalyzer(t, omittedKeyTable+"CREATE NULL_FILTERED INDEX ByK ON T(K,V);")
	for _, tc := range []struct {
		name   string
		key    bool
		values map[string]any
		lo, hi int64
	}{
		{"omitted", false, map[string]any{"V": "29"}, 2, 2},
		{"unknown", true, map[string]any{"V": "29"}, 3, 4},
		{"null", true, map[string]any{"V": "29", "K": nil}, 3, 3},
		{"non-null", true, map[string]any{"V": "29", "K": "1"}, 4, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shape := WriteShape{Table: "T", Operation: "insert", Columns: []string{"Id", "V"}, Values: tc.values}
			if tc.key {
				shape.Columns = append(shape.Columns, "K")
			}
			r, err := a.AnalyzeWriteShape(shape, Options{})
			if err != nil {
				t.Fatal(err)
			}
			assertMutationInterval(t, r.Effective, tc.lo, mutationTestInt(tc.hi))
		})
	}
}

func TestMutationOmittedIdentityKey(t *testing.T) {
	for _, tc := range []struct {
		name, ddl string
	}{
		{"explicit", "CREATE TABLE T(K INT64 NOT NULL GENERATED BY DEFAULT AS IDENTITY (BIT_REVERSED_POSITIVE), V INT64 NOT NULL) PRIMARY KEY(K)"},
		{"implicit", "CREATE TABLE T(V INT64 NOT NULL)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := mutationTestAnalyzer(t, tc.ddl)
			for _, kind := range []string{"insert", "replace", "insertOrUpdate", "update"} {
				raw := fmt.Sprintf(`[{"%s":{"table":"T","columns":["V"],"values":[["29"]]}}]`, kind)
				r, err := a.AnalyzeMutationsJSON([]byte(raw), Options{})
				if kind == "update" {
					if err == nil || !strings.Contains(err.Error(), "missing primary key") {
						t.Errorf("update without a selector: %v", err)
					}
					continue
				}
				if err != nil {
					t.Errorf("%s: %v", kind, err)
					continue
				}
				assertMutationInterval(t, r.Effective, 1, nil)
			}
			shape, err := a.AnalyzeWriteShape(WriteShape{Table: "T", Operation: "insert", Columns: []string{"V"}}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			assertMutationInterval(t, shape.Effective, 1, nil)
			for _, stmt := range []string{"INSERT INTO T(V) VALUES(29)", "INSERT OR UPDATE INTO T(V) VALUES(29)"} {
				r, err := a.AnalyzeDML([]string{stmt}, Options{})
				if err != nil {
					t.Fatal(err)
				}
				assertMutationInterval(t, r.Effective, 2, nil)
			}
		})
	}
}

func TestMutationIdentityDoesNotSupplyOtherColumns(t *testing.T) {
	a := mutationTestAnalyzer(t, "CREATE TABLE T(K INT64 NOT NULL, I INT64 NOT NULL GENERATED BY DEFAULT AS IDENTITY (BIT_REVERSED_POSITIVE), V INT64 NOT NULL) PRIMARY KEY(K)")
	for _, tc := range []struct{ column, want string }{
		{"V", `missing primary key "K"`},
		{"K", `missing NOT NULL column "V"`},
	} {
		raw := fmt.Sprintf(`[{"insert":{"table":"T","columns":["%s"],"values":[["29"]]}}]`, tc.column)
		if _, err := a.AnalyzeMutationsJSON([]byte(raw), Options{}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("only %s supplied: got %v, want %s", tc.column, err, tc.want)
		}
	}
}

func TestMutationNullableKeyVisibilityAndDefaultKeyword(t *testing.T) {
	for _, visibility := range []string{"", " HIDDEN"} {
		ddl := strings.Replace(omittedKeyTable, "K INT64,", "K INT64"+visibility+",", 1)
		a := mutationTestAnalyzer(t, ddl+"CREATE NULL_FILTERED INDEX ByK ON T(K,V);")
		for _, kind := range []string{"insert", "update"} {
			t.Run(kind+visibility, func(t *testing.T) {
				raw := fmt.Sprintf(`[{"%s":{"table":"T","columns":["Id","V"],"values":[["17","29"]]}}]`, kind)
				opts := Options{Facts: []RowFacts{{Exists: mutationTestBool(kind == "update")}}}
				r, err := a.AnalyzeMutationsJSON([]byte(raw), opts)
				if err != nil {
					t.Fatal(err)
				}
				assertMutationInterval(t, r.Effective, 2, mutationTestInt(2))
				r, err = a.AnalyzeWriteShape(WriteShape{Table: "T", Operation: kind, Columns: []string{"Id", "V"}}, opts)
				if err != nil {
					t.Fatal(err)
				}
				assertMutationInterval(t, r.Effective, 2, mutationTestInt(2))
			})
		}
		for _, verb := range []string{"INSERT", "INSERT OR UPDATE"} {
			for _, tc := range []struct {
				input string
				want  int64
			}{
				{"(Id,V) VALUES(17,29)", 2},
				{"(K,Id,V) VALUES(NULL,17,29)", 3},
				{"(K,Id,V) VALUES(DEFAULT,17,29)", 3},
			} {
				t.Run(verb+visibility+tc.input, func(t *testing.T) {
					opts := Options{Facts: []RowFacts{{Exists: mutationTestBool(false)}}}
					r, err := a.AnalyzeDML([]string{verb + " INTO T" + tc.input}, opts)
					if err != nil {
						t.Fatal(err)
					}
					assertMutationInterval(t, r.Effective, tc.want, mutationTestInt(tc.want))
				})
			}
		}
	}
}
