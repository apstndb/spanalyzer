package mutationcount

import (
	"slices"
	"strings"

	"github.com/apstndb/spanalyzer/internal/catalogmodel"
)

// BackingIndexPrediction describes secondary indexes that foreign keys may
// require. A primary key that covers a side contributes no secondary index.
// Unresolved sides require a physical catalog before drawing that conclusion.
type BackingIndexPrediction struct {
	Indexes    []PredictedBackingIndex  `json:"indexes" yaml:"indexes"`
	Unresolved []UnresolvedBackingIndex `json:"unresolved,omitempty" yaml:"unresolved,omitempty"`
}

// ForeignKeyRef locates an FK in the final schema, including an unnamed one.
// ForeignKeyIndex is zero-based in the declaring table's ForeignKeys slice.
// The reference is local to this schema revision. DROP CONSTRAINT can change
// later positions. The declaring table is always the child, even for an
// index on the parent.
type ForeignKeyRef struct {
	DeclaringTable  string `json:"declaring_table" yaml:"declaring_table"`
	ForeignKeyIndex int    `json:"foreign_key_index" yaml:"foreign_key_index"`
	Side            string `json:"side" yaml:"side"`
	Constraint      string `json:"constraint,omitempty" yaml:"constraint,omitempty"`
}

// Keep layout evidence separate from estimates conditional on a successful
// write. For each forward-only cycle the catalog showed no child index, but
// valid INSERTs failed before a mutation count could be measured.
type backingIndexForecast struct {
	BackingIndexPrediction
	cyclicPrefixes map[string]int64 // by lowercase child table
}

// PredictedBackingIndex has no physical name. Keys are in ascending index
// order. Implicit lists the remaining base primary key columns separately.
// Sources includes all FKs that share this layout. Unique identifies the
// referenced side. Constraints contains only the named selectors, so its
// positions need not correspond to Sources.
type PredictedBackingIndex struct {
	Table        string          `json:"table" yaml:"table"`
	Keys         []string        `json:"keys" yaml:"keys"`
	Implicit     []string        `json:"implicit,omitempty" yaml:"implicit,omitempty"`
	Unique       bool            `json:"unique" yaml:"unique"`
	NullFiltered bool            `json:"null_filtered" yaml:"null_filtered"`
	Constraints  []string        `json:"inferred_constraint_selectors,omitempty" yaml:"inferred_constraint_selectors,omitempty"`
	Sources      []ForeignKeyRef `json:"sources" yaml:"sources"`
}

// UnresolvedBackingIndex records why one side of a foreign key was withheld.
type UnresolvedBackingIndex struct {
	Table      string        `json:"table" yaml:"table"`
	Constraint string        `json:"constraint,omitempty" yaml:"constraint,omitempty"`
	Side       string        `json:"side" yaml:"side"`
	Reason     string        `json:"reason" yaml:"reason"`
	Source     ForeignKeyRef `json:"source" yaml:"source"`
}

// PredictBackingIndexes returns a detached, experimental forecast from the
// declared schema alone, even on an analyzer with an observed snapshot.
// This method neither contacts Spanner nor predicts which index a query
// will use. Check Unresolved before inferring primary key coverage. An
// omitted index does not imply that an INSERT will succeed. For cyclic
// permutations, the operation's estimate reasons explain the extra
// allowance even for writes other than the tested INSERTs.
//
// Spanner can read a backing index, but cannot add STORING columns to it.
// For FORCE_INDEX, use the physical name in an observed [Analyzer.IndexCatalog]
// or INFORMATION_SCHEMA. Using the FK constraint name is undocumented.
func (a *Analyzer) PredictBackingIndexes() BackingIndexPrediction {
	p := a.schema.backing.BackingIndexPrediction
	p.Indexes = slices.Clone(p.Indexes)
	for i := range p.Indexes {
		idx := &p.Indexes[i]
		idx.Keys = slices.Clone(idx.Keys)
		idx.Implicit = slices.Clone(idx.Implicit)
		idx.Constraints = slices.Clone(idx.Constraints)
		idx.Sources = slices.Clone(idx.Sources)
	}
	p.Unresolved = slices.Clone(p.Unresolved)
	return p
}

