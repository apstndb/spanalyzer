package analyze

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/apstndb/spanalyzer/ddl"
	"github.com/apstndb/spanalyzer/schema"
	"google.golang.org/protobuf/encoding/protojson"
)

// InspectSchema reports declared table and regular index facts. Keep this
// separate from both runtime discovery and the config-schema printers.
func InspectSchema(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("spanalyzer schema inspect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("ddl", "", "Spanner GoogleSQL DDL file, or - for stdin")
	table := fs.String("table", "", "exact declared table name (optional)")
	var requested, descriptors repeatedStringFlag
	fs.Var(&requested, "column", "check a referenced column against each index of --table (repeatable)")
	fs.Var(&descriptors, "proto-descriptors-file", "FileDescriptorSet for declared proto types (repeatable)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *path == "" || fs.NArg() != 0 || (len(requested) > 0 && *table == "") {
		fs.Usage()
		return 2
	}
	var data []byte
	var err error
	if *path == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(*path)
	}
	if err != nil {
		return fail(stderr, err)
	}
	snap, err := ddl.ParseWithDescriptors(*path, string(data), descriptors...)
	if err != nil {
		return fail(stderr, err)
	}
	report, err := describeSchema(snap, *table, requested)
	if err != nil {
		return fail(stderr, err)
	}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		return fail(stderr, err)
	}
	return 0
}

type schemaReport struct {
	Version string      `json:"version"`
	Digest  string      `json:"schema_sha256"`
	Tables  []tableInfo `json:"tables"`
}
type tableInfo struct {
	Name       string       `json:"name"`
	Columns    []columnInfo `json:"columns"`
	PrimaryKey []keyInfo    `json:"primary_key"`
	Indexes    []indexInfo  `json:"regular_indexes"`
}
type columnInfo struct {
	Name      string          `json:"name"`
	Type      json.RawMessage `json:"type"`
	NotNull   bool            `json:"not_null"`
	Hidden    bool            `json:"hidden,omitempty"`
	Generated bool            `json:"generated,omitempty"`
	Tokenlist bool            `json:"tokenlist,omitempty"`
	Length    *int64          `json:"length,omitempty"`
	Max       bool            `json:"max,omitempty"`
}
type keyInfo struct {
	Name       string `json:"name,omitempty"`
	Expression string `json:"expression,omitempty"`
	Desc       bool   `json:"desc"`
}
type indexInfo struct {
	Name         string          `json:"name"`
	Keys         []keyInfo       `json:"keys"`
	Implicit     []keyInfo       `json:"implicit"`
	Stored       []string        `json:"stored"`
	Unique       bool            `json:"unique"`
	NullFiltered bool            `json:"null_filtered"`
	Predicate    string          `json:"predicate_sql,omitempty"`
	Coverage     *columnCoverage `json:"coverage,omitempty"`
}
type columnCoverage struct {
	Requested []string `json:"requested"`
	Missing   []string `json:"missing"`
}

func describeKeys(keys []schema.Key) []keyInfo {
	out := make([]keyInfo, len(keys))
	for i, key := range keys {
		out[i] = keyInfo{Name: key.Name, Expression: key.Expression, Desc: key.Desc}
	}
	return out
}

func describeSchema(s schema.Snapshot, only string, columns []string) (schemaReport, error) {
	out := schemaReport{Version: "spanalyzer.schema/v0alpha1", Digest: s.SHA256(), Tables: []tableInfo{}}
	names := s.TableNames()
	if only != "" {
		names = []string{only}
	}
	indexes := map[string][]schema.Index{}
	for _, name := range s.IndexNames() {
		index, ok := s.Index(name)
		if !ok {
			return schemaReport{}, fmt.Errorf("unknown index %q", name)
		}
		indexes[index.Table] = append(indexes[index.Table], index)
	}
	for _, name := range names {
		table, ok := s.Table(name)
		if !ok {
			return schemaReport{}, fmt.Errorf("unknown table %q", name)
		}
		row := tableInfo{Name: name, PrimaryKey: describeKeys(table.PrimaryKey), Columns: []columnInfo{}, Indexes: []indexInfo{}}
		for _, col := range table.Columns {
			info := columnInfo{Name: col.Name, NotNull: col.NotNull, Hidden: col.Hidden, Generated: col.GeneratedSQL != "", Tokenlist: col.Tokenlist, Length: col.Length, Max: col.Max}
			if col.Type != nil {
				typ, err := protojson.Marshal(col.Type)
				if err != nil {
					return schemaReport{}, err
				}
				info.Type = typ
			}
			row.Columns = append(row.Columns, info)
		}
		for _, col := range columns {
			if !slices.ContainsFunc(table.Columns, func(c schema.Column) bool { return strings.EqualFold(c.Name, col) }) {
				return schemaReport{}, fmt.Errorf("unknown column %q on %q", col, name)
			}
		}
		for _, idx := range indexes[name] {
			item := indexInfo{Name: idx.Name, Keys: describeKeys(idx.Keys), Implicit: describeKeys(idx.Implicit), Stored: append([]string{}, idx.StoredColumns...), Unique: idx.Unique, NullFiltered: idx.NullFiltered, Predicate: idx.PredicateSQL}
			if len(columns) > 0 {
				item.Coverage = &columnCoverage{Requested: columns, Missing: []string{}}
				for _, col := range columns {
					if !idx.ContainsColumns(col) {
						item.Coverage.Missing = append(item.Coverage.Missing, col)
					}
				}
			}
			row.Indexes = append(row.Indexes, item)
		}
		out.Tables = append(out.Tables, row)
	}
	return out, nil
}
