package mutationcount

import (
	"strings"

	"github.com/apstndb/spanalyzer/internal/catalogmodel"
)

// fkColumns retains the declared positions of one side of a foreign key.
// The two lists form pairs, even when neither list follows index order.
type fkColumns struct {
	table    *catalogmodel.Table
	names    []string
	nullable bool
}

func (s *mutationCountSchemaModel) fkColumns(table string, names []string) (fkColumns, bool) {
	t := s.Tables[strings.ToLower(table)]
	if t == nil || len(names) == 0 {
		return fkColumns{}, false
	}
	side := fkColumns{table: t.Table}
	for _, name := range names {
		var col *catalogmodel.Column
		for _, c := range t.Table.Columns {
			if strings.EqualFold(c.Name, name) {
				if col != nil {
					return fkColumns{}, false
				}
				col = c
			}
		}
		if col == nil || mutationContainsFold(side.names, name) {
			return fkColumns{}, false
		}
		side.names = append(side.names, col.Name)
		side.nullable = side.nullable || !col.NotNull
	}
	return side, true
}

// childKey maps a permutation of the parent columns through the FK pairs.
func (parent fkColumns) childKey(order []string, child fkColumns) []string {
	keys := make([]string, len(order))
	for i, key := range order {
		for j, col := range parent.names {
			if strings.EqualFold(key, col) {
				keys[i] = child.names[j]
				break
			}
		}
	}
	return keys
}

// A parent key establishes the permutation, so match its full column set.
// A child key must also match the resulting order. A longer index with
// the same prefix can be owned by a different constraint.
func (s *mutationCountSchemaModel) observedFKKey(side fkColumns, unique bool, keys []string) *Index {
	indexes := s.Indexes[strings.ToLower(side.table.Name.String())]
	var found *Index
	for i := range indexes {
		idx := &indexes[i]
		if !idx.Managed || idx.ObservedUnique == nil || *idx.ObservedUnique != unique || idx.NullFiltered != side.nullable {
			continue
		}
		if unique && !mutationNameSetEqual(idx.Keys, keys) || !unique && !mutationEqualNames(idx.Keys, keys) {
			continue
		}
		if found != nil {
			return nil
		}
		found = idx
	}
	return found
}

func (s *mutationCountSchemaModel) inferFKSelectors(fk mutationCountForeignKey) {
	if fk.Name == "<unnamed>" || len(fk.Columns) != len(fk.ReferenceColumns) {
		return
	}
	parent, ok := s.fkColumns(fk.Referenced, fk.ReferenceColumns)
	if !ok {
		return
	}
	child, ok := s.fkColumns(fk.Table, fk.Columns)
	if !ok {
		return
	}
	order := mutationPrimaryKeys(parent.table)
	if !mutationNameSetEqual(order, parent.names) {
		idx := s.observedFKKey(parent, true, parent.names)
		if idx == nil {
			return
		}
		idx.Constraints = append(idx.Constraints, fk.Name+":referenced")
		order = idx.Keys
	}
	if fk.Enforced {
		if idx := s.observedFKKey(child, false, parent.childKey(order, child)); idx != nil {
			idx.Constraints = append(idx.Constraints, fk.Name+":referencing")
		}
	}
}
