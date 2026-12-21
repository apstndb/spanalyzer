package catalogmodel

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/apstndb/spanalyzer/schema"
)

type snapshot struct {
	path, sql, digest string
	catalog           *Catalog
}

// Parse owns a mutable model for the lifetime of a read-only snapshot. Only
// the schema and analysis paths record expressions. Generating a reader
// from an index definition still requires a named column for every key.
func Parse(path, sql string, descriptors []string) (schema.Snapshot, error) {
	c, err := BuildForAnalysis(path, sql)
	if err != nil {
		return nil, err
	}
	if err := c.LoadProtoDescriptorSetFiles(descriptors); err != nil {
		return nil, err
	}
	for _, t := range c.Tables {
		for _, col := range t.Columns {
			if col.Type == nil {
				return nil, fmt.Errorf("missing type for %s.%s", t.Name, col.Name)
			}
			if !col.Type.Tokenlist {
				if _, err := col.Type.SpannerPB(); err != nil {
					return nil, fmt.Errorf("%s.%s: %w", t.Name, col.Name, err)
				}
			}
		}
	}
	for name, idx := range c.Indexes {
		t := findTable(c, idx.TableName.String())
		if t == nil {
			return nil, fmt.Errorf("index %s refers to unknown or ambiguous table %s", name, idx.TableName)
		}
		for _, key := range idx.Keys {
			if key.Expression == "" {
				if col, _ := t.Column(key.Name); col == nil {
					return nil, fmt.Errorf("index %s refers to unknown column %s", name, key.Name)
				}
			}
		}
		for _, name := range idx.StoredColumns {
			if col, _ := t.Column(name); col == nil {
				return nil, fmt.Errorf("index %s stores unknown column %s", idx.Name, name)
			}
		}
	}
	return &snapshot{path: path, sql: sql, digest: fmt.Sprintf("%x", sha256.Sum256([]byte(sql))), catalog: c}, nil
}

func findTable(c *Catalog, name string) *Table {
	if t := c.Tables[name]; t != nil {
		return t
	}
	var match *Table
	for k, v := range c.Tables {
		if strings.EqualFold(k, name) {
			if match != nil {
				return nil
			}
			match = v
		}
	}
	return match
}

// ForAnalysis isolates the one map that frontend setup augments with system
// tables. All user objects and descriptor data are read-only from this point.
func ForAnalysis(s schema.Snapshot) (*Catalog, error) {
	if s == nil {
		return nil, fmt.Errorf("nil schema snapshot")
	}
	if d, ok := s.(*snapshot); ok {
		c := *d.catalog
		c.Tables = maps.Clone(c.Tables)
		return &c, nil
	}
	// Other Snapshot implementations supply their own source, never a mutable
	// catalog. Validate that the text still describes the requested revision.
	path, sql := s.DDL()
	if s.SHA256() != fmt.Sprintf("%x", sha256.Sum256([]byte(sql))) {
		return nil, fmt.Errorf("schema digest does not match DDL")
	}
	return BuildForAnalysis(path, sql)
}
func (d *snapshot) DDL() (string, string) { return d.path, d.sql }
func (d *snapshot) SHA256() string        { return d.digest }
func (d *snapshot) TableNames() []string  { return slices.Sorted(maps.Keys(d.catalog.Tables)) }
func (d *snapshot) IndexNames() []string  { return slices.Sorted(maps.Keys(d.catalog.Indexes)) }

func keys(in []*KeyPart) []schema.Key {
	out := make([]schema.Key, len(in))
	for i, k := range in {
		out[i] = schema.Key{Name: k.Name, Desc: k.Desc, Expression: k.Expression}
	}
	return out
}

func (d *snapshot) Table(name string) (schema.Table, bool) {
	t, ok := d.catalog.Tables[name]
	if !ok {
		return schema.Table{}, false
	}
	table := schema.Table{Name: t.Name.String(), PrimaryKey: keys(t.PrimaryKey), Columns: make([]schema.Column, len(t.Columns))}
	if t.Interleave != nil {
		table.Interleave = new(*t.Interleave)
	}
	if t.RowDeletionPolicy != nil {
		table.RowDeletionPolicy = new(*t.RowDeletionPolicy)
	}
	table.ForeignKeys = slices.Clone(t.ForeignKeys)
	for i := range table.ForeignKeys {
		fk := &table.ForeignKeys[i]
		fk.Columns = slices.Clone(fk.Columns)
		fk.ReferenceColumns = slices.Clone(fk.ReferenceColumns)
	}
	for i, c := range t.Columns {
		col := schema.Column{Name: c.Name, NotNull: c.NotNull, Hidden: c.Hidden,
			Tokenlist: c.Type.Tokenlist, Max: c.Type.Max,
			DefaultSQL: c.DefaultSQL, GeneratedSQL: c.GeneratedSQL, OnUpdateSQL: c.OnUpdateSQL,
			AllowCommitTimestamp: c.AllowCommitTimestamp,
		}
		if c.Type.Length != nil {
			n := *c.Type.Length
			col.Length = &n
		}
		// Parse checked that each non-TOKENLIST type can be represented.
		if !col.Tokenlist {
			col.Type, _ = c.Type.SpannerPB()
		}
		table.Columns[i] = col
	}
	return table, true
}

func (d *snapshot) Index(name string) (schema.Index, bool) {
	x, ok := d.catalog.Indexes[name]
	if !ok {
		return schema.Index{}, false
	}
	t := findTable(d.catalog, x.TableName.String())
	out := schema.Index{Name: x.Name.String(), Table: t.Name.String(), Unique: x.Unique, NullFiltered: x.NullFiltered, PredicateSQL: x.PredicateSQL, InterleaveIn: x.InterleaveIn,
		Keys: keys(x.Keys), StoredColumns: slices.Clone(x.StoredColumns)}
	for _, pk := range keys(t.PrimaryKey) {
		if !slices.ContainsFunc(out.Keys, func(k schema.Key) bool { return k.Name != "" && strings.EqualFold(k.Name, pk.Name) }) {
			out.Implicit = append(out.Implicit, pk)
		}
	}
	return out, true
}