func (s *mutationCountSchemaModel) predictBackingIndexes() backingIndexForecast {
	var p backingIndexForecast
	p.Indexes = []PredictedBackingIndex{}
	p.cyclicPrefixes = make(map[string]int64)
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
		if parent.childPKCovers(order, child, pk) {
			prefix := pk[:len(keys)]
			if hasDescendingKey(child.table.PrimaryKey[:len(keys)]) {
				p.unresolved(fk, false, "descending_primary_key")
			} else if !mutationEqualNames(prefix, keys) {
				p.cyclicPrefixes[strings.ToLower(fk.Table)]++
			}
			continue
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

// The observed omission test uses the positions of REFERENCES columns in
// the parent key. With parent (A,B,C) and FK (X,Y,Z) REFERENCES (B,C,A),
// the PK prefix (Y,Z,X) suppresses the index. If built, the index follows
// the inverse mapping (Z,X,Y) from childKey, even on that exact PK.
// A two-column swap hides this distinction.
// https://github.com/apstndb/spanalyzer-research/blob/a4efb09cf663a34f1b119338750625787800ace2/knowledge/research/runtime-verification/fk-key-permutations-20261221.md
func (parent fkColumns) childPKCovers(order []string, child fkColumns, pk []string) bool {
	if child.nullable || len(order) != len(parent.names) || len(pk) < len(order) {
		return false
	}
	for i, col := range parent.names {
		// Both lists use declaration spelling from fkColumns and referencedOrder.
		j := slices.Index(order, col)
		if j < 0 || !strings.EqualFold(pk[i], child.names[j]) {
			return false
		}
	}
	return true
}

func hasDescendingKey(keys []*catalogmodel.KeyPart) bool {
	return slices.ContainsFunc(keys, func(k *catalogmodel.KeyPart) bool { return k.Desc })
}

func (fk mutationCountForeignKey) ref(referenced bool) ForeignKeyRef {
	return ForeignKeyRef{
		DeclaringTable: fk.Table, ForeignKeyIndex: fk.Position,
		Side: fkSideName(referenced), Constraint: fk.Name,
	}
}

func (idx *PredictedBackingIndex) addSource(fk mutationCountForeignKey) {
	src := fk.ref(idx.Unique)
	idx.Sources = append(idx.Sources, src)
	if src.Constraint != "" {
		idx.Constraints = append(idx.Constraints, src.Constraint+":"+src.Side)
	}
}

func (p *BackingIndexPrediction) add(fk mutationCountForeignKey, side fkColumns, keys []string, unique bool) {
	table := side.table.Name.String()
	// Only service-managed indexes can be shared. A declared user index
	// with identical keys remains a separate, additional index.
	for i := range p.Indexes {
		idx := &p.Indexes[i]
		if idx.Table == table && idx.Unique == unique && idx.NullFiltered == side.nullable && slices.Equal(idx.Keys, keys) {
			idx.addSource(fk)
			return
		}
	}
	idx := PredictedBackingIndex{Table: table, Keys: keys, Unique: unique, NullFiltered: side.nullable}
	for _, pk := range side.table.PrimaryKey {
		if !slices.Contains(keys, pk.Name) {
			idx.Implicit = append(idx.Implicit, pk.Name)
		}
	}
	idx.addSource(fk)
	p.Indexes = append(p.Indexes, idx)
}

func (p *BackingIndexPrediction) unresolved(fk mutationCountForeignKey, referenced bool, reason string) {
	table := fk.Table
	if referenced {
		table = fk.Referenced
	}
	src := fk.ref(referenced)
	p.Unresolved = append(p.Unresolved, UnresolvedBackingIndex{
		Table: table, Side: src.Side, Constraint: src.Constraint, Reason: reason, Source: src,
	})
}

func fkSideName(referenced bool) string {
	if referenced {
		return "referenced"
	}
	return "referencing"
}
