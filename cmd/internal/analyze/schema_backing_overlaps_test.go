package analyze

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const backingOverlapDDL = `CREATE TABLE P(Id INT64, A INT64, B INT64) PRIMARY KEY(Id);
CREATE TABLE Q(Id INT64, A INT64, B INT64) PRIMARY KEY(Id);
CREATE TABLE C(Id INT64 NOT NULL, X INT64, Y INT64, Note STRING(64),
 FOREIGN KEY(X,Y) REFERENCES P(A,B),
 CONSTRAINT Named FOREIGN KEY(X,Y) REFERENCES Q(A,B)) PRIMARY KEY(Id);
CREATE INDEX Plain ON C(X,Y) STORING(Note);
CREATE UNIQUE NULL_FILTERED INDEX Filtered ON C(x,y);
CREATE NULL_FILTERED INDEX Shorter ON C(X);
CREATE INDEX Longer ON C(X,Y,Note);
CREATE INDEX Tail ON C(X,Y,Id);
CREATE INDEX ReverseKey ON C(X,Y DESC);
CREATE INDEX OtherOrder ON C(Y,X);
CREATE INDEX Predicated ON C(X,Y) WHERE X IS NOT NULL;
CREATE UNIQUE NULL_FILTERED INDEX ParentKeys ON P(A,B);`

func inspectBacking(t *testing.T, table string) schemaReport {
	t.Helper()
	args := []string{"--ddl", "-", "--predict-backing-indexes", "--check-overlaps"}
	if table != "" {
		args = append(args, "--table", table)
	}
	var out, diag bytes.Buffer
	if rc := InspectSchema(args, strings.NewReader(backingOverlapDDL), &out, &diag); rc != 0 || diag.Len() != 0 {
		t.Fatalf("exit %d: %s", rc, diag.String())
	}
	if table == "C" {
		for _, want := range []string{`"storing_supported":false`, `"force_index_portable":false`, `"prediction_index":0`, `"foreign_key_index":0`} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("missing %s in %s", want, out.String())
			}
		}
	}
	var r schemaReport
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Backing == nil {
		t.Fatalf("prediction: %v %s", err, out.String())
	}
	return r
}

func TestBackingIndexOverlapScope(t *testing.T) {
	for _, args := range [][]string{nil, {"--check-overlaps"}, {"--predict-backing-indexes"}} {
		row := inspectDDL(t, backingOverlapDDL, append([]string{"--table", "C"}, args...)...)
		if row.BackingOverlaps != nil || row.BackingIncomplete {
			t.Errorf("unexpected comparison for %v", args)
		}
	}
	whole := inspectBacking(t, "")
	if len(whole.Backing.Indexes) != 3 || len(whole.Tables) != 3 {
		t.Fatalf("unexpected report: %+v", whole)
	}
	for _, row := range whole.Tables {
		only := inspectBacking(t, row.Name)
		if len(only.Tables) != 1 || len(only.Backing.Indexes) != 1 || row.BackingOverlaps == nil || only.Tables[0].BackingOverlaps == nil {
			t.Fatalf("bad scope for %s: %+v", row.Name, only)
		}
		scoped := only.Tables[0]
		if !reflect.DeepEqual(scoped.Overlaps, row.Overlaps) || len(*row.BackingOverlaps) != len(*scoped.BackingOverlaps) {
			t.Fatalf("unstable scope %s", row.Name)
		}
		for i, m := range *row.BackingOverlaps {
			if m.PredictionIndex >= len(whole.Backing.Indexes) || !reflect.DeepEqual(whole.Backing.Indexes[m.PredictionIndex], only.Backing.Indexes[0]) {
				t.Fatalf("wrong layout for %s: %+v", row.Name, m)
			}
			m.PredictionIndex = 0
			if m != (*scoped.BackingOverlaps)[i] {
				t.Fatalf("stale prediction reference for %s", row.Name)
			}
		}
		src := only.Backing.Indexes[0].Sources
		if len(src) == 0 || src[0].DeclaringTable != "C" {
			t.Fatalf("missing child source for %s: %+v", row.Name, src)
		}
		switch row.Name {
		case "P":
			if len(*row.BackingOverlaps) != 1 || !(*row.BackingOverlaps)[0].UniquePreserved || src[0].Side != "referenced" {
				t.Fatalf("parent match: %+v", row)
			}
		case "C":
			if len(src) != 2 || src[0].ForeignKeyIndex != 0 || src[1].ForeignKeyIndex != 1 || src[1].Constraint != "Named" {
				t.Fatalf("shared sources: %+v", src)
			}
		case "Q":
			if *row.BackingOverlaps == nil || len(*row.BackingOverlaps) != 0 || row.BackingIncomplete {
				t.Fatalf("expected complete empty comparison: %+v", row)
			}
		}
	}
}

