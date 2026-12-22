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
	"github.com/apstndb/spanalyzer/mutationcount"
	"github.com/apstndb/spanalyzer/schema"
	"google.golang.org/protobuf/encoding/protojson"
)

// InspectSchema reports declared schema facts and optional query-specific
// STORING candidates without consulting a live database.
func InspectSchema(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("spanalyzer schema inspect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("ddl", "", "Spanner GoogleSQL DDL file, or - for stdin")
	table := fs.String("table", "", "exact declared table name (optional)")
	var options inspectionOptions
	fs.BoolVar(&options.expressions, "include-expressions", false, "include column DEFAULT, generated and ON UPDATE SQL (may reveal literals)")
	fs.BoolVar(&options.overlaps, "check-overlaps", false, "compare declared keys and, with --predict-backing-indexes, predicted FK index keys")
	fs.BoolVar(&options.backing, "predict-backing-indexes", false, "estimate FK layouts separately from declared indexes (requires a supported mutation schema)")
	var sql string
	fs.Func("sql", "one GoogleSQL query to suggest STORING columns for --table", func(query string) error {
		if sql != "" {
			return fmt.Errorf("specify --sql only once")
		}
		if strings.TrimSpace(query) == "" {
			return fmt.Errorf("expected a non-empty query")
		}
		sql = query
		return nil
	})
	var requested, descriptors, params, positional repeatedStringFlag
	fs.Var(&params, "param", "named query parameter type as name=TYPE; repeatable")
	fs.Var(&positional, "positional-param", "positional query parameter TYPE; repeatable")
	fs.Var(&requested, "column", "check a referenced column against each index of --table (repeatable)")
	fs.Var(&descriptors, "proto-descriptors-file", "FileDescriptorSet for declared proto types (repeatable)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	needsTable := len(requested) > 0 || sql != ""
	hasParams := len(params)+len(positional) > 0
	if *path == "" || fs.NArg() != 0 || (needsTable && *table == "") || (hasParams && sql == "") {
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
	if sql != "" {
		options.queryColumns, err = queryColumns(snap, *table, sql, params, positional)
		if err != nil {
			return fail(stderr, err)
		}
	}
	report, err := describeSchema(snap, *table, requested, options)
	if err != nil {
		return fail(stderr, err)
	}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		return fail(stderr, err)
	}
	return 0
}

type inspectionOptions struct {
	expressions, overlaps, backing bool
	queryColumns                   []string
}

type schemaReport struct {
	Backing *mutationcount.BackingIndexPrediction `json:"backing_index_prediction,omitempty"`
	Version string                                `json:"version"`
	Digest  string                                `json:"schema_sha256"`
	Tables  []tableInfo                           `json:"tables"`
}
type interleaveInfo struct {
	Parent       string `json:"parent"`
	Enforced     bool   `json:"enforced"`
	DeleteAction string `json:"delete_action,omitempty"`
}
type policyInfo struct {
	Column string `json:"column"`
	Days   int64  `json:"days"`
}
type foreignKeyInfo struct {
	Name             string   `json:"name,omitempty"`
	Columns          []string `json:"columns"`
	Referenced       string   `json:"referenced_table"`
	ReferenceColumns []string `json:"referenced_columns"`
	Enforced         bool     `json:"enforced"`
	DeleteAction     string   `json:"delete_action,omitempty"`
}
type tableInfo struct {
	Name              string                 `json:"name"`
	Columns           []columnInfo           `json:"columns"`
	PrimaryKey        []keyInfo              `json:"primary_key"`
	Indexes           []indexInfo            `json:"regular_indexes"`
	Interleave        *interleaveInfo        `json:"interleave,omitempty"`
	Policy            *policyInfo            `json:"row_deletion_policy,omitempty"`
	ForeignKeys       []foreignKeyInfo       `json:"foreign_keys"`
	Overlaps          *[]indexOverlap        `json:"index_overlaps,omitempty"`
	BackingOverlaps   *[]backingIndexOverlap `json:"backing_index_overlaps,omitempty"`
	BackingIncomplete bool                   `json:"backing_index_overlaps_incomplete,omitempty"`
}
type columnInfo struct {
	Name                 string          `json:"name"`
	Type                 json.RawMessage `json:"type"`
	NotNull              bool            `json:"not_null"`
	Hidden               bool            `json:"hidden,omitempty"`
	Generated            bool            `json:"generated,omitempty"`
	AllowCommitTimestamp bool            `json:"allow_commit_timestamp"`
	HasDefault           bool            `json:"has_default"`
	HasOnUpdate          bool            `json:"has_on_update"`
	DefaultSQL           string          `json:"default_sql,omitempty"`
	GeneratedSQL         string          `json:"generated_sql,omitempty"`
	OnUpdateSQL          string          `json:"on_update_sql,omitempty"`
	Tokenlist            bool            `json:"tokenlist,omitempty"`
	Length               *int64          `json:"length,omitempty"`
	Max                  bool            `json:"max,omitempty"`
}
type keyInfo struct {
	Name       string `json:"name,omitempty"`
	Expression string `json:"expression,omitempty"`
	Desc       bool   `json:"desc"`
}
type indexInfo struct {
	Name              string          `json:"name"`
	Keys              []keyInfo       `json:"keys"`
	Implicit          []keyInfo       `json:"implicit"`
	Stored            []string        `json:"stored"`
	Unique            bool            `json:"unique"`
	NullFiltered      bool            `json:"null_filtered"`
	Predicate         string          `json:"predicate_sql,omitempty"`
	Global            bool            `json:"global"`
	InterleaveIn      string          `json:"interleave_in,omitempty"`
	Coverage          *columnCoverage `json:"coverage,omitempty"`
	StoringCandidates []string        `json:"storing_candidates,omitzero"`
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

func describeSchema(s schema.Snapshot, only string, columns []string, options inspectionOptions) (schemaReport, error) {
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
		row.ForeignKeys = make([]foreignKeyInfo, 0, len(table.ForeignKeys))
		for _, fk := range table.ForeignKeys {
			row.ForeignKeys = append(row.ForeignKeys, foreignKeyInfo{
				Name: fk.Name, Columns: fk.Columns, Referenced: fk.Referenced, ReferenceColumns: fk.ReferenceColumns,
				Enforced: fk.Enforced, DeleteAction: fk.DeleteAction,
			})
		}
		if rel := table.Interleave; rel != nil {
			row.Interleave = &interleaveInfo{Parent: rel.Parent, Enforced: rel.Enforced, DeleteAction: rel.DeleteAction}
		}
		if policy := table.RowDeletionPolicy; policy != nil {
			row.Policy = &policyInfo{Column: policy.Column, Days: policy.Days}
		}
		if options.overlaps {
			matches := indexOverlaps(table, indexes[name])
			row.Overlaps = &matches
		}
		for _, col := range table.Columns {
			info := columnInfo{Name: col.Name, NotNull: col.NotNull, Hidden: col.Hidden, Generated: col.GeneratedSQL != "", Tokenlist: col.Tokenlist, Length: col.Length, Max: col.Max}
			info.AllowCommitTimestamp = col.AllowCommitTimestamp
			info.HasDefault = col.DefaultSQL != ""
			info.HasOnUpdate = col.OnUpdateSQL != ""
			if options.expressions {
				info.DefaultSQL, info.GeneratedSQL, info.OnUpdateSQL = col.DefaultSQL, col.GeneratedSQL, col.OnUpdateSQL
			}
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
			item.Global = idx.InterleaveIn == ""
			item.InterleaveIn = idx.InterleaveIn
			if len(columns) > 0 {
				item.Coverage = &columnCoverage{Requested: columns, Missing: missingColumns(idx, columns)}
			}
			if options.queryColumns != nil {
				item.StoringCandidates = missingColumns(idx, options.queryColumns)
			}
			row.Indexes = append(row.Indexes, item)
		}
		out.Tables = append(out.Tables, row)
	}
	if options.backing {
		analyzer, err := mutationcount.New(s)
		if err != nil {
			return schemaReport{}, fmt.Errorf("--predict-backing-indexes: %w", err)
		}
		prediction := analyzer.PredictBackingIndexes()
		if only != "" {
			prediction.Indexes = slices.DeleteFunc(prediction.Indexes, func(i mutationcount.PredictedBackingIndex) bool { return i.Table != only })
			// Unresolved references retain the FK clause's spelling, which can
			// differ from the declared table name used by resolved indexes.
			prediction.Unresolved = slices.DeleteFunc(prediction.Unresolved, func(u mutationcount.UnresolvedBackingIndex) bool {
				return !strings.EqualFold(u.Table, only)
			})
		}
		if options.overlaps {
			// Comparison positions address the filtered array that callers see.
			for i := range out.Tables {
				row := &out.Tables[i]
				matches := backingIndexOverlaps(row.Name, indexes[row.Name], prediction.Indexes)
				row.BackingOverlaps = &matches
				row.BackingIncomplete = slices.ContainsFunc(prediction.Unresolved, func(u mutationcount.UnresolvedBackingIndex) bool {
					return strings.EqualFold(u.Table, row.Name)
				})
			}
		}
		out.Backing = &prediction
	}
	return out, nil
}

func missingColumns(idx schema.Index, cols []string) []string {
	missing := []string{}
	for _, col := range cols {
		if !idx.ContainsColumns(col) {
			missing = append(missing, col)
		}
	}
	return missing
}
