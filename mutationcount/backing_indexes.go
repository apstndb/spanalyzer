package mutationcount

import (
	"slices"

	"github.com/apstndb/spanalyzer/internal/catalogmodel"
)

// BackingIndexPrediction describes secondary indexes that foreign keys may
// require. A primary key that covers a side contributes no secondary index.
// Unresolved sides require a physical catalog before drawing that conclusion.
type BackingIndexPrediction struct {
	Indexes    []PredictedBackingIndex  `json:"indexes" yaml:"indexes"`
	Unresolved []UnresolvedBackingIndex `json:"unresolved,omitempty" yaml:"unresolved,omitempty"`
}

// PredictedBackingIndex has no physical name. Keys are in ascending index
// order. Implicit lists the remaining base primary key columns separately.
// Constraints contains selectors for named FKs that can share this layout.
type PredictedBackingIndex struct {
	Table        string   `json:"table" yaml:"table"`
	Keys         []string `json:"keys" yaml:"keys"`
	Implicit     []string `json:"implicit,omitempty" yaml:"implicit,omitempty"`
	Unique       bool     `json:"unique" yaml:"unique"`
	NullFiltered bool     `json:"null_filtered" yaml:"null_filtered"`
	Constraints  []string `json:"inferred_constraint_selectors,omitempty" yaml:"inferred_constraint_selectors,omitempty"`
}

// UnresolvedBackingIndex records why one side of a foreign key was withheld.
type UnresolvedBackingIndex struct {
	Table      string `json:"table" yaml:"table"`
	Constraint string `json:"constraint,omitempty" yaml:"constraint,omitempty"`
	Side       string `json:"side" yaml:"side"`
	Reason     string `json:"reason" yaml:"reason"`
}

// PredictBackingIndexes returns a detached, experimental forecast from the
// declared schema alone, even on an analyzer with an observed snapshot.
// This method neither contacts Spanner nor predicts which index a query
// will use. Check Unresolved before inferring primary key coverage.
//
// Spanner can read a backing index, but cannot add STORING columns to it.
// For FORCE_INDEX, use the physical name in an observed [Analyzer.IndexCatalog]
// or INFORMATION_SCHEMA. Using the FK constraint name is undocumented.
func (a *Analyzer) PredictBackingIndexes() BackingIndexPrediction {
	p := a.schema.backing
	p.Indexes = slices.Clone(p.Indexes)
	for i := range p.Indexes {
		idx := &p.Indexes[i]
		idx.Keys = slices.Clone(idx.Keys)
		idx.Implicit = slices.Clone(idx.Implicit)
		idx.Constraints = slices.Clone(idx.Constraints)
	}
	p.Unresolved = slices.Clone(p.Unresolved)
	return p
}

func (s *mutationCountSchemaModel) predictBackingIndexes() BackingIndexPrediction {
	p := BackingIndexPrediction{Indexes: []PredictedBackingIndex{}}
	for _, fk := range s.ForeignKeys {
		parent, parentOK := s.fkColumns(fk.Referenced, fk.ReferenceColumns)
		child, childOK := s.fkColumns(fk.Table, fk.Columns)
		if !parentOK || !childOK || len(parent.names) != len(child.names) {
			p.unresolved(fk, true, "unresolved_fk_columns")
			if fk.Enforced {
				p.unresolved(fk, false, "unresolved_fk_columns")
			}
			continue
		}

		order := parent.referencedOrder()
		if hasDescendingKey(parent.table.PrimaryKey) {
			p.unresolved(fk, true, "descending_primary_key")
		} else if !mutationEqualNames(order, mutationPrimaryKeys(parent.table)) {
			p.add(fk, parent, order, true)
		}
		if !fk.Enforced {
			continue
		}
		keys := parent.childKey(order, child)
		pk := mutationPrimaryKeys(child.table)
		// Coverage depends on the matched prefix only. A secondary
		// index also contains the rest of the PK as implicit keys.
		if !child.nullable && len(pk) >= len(keys) {
			prefix := pk[:len(keys)]
			if mutationNameSetEqual(prefix, keys) && !selfInverse(child.names, keys) {
				p.unresolved(fk, false, "cyclic_pk_permutation")
				continue
			}
			if mutationEqualNames(prefix, keys) {
				if hasDescendingKey(child.table.PrimaryKey[:len(keys)]) {
					p.unresolved(fk, false, "descending_primary_key")
				}
				continue
			}
		}
		if hasDescendingKey(child.table.PrimaryKey) {
			p.unresolved(fk, false, "descending_primary_key")
			continue
		}
		p.add(fk, child, keys, false)
	}
	return p
}