func TestBackingIndexOverlapGuards(t *testing.T) {
	row := inspectBacking(t, "C").Tables[0]
	other := inspectDDL(t, backingOverlapDDL, "--table", "C", "--check-overlaps")
	if !reflect.DeepEqual(row.Overlaps, other.Overlaps) {
		t.Fatal("declared comparisons changed")
	}
	type guards struct {
		kind                          string
		unique, filter, stored, order bool
	}
	want := map[string]guards{
		"Plain":      {"exact_keys", true, false, false, true},
		"Filtered":   {"exact_keys", false, true, true, true},
		"Shorter":    {"declared_prefix_of_backing", true, false, true, false},
		"Longer":     {"backing_prefix_of_declared", true, false, true, false},
		"Tail":       {"backing_prefix_of_declared", true, false, true, true},
		"Predicated": {"exact_keys", true, false, true, true},
	}
	if row.BackingOverlaps == nil {
		t.Fatal("missing comparisons")
	}
	for _, m := range *row.BackingOverlaps {
		got := guards{m.Kind, m.UniquePreserved, m.FilterCompatible, m.StoredCovered, m.EffectiveOrderPrefix}
		if expected, ok := want[m.DeclaredIndex]; !ok || got != expected || m.StoringSupported || m.ForceIndexPortable || m.PredictionIndex != 0 {
			t.Errorf("unexpected comparison: %+v want %+v", m, expected)
		}
		delete(want, m.DeclaredIndex)
	}
	if len(want) > 0 {
		t.Errorf("missing comparisons: %v", want)
	}
}

func TestWithheldOverlap(t *testing.T) {
	const ddl = `CREATE TABLE P(Id INT64 NOT NULL) PRIMARY KEY(Id DESC);
CREATE TABLE C(Id INT64 NOT NULL, X INT64, Y INT64,
 FOREIGN KEY(X) REFERENCES p(Id),
 FOREIGN KEY(Y) REFERENCES P(Id)) PRIMARY KEY(Id DESC);
CREATE INDEX ByX ON C(X);`
	for _, table := range []string{"P", "C"} {
		row := inspectDDL(t, ddl, "--table", table, "--check-overlaps", "--predict-backing-indexes")
		if !row.BackingIncomplete || row.BackingOverlaps == nil || *row.BackingOverlaps == nil || len(*row.BackingOverlaps) != 0 {
			t.Errorf("withheld side: %+v", row)
		}
	}
}

func TestBackingIndexOverlapNonNull(t *testing.T) {
	const ddl = `CREATE TABLE P(Id INT64 NOT NULL, A INT64 NOT NULL, B INT64 NOT NULL, Note INT64) PRIMARY KEY(Id);
CREATE TABLE C(Id INT64 NOT NULL, X INT64 NOT NULL, Y INT64 NOT NULL,
 FOREIGN KEY(X,Y) REFERENCES P(A,B)) PRIMARY KEY(Id);
CREATE INDEX Ordinary ON C(X,Y);
CREATE UNIQUE INDEX Longer ON P(A,B,Note);
CREATE UNIQUE INDEX Shorter ON P(A);`
	for _, table := range []string{"P", "C"} {
		row := inspectDDL(t, ddl, "--table", table, "--check-overlaps", "--predict-backing-indexes")
		if row.BackingOverlaps == nil || row.BackingIncomplete {
			t.Fatalf("missing full comparison on %s", table)
		}
		want := map[string]backingIndexOverlap{
			"Ordinary": {DeclaredIndex: "Ordinary", Kind: "exact_keys", FilterCompatible: true, UniquePreserved: true, StoredCovered: true, EffectiveOrderPrefix: true},
		}
		if table == "P" {
			want = map[string]backingIndexOverlap{
				"Longer":  {DeclaredIndex: "Longer", Kind: "backing_prefix_of_declared", FilterCompatible: true, UniquePreserved: true, StoredCovered: true},
				"Shorter": {DeclaredIndex: "Shorter", Kind: "declared_prefix_of_backing", FilterCompatible: true, StoredCovered: true},
			}
		}
		for _, m := range *row.BackingOverlaps {
			if expected, ok := want[m.DeclaredIndex]; !ok || m != expected {
				t.Errorf("unexpected match: %+v want %+v", m, expected)
			}
			delete(want, m.DeclaredIndex)
		}
		if len(want) != 0 {
			t.Errorf("missing comparisons: %v", want)
		}
	}
	// A filtered unique key can miss rows the longer declared index includes.
	row := inspectDDL(t, strings.Replace(ddl, "A INT64 NOT NULL", "A INT64", 1), "--table", "P", "--check-overlaps", "--predict-backing-indexes")
	if row.BackingOverlaps == nil || len(*row.BackingOverlaps) != 2 {
		t.Fatalf("missing filtered matches: %+v", row)
	}
	for _, m := range *row.BackingOverlaps {
		if m.FilterCompatible || m.UniquePreserved {
			t.Errorf("filtered prediction: %+v", m)
		}
	}
}
