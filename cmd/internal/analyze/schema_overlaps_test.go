package analyze

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func inspectDDL(t *testing.T, ddl string, args ...string) tableInfo {
	t.Helper()
	var out, diag bytes.Buffer
	if code := InspectSchema(append([]string{"--ddl", "-"}, args...), strings.NewReader(ddl), &out, &diag); code != 0 || diag.Len() != 0 {
		t.Fatalf("inspect: exit %d: %s", code, diag.String())
	}
	var report schemaReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || len(report.Tables) != 1 {
		t.Fatalf("json %v: %s", err, out.String())
	}
	return report.Tables[0]
}

func TestIndexOverlapGuards(t *testing.T) {
	const ddl = `CREATE TABLE P(A INT64 NOT NULL) PRIMARY KEY(A);
CREATE TABLE Events(A INT64 NOT NULL,B INT64,C INT64,Note STRING(64)) PRIMARY KEY(A,B DESC), INTERLEAVE IN PARENT P;
CREATE INDEX Exact ON Events(A,B DESC);
CREATE UNIQUE NULL_FILTERED INDEX FilteredPK ON Events(A,B DESC);
CREATE INDEX LocalExact ON Events(A,B DESC), INTERLEAVE IN P;
CREATE INDEX Extra ON Events(A,B DESC,C);
CREATE UNIQUE INDEX ShortKey ON Events(A) STORING(Note);
CREATE INDEX ReverseKey ON Events(A DESC,B DESC);
CREATE UNIQUE NULL_FILTERED INDEX Filtered ON Events(A);
CREATE NULL_FILTERED INDEX MoreFiltered ON Events(A,C);
CREATE INDEX ByC ON Events(C) STORING(Note);
CREATE INDEX ByC2 ON Events(C,Note);
CREATE INDEX ByC3 ON Events(C) WHERE C IS NOT NULL;`
	if inspectDDL(t, ddl, "--table", "Events").Overlaps != nil {
		t.Fatal("comparison must be opt-in")
	}
	row := inspectDDL(t, ddl, "--table", "Events", "--check-overlaps")
	if row.Overlaps == nil {
		t.Fatal("missing comparisons")
	}
	type pair struct{ a, b string }
	matches := map[pair]indexOverlap{}
	for _, rel := range *row.Overlaps {
		key := pair{rel.Index, rel.OtherIndex}
		if _, duplicate := matches[key]; duplicate {
			t.Fatalf("duplicate %+v", key)
		}
		matches[key] = rel
	}
	checks := []struct {
		a, b, kind                                      string
		unique, filter, stored, placement, order, wider bool
	}{
		{"Exact", "", "pk_exact_duplicate", true, true, true, false, true, true},
		{"FilteredPK", "", "pk_exact_duplicate", true, false, true, false, true, true},
		{"LocalExact", "", "pk_exact_duplicate", true, true, true, true, true, true},
		{"Extra", "", "pk_superset", true, true, true, false, false, true},
		{"ShortKey", "", "pk_prefix", false, true, true, false, true, true},
		{"ShortKey", "Exact", "index_prefix", false, true, false, true, true, true},
		{"ShortKey", "Filtered", "exact_duplicate_index", false, false, false, true, true, false},
		{"Filtered", "MoreFiltered", "index_prefix", false, false, true, true, false, true},
		{"Exact", "LocalExact", "exact_duplicate_index", true, true, true, false, true, false},
		{"LocalExact", "Exact", "exact_duplicate_index", true, true, true, false, true, false},
		{"ByC", "ByC2", "index_prefix", true, true, true, true, false, true},
		{"ByC", "ByC3", "exact_duplicate_index", true, false, false, true, true, false},
	}
	for _, c := range checks {
		r := matches[pair{c.a, c.b}]
		if r.Kind != c.kind || r.UniquePreserved != c.unique || r.FilterCompatible != c.filter ||
			r.StoredCovered != c.stored || r.InterleaveCompatible != c.placement || r.EffectiveOrderPrefix != c.order ||
			r.WiderEntryCaveat != c.wider {
			t.Errorf("%s vs %s: %+v", c.a, c.b, r)
		}
	}
	if !matches[pair{"ShortKey", ""}].UniqueStricter || matches[pair{"Exact", ""}].UniqueStricter {
		t.Error("a unique prefix may be stricter than the primary key")
	}
	for _, key := range []pair{{"ReverseKey", ""}, {"ByC2", "ByC"}, {"Exact", "ReverseKey"}} {
		if r, ok := matches[key]; ok {
			t.Errorf("unexpected match %+v", r)
		}
	}
	empty := inspectDDL(t, ddl, "--table", "P", "--check-overlaps")
	if empty.Overlaps == nil || *empty.Overlaps == nil || len(*empty.Overlaps) != 0 {
		t.Errorf("empty comparison: %#v", empty.Overlaps)
	}
}

func TestIndexOverlapExpressions(t *testing.T) {
	row := inspectDDL(t, `CREATE TABLE Events(Id INT64 NOT NULL, Note STRING(64)) PRIMARY KEY(Id);
CREATE INDEX LowerA ON Events((CONCAT(Note,'x')));
CREATE INDEX LowerB ON Events((CONCAT(Note,'X')));
CREATE INDEX LowerC ON Events((CONCAT(Note,'x')),Id);`, "--check-overlaps")
	if row.Overlaps == nil || len(*row.Overlaps) != 1 {
		t.Fatalf("overlaps %+v", row.Overlaps)
	}
	if r := (*row.Overlaps)[0]; r.Index != "LowerA" || r.OtherIndex != "LowerC" || r.Kind != "index_prefix" || !r.EffectiveOrderPrefix {
		t.Errorf("%+v", r)
	}
}
