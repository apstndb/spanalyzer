// Package schema describes a read-only projection of a Spanner GoogleSQL
// schema. Use ddl.Parse to read a DDL script. Consumers of these facts can
// inspect indexes without a SQL parser, frontend or database client.
package schema

import (
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

// Snapshot describes application tables and regular secondary indexes.
// Names are fully qualified as declared. Getters return detached values.
// Missing entries say nothing about service-created indexes or other objects
// outside the supplied DDL. The digest identifies the exact DDL bytes only.
type Snapshot interface {
	DDL() (path, sql string)
	SHA256() string
	TableNames() []string
	Table(name string) (Table, bool)
	IndexNames() []string
	Index(name string) (Index, bool)
}

// Table contains columns in declaration order and the declared key order.
type Table struct {
	Name              string
	Columns           []Column
	PrimaryKey        []Key
	Interleave        *Interleave
	RowDeletionPolicy *RowDeletionPolicy
	ForeignKeys       []ForeignKey
}

// Interleave records placement and whether the PARENT keyword requires
// parent rows. DeleteAction holds the explicit ON DELETE clause, if any.
type Interleave struct {
	Parent       string
	Enforced     bool
	DeleteAction string
}

// RowDeletionPolicy describes OLDER_THAN(Column, INTERVAL Days DAY).
type RowDeletionPolicy struct {
	Column string
	Days   int64
}

// ForeignKey pairs Columns[i] with ReferenceColumns[i] on Referenced.
// Name is empty for an unnamed constraint. DeleteAction is the explicit
// ON DELETE clause, if present. A constraint does not identify an index.
type ForeignKey struct {
	Name, Referenced          string
	Columns, ReferenceColumns []string
	Enforced                  bool
	DeleteAction              string
}

// Column describes the declared column. TOKENLIST has no Spanner wire type,
// so Type is nil and Tokenlist is true. A size bound is separate from Type.
type Column struct {
	Name                                  string
	Type                                  *spannerpb.Type
	Tokenlist, NotNull, Hidden            bool
	Length                                *int64
	Max                                   bool
	DefaultSQL, GeneratedSQL, OnUpdateSQL string
	AllowCommitTimestamp                  bool
}

// Key is either a named column or a SQL expression. DESC applies to that key.
type Key struct {
	Name       string
	Expression string
	Desc       bool
}

// Index separates declared keys from primary key columns added implicitly.
// Implicit keys follow base primary-key declaration order. These facts alone
// cannot establish an execution order, null eligibility or plan selection.
type Index struct {
	Name, Table          string
	Unique, NullFiltered bool
	PredicateSQL         string
	Keys                 []Key
	Implicit             []Key
	StoredColumns        []string
	InterleaveIn         string // Empty for a global index.
}

// ContainsColumns reports whether each named column occurs in the index,
// including stored and implicit columns. An expression key does not store
// its input columns. A true result cannot prove that a query uses the index.
func (idx Index) ContainsColumns(names ...string) bool {
	for _, name := range names {
		if name == "" {
			return false
		}
		found := false
		for _, keys := range [][]Key{idx.Keys, idx.Implicit} {
			for _, key := range keys {
				if key.Expression == "" && strings.EqualFold(name, key.Name) {
					found = true
					break
				}
			}
			if found {
				break
			}
		}
		if !found {
			for _, stored := range idx.StoredColumns {
				if strings.EqualFold(name, stored) {
					found = true
					break
				}
			}
		}
		if !found {
			return false
		}
	}
	return true
}
