// Package ddl reads Spanner GoogleSQL declarations into immutable snapshots.
// Parsing a local script needs no analyzer, connection or live catalog.
package ddl

import (
	"github.com/apstndb/spanalyzer/internal/catalogmodel"
	"github.com/apstndb/spanalyzer/schema"
)

// Parse reads an ordered DDL script. The path labels diagnostic positions.
// It tracks application tables and regular indexes, including expression
// keys. It does not validate runtime support or infer managed indexes.
func Parse(path, sql string) (schema.Snapshot, error) {
	return catalogmodel.Parse(path, sql, nil)
}

// ParseWithDescriptors also loads compiled FileDescriptorSet files for the
// PROTO and ENUM names in the DDL. Paths are read during this call only.
func ParseWithDescriptors(path, sql string, files ...string) (schema.Snapshot, error) {
	return catalogmodel.Parse(path, sql, files)
}