// The tested layouts use the uninterrupted leading parent PK prefix,
// then the remaining referenced columns in table declaration order.
// https://github.com/apstndb/spanalyzer-research/blob/6da7ab2e39129d4339d2e87b8875ca1b53a877e7/knowledge/research/runtime-verification/fk-backing-index-resolution-20261118.md
func (parent fkColumns) referencedOrder() []string {
	order := make([]string, 0, len(parent.names))
	for _, pk := range parent.table.PrimaryKey {
		if !slices.Contains(parent.names, pk.Name) {
			break
		}
		order = append(order, pk.Name)
	}
	for _, col := range parent.table.Columns {
		if slices.Contains(parent.names, col.Name) && !slices.Contains(order, col.Name) {
			order = append(order, col.Name)
		}
	}
	return order
}

// A swap and its inverse agree. For REFERENCES (B,C,A) the two candidate
// PK prefixes (CC,CA,CB) and (CB,CC,CA) gave opposite outcomes to ordinary
// prefix coverage on both managed Spanner and Omni. Do not guess either.
// https://github.com/apstndb/spanalyzer-research/blob/6da7ab2e39129d4339d2e87b8875ca1b53a877e7/knowledge/research/runtime-verification/fk-backing-index-predictability-20261112.md#write-controls-and-unexpected-failures
func selfInverse(declared, ordered []string) bool {
	for i, col := range ordered {
		j := slices.Index(declared, col)
		if j < 0 || ordered[j] != declared[i] {
			return false
		}
	}
	return true
}

func hasDescendingKey(keys []*catalogmodel.KeyPart) bool {
	return slices.ContainsFunc(keys, func(k *catalogmodel.KeyPart) bool { return k.Desc })
}

func (p *BackingIndexPrediction) add(fk mutationCountForeignKey, side fkColumns, keys []string, unique bool) {
	selector := fk.Name + ":" + fkSideName(unique)
	table := side.table.Name.String()
	// Only service-managed indexes can be shared. A declared user index
	// with identical keys remains a separate, additional index.
	for i := range p.Indexes {
		idx := &p.Indexes[i]
		if idx.Table == table && idx.Unique == unique && idx.NullFiltered == side.nullable && slices.Equal(idx.Keys, keys) {
			if fk.Name != "<unnamed>" {
				idx.Constraints = append(idx.Constraints, selector)
			}
			return
		}
	}
	idx := PredictedBackingIndex{Table: table, Keys: keys, Unique: unique, NullFiltered: side.nullable}
	for _, pk := range side.table.PrimaryKey {
		if !slices.Contains(keys, pk.Name) {
			idx.Implicit = append(idx.Implicit, pk.Name)
		}
	}
	if fk.Name != "<unnamed>" {
		idx.Constraints = []string{selector}
	}
	p.Indexes = append(p.Indexes, idx)
}

func (p *BackingIndexPrediction) unresolved(fk mutationCountForeignKey, referenced bool, reason string) {
	table := fk.Table
	if referenced {
		table = fk.Referenced
	}
	u := UnresolvedBackingIndex{Table: table, Side: fkSideName(referenced), Reason: reason}
	if fk.Name != "<unnamed>" {
		u.Constraint = fk.Name
	}
	p.Unresolved = append(p.Unresolved, u)
}

func fkSideName(referenced bool) string {
	if referenced {
		return "referenced"
	}
	return "referencing"
}
