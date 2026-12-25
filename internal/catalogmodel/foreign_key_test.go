package catalogmodel

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

func fourColumnForeignKey(t *testing.T, columns, references, parentKey, childKey string) ForeignKey {
	t.Helper()
	catalog, err := Build("app", fmt.Sprintf(`CREATE TABLE P (A INT64 NOT NULL, B INT64 NOT NULL, C INT64 NOT NULL, D INT64 NOT NULL) PRIMARY KEY (%s);
CREATE TABLE T (CA INT64 NOT NULL, CB INT64 NOT NULL, CC INT64 NOT NULL, CD INT64 NOT NULL,
  FOREIGN KEY (%s) REFERENCES P (%s)) PRIMARY KEY (%s)`, parentKey, columns, references, childKey))
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range catalog.Tables {
		if table.Name.String() == "T" {
			if len(table.ForeignKeys) != 1 {
				t.Fatalf("foreign keys: %+v", table.ForeignKeys)
			}
			return table.ForeignKeys[0]
		}
	}
	t.Fatal("no table T")
	return ForeignKey{}
}

// The logical relation is a set of column pairs. A four-cycle differs from
// its inverse, which a two-column swap cannot show. Neither the order of the
// declared pairs nor a physical key order may change the relation.
func TestForeignKeyCorrespondence(t *testing.T) {
	want := map[string]string{"CA": "B", "CB": "C", "CC": "D", "CD": "A"}
	for _, order := range []struct{ columns, references string }{
		{"CA, CB, CC, CD", "B, C, D, A"},
		{"CD, CA, CB, CC", "A, B, C, D"},
		{"CC, CA, CD, CB", "D, B, A, C"},
	} {
		for _, parentKey := range []string{"A, B, C, D", "D, B, A, C"} {
			for _, childKey := range []string{"CA, CB, CC, CD", "CB, CC, CD, CA", "CD, CA, CB, CC"} {
				fk := fourColumnForeignKey(t, order.columns, order.references, parentKey, childKey)
				if !slices.Equal(fk.Columns, strings.Split(order.columns, ", ")) || !slices.Equal(fk.ReferenceColumns, strings.Split(order.references, ", ")) {
					t.Errorf("%v: declared order changed: %+v", order, fk)
				}
				got := map[string]string{}
				for i, column := range fk.Columns {
					got[column] = fk.ReferenceColumns[i]
				}
				if !maps.Equal(got, want) {
					t.Errorf("%v, P(%s), T(%s): got %v, want %v", order, parentKey, childKey, got, want)
				}
			}
		}
	}
	inverse := fourColumnForeignKey(t, "CA, CB, CC, CD", "D, A, B, C", "A, B, C, D", "CA, CB, CC, CD")
	if inverse.ReferenceColumns[0] == want[inverse.Columns[0]] {
		t.Error("the inverse cycle must be a different relation")
	}
}
