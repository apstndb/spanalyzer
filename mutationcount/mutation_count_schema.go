package mutationcount

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/apstndb/spanalyzer/internal/catalogmodel"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/cloudspannerecosystem/memefish/token"
)

// The ordinary row-type catalog intentionally omits some write-accounting
// facts. This supplemental model reuses its tables/types and retains those facts.
type mutationCountSchemaModel struct {
	Tables  map[string]*mutationCountTableModel
	Indexes map[string][]Index
	// DeclaredIndexUnique records known uniqueness by fully qualified DDL index name.
	DeclaredIndexUnique map[string]bool
	ForeignKeys         []mutationCountForeignKey
	backing             backingIndexForecast
	SourceSHA256        string
	IndexSource         string
}
type mutationCountTableModel struct {
	Queue       bool
	Table       *catalogmodel.Table
	Defaults    map[string]string
	Identity    map[string]bool
	Generated   map[string]string // Stored expressions contribute base-row cells.
	Expressions map[string]string // All generated expressions can affect indexes.
	OnUpdate    map[string]bool
	Virtual     map[string]bool
	Unknown     []string
	Parent      string
	Cascade     bool
}

// Index preserves declared or observed index facts and their origin.
// Constraints are aliases inferred from the key layout and FK column pairs.
type Index struct {
	Name             string   `json:"name" yaml:"name"`
	Table            string   `json:"table" yaml:"table"`
	Keys             []string `json:"keys" yaml:"keys"`
	Stored           []string `json:"stored,omitempty" yaml:"stored,omitempty"`
	NullFiltered     bool     `json:"null_filtered" yaml:"null_filtered"`
	Managed          bool     `json:"managed" yaml:"managed"`
	ObservedUnique   *bool    `json:"observed_unique,omitempty" yaml:"observed_unique,omitempty"`
	PredicateUnknown bool     `json:"predicate_unknown,omitempty" yaml:"predicate_unknown,omitempty"`
	Constraints      []string `json:"inferred_constraint_selectors,omitempty" yaml:"inferred_constraint_selectors,omitempty"`
	Origin           string   `json:"origin" yaml:"origin"`
}
type mutationCountForeignKey struct {
	Table    string
	Position int
	catalogmodel.ForeignKey
}

// IndexObservation uses canonical snake_case JSON fields while
// retaining compatibility with the earlier probe DTO's NullFiltered spelling.
type IndexObservation struct {
	Table        string   `json:"table" yaml:"table"`
	Name         string   `json:"name" yaml:"name"`
	Type         string   `json:"type" yaml:"type"`
	State        string   `json:"state" yaml:"state"`
	Unique       bool     `json:"unique" yaml:"unique"`
	NullFiltered bool     `json:"null_filtered" yaml:"null_filtered"`
	Managed      bool     `json:"managed" yaml:"managed"`
	Columns      []string `json:"columns" yaml:"columns"`
	Stored       []string `json:"stored" yaml:"stored"`
}

func newMutationCountSchema(ddl string) (*mutationCountSchemaModel, error) {
	adapted, queues, err := prepareMutationCountDDL(ddl)
	if err != nil {
		return nil, err
	}
	c, err := catalogmodel.Build("schema.sql", adapted)
	if err != nil {
		return nil, err
	}
	return modelFromCatalog(c, ddl, adapted, queues)
}

// Keep the source digest tied to the original bytes even when the queue
// adapter rewrote a statement for parsing.
func modelFromCatalog(c *catalogmodel.Catalog, ddl, adapted string, queues map[token.Pos]bool) (*mutationCountSchemaModel, error) {
	for name, idx := range c.Indexes {
		for _, key := range idx.Keys {
			if key.Expression != "" {
				return nil, fmt.Errorf("index %s: expression key accounting is unsupported", name)
			}
		}
	}
	ddls, err := catalogmodel.ParseScript("schema.sql", adapted)
	if err != nil {
		return nil, err
	}
	s := &mutationCountSchemaModel{
		Tables: map[string]*mutationCountTableModel{}, Indexes: map[string][]Index{},
		DeclaredIndexUnique: map[string]bool{},
		SourceSHA256:        fmt.Sprintf("%x", sha256.Sum256([]byte(ddl))), IndexSource: "ddl_declared_only",
	}
	decls := mutationTableDecls(ddls, queues)
	// Read all write facts from the same final tables as the FK layouts.
	// Sort them so shared selectors and DDL predictions stay deterministic.
	for _, name := range slices.Sorted(maps.Keys(c.Tables)) {
		t := c.Tables[name]
		key := strings.ToLower(name)
		if s.Tables[key] != nil {
			return nil, fmt.Errorf("ambiguous table spelling %q", name)
		}
		if decls[name] == nil {
			return nil, fmt.Errorf("missing write declaration for table %s", name)
		}
		m, err := mutationTableFromCatalog(t, decls[name])
		if err != nil {
			return nil, err
		}
		s.Tables[key] = m
		if placement := t.Interleave; placement != nil {
			m.Parent = placement.Parent
			m.Cascade = placement.Enforced && placement.DeleteAction == string(ast.OnDeleteCascade)
		}
		for pos, fk := range t.ForeignKeys {
			s.ForeignKeys = append(s.ForeignKeys, mutationCountForeignKey{Table: name, Position: pos, ForeignKey: fk})
		}
	}
	for _, idx := range c.Indexes {
		i := Index{
			Name: idx.Name.String(), Table: idx.TableName.String(), Origin: "ddl",
			Stored: slices.Clone(idx.StoredColumns), NullFiltered: idx.NullFiltered,
			PredicateUnknown: idx.PredicateSQL != "",
		}
		if idx.InterleaveIn != "" {
			if t := s.Tables[strings.ToLower(i.Table)]; t != nil {
				t.Unknown = append(t.Unknown, "interleaved_index_delete_policy")
			}
		}
		for _, k := range idx.Keys {
			i.Keys = append(i.Keys, k.Name)
		}
		s.Indexes[strings.ToLower(i.Table)] = append(s.Indexes[strings.ToLower(i.Table)], i)
	}
	// Keep the declaration that actually took effect. Catalog ignores
	// duplicate IF NOT EXISTS statements, and cannot resolve differently
	// cased names consistently across index DDL. Ambiguous entries stay
	// ineligible for the exact-sum rule until their catalog entry is dropped.
	declarations := make(map[string]*ast.CreateIndex)
	for _, n := range ddls {
		switch n := n.(type) {
		case *ast.CreateIndex:
			name := mutationPathName(n.Name)
			if _, exists := declarations[name]; exists {
				continue
			}
			declarations[name] = n
			for prior := range declarations {
				if prior != name && strings.EqualFold(prior, name) {
					declarations[prior] = nil
					declarations[name] = nil
				}
			}
		case *ast.DropIndex:
			name := mutationPathName(n.Name)
			delete(declarations, name)
			for prior := range declarations {
				if strings.EqualFold(prior, name) {
					declarations[prior] = nil
				}
			}
		case *ast.CreateSearchIndex:
			if t := s.Tables[strings.ToLower(mutationPathName(n.TableName))]; t != nil {
				t.Unknown = append(t.Unknown, "search_index_accounting")
			}
		case *ast.CreateVectorIndex:
			if t := s.Tables[strings.ToLower(n.TableName.Name)]; t != nil {
				t.Unknown = append(t.Unknown, "vector_index_accounting")
			}
		}
	}
	for name, declaration := range declarations {
		if declaration != nil {
			s.DeclaredIndexUnique[name] = declaration.Unique
		}
	}
	for k := range s.Indexes {
		sort.Slice(s.Indexes[k], func(i, j int) bool { return s.Indexes[k][i].Name < s.Indexes[k][j].Name })
	}
	s.backing = s.predictBackingIndexes()
	return s, nil
}

// Keep only the declaration facts missing from catalogmodel.Column. In
// particular, GeneratedSQL alone cannot distinguish an identity from a
// generated expression, or a virtual column from a stored one.
type mutationTableDecl struct {
	columns map[string]*ast.ColumnDef
	queue   bool
	altered bool
}

func mutationTableDecls(ddls []ast.DDL, queues map[token.Pos]bool) map[string]*mutationTableDecl {
	decls := make(map[string]*mutationTableDecl)
	rename := func(old, next string) {
		d := decls[old]
		delete(decls, old)
		d.altered = true
		decls[next] = d
	}
	// The catalog already validated the script. Keep the same exact table
	// names and case-insensitive column lookups until the final name check.
	for _, stmt := range ddls {
		switch n := stmt.(type) {
		case *ast.CreateTable:
			name := mutationPathName(n.Name)
			if decls[name] != nil { // CREATE IF NOT EXISTS
				continue
			}
			d := &mutationTableDecl{columns: make(map[string]*ast.ColumnDef), queue: queues[n.Create]}
			for _, col := range n.Columns {
				d.columns[strings.ToLower(col.Name.Name)] = col
			}
			decls[name] = d
		case *ast.DropTable:
			delete(decls, mutationPathName(n.Name))
		case *ast.RenameTable:
			for _, pair := range n.Tos {
				rename(pair.Old.Name, pair.New.Name)
			}
		case *ast.AlterTable:
			name := catalogmodel.ObjectNameFromPath(n.Name)
			d := decls[name.String()]
			switch alt := n.TableAlteration.(type) {
			case *ast.AddTableConstraint, *ast.DropConstraint,
				*ast.AddRowDeletionPolicy, *ast.ReplaceRowDeletionPolicy, *ast.DropRowDeletionPolicy,
				*ast.SetOnDelete, *ast.SetInterleaveIn:
				// Placement and FK facts come from the final catalog.
				// TTL adds no synchronous write to this commit.
				continue
			case *ast.RenameTo:
				old := name.String()
				name.Parts[len(name.Parts)-1] = alt.Name.Name
				rename(old, name.String())
				continue
			case *ast.AddColumn:
				k := strings.ToLower(alt.Column.Name.Name)
				if d.columns[k] != nil { // ADD COLUMN IF NOT EXISTS
					continue
				}
				d.columns[k] = alt.Column
			case *ast.DropColumn:
				delete(d.columns, strings.ToLower(alt.Name.Name))
			}
			d.altered = true
		}
	}
	return decls
}

func mutationTableFromCatalog(t *catalogmodel.Table, d *mutationTableDecl) (*mutationCountTableModel, error) {
	m := &mutationCountTableModel{
		Table: t, Defaults: map[string]string{}, Identity: map[string]bool{},
		Generated: map[string]string{}, Expressions: map[string]string{},
		OnUpdate: map[string]bool{}, Virtual: map[string]bool{},
	}
	for _, col := range t.Columns {
		k := strings.ToLower(col.Name)
		if col.DefaultSQL != "" {
			m.Defaults[k] = col.DefaultSQL
		}
		if col.OnUpdateSQL != "" {
			m.OnUpdate[k] = true
		}
		// A synthesized rowid wins over a later ADD COLUMN IF NOT EXISTS
		// with the same name, even though no CREATE column declared it.
		if col.Hidden && col.PrimaryKey && strings.HasPrefix(col.GeneratedSQL, "GENERATED BY DEFAULT AS IDENTITY") {
			m.Identity[k] = true
			m.Unknown = append(m.Unknown, "implicit_identity_primary_key")
			continue
		}
		def := d.columns[k]
		if def == nil {
			return nil, fmt.Errorf("missing write declaration for column %s.%s", t.Name, col.Name)
		}
		switch v := def.DefaultSemantics.(type) {
		case *ast.GeneratedColumnExpr:
			m.Expressions[k] = col.GeneratedSQL
			if v.Stored != token.InvalidPos {
				m.Generated[k] = col.GeneratedSQL
			} else {
				m.Virtual[k] = true
			}
		case *ast.IdentityColumn:
			m.Identity[k] = true
			m.Unknown = append(m.Unknown, "identity_generation")
		}
	}
	if d.queue {
		if err := markMutationQueue(m); err != nil {
			return nil, fmt.Errorf("queue %s: %w", t.Name, err)
		}
	}
	if d.altered {
		// Keep the conservative upper bound for uncalibrated ALTER histories.
		m.Unknown = append(m.Unknown, "alter_history_not_modeled")
	}
	return m, nil
}

func (s *mutationCountSchemaModel) withObservedIndexes(indexes []IndexObservation) (*mutationCountSchemaModel, error) {
	clone := *s
	clone.IndexSource = "observed_snapshot_requires_freshness_assumption"
	clone.Indexes = map[string][]Index{}
	seen := map[string]bool{}
	for _, m := range indexes {
		if m.Type == "PRIMARY_KEY" {
			continue
		}
		t := s.Tables[strings.ToLower(m.Table)]
		if t == nil {
			return nil, fmt.Errorf("snapshot index %s refers to table absent from DDL: %s", m.Name, m.Table)
		}
		if m.Type != "INDEX" || m.State != "READ_WRITE" {
			return nil, fmt.Errorf("unmodeled snapshot index %s: type=%s state=%s", m.Name, m.Type, m.State)
		}
		identity := strings.ToLower(m.Table + "." + m.Name)
		if seen[identity] {
			return nil, fmt.Errorf("duplicate snapshot index %s", m.Name)
		}
		seen[identity] = true
		for _, name := range append(slices.Clone(m.Columns), m.Stored...) {
			if col, _ := t.Table.Column(name); col == nil {
				return nil, fmt.Errorf("snapshot %s column %q absent from schema", m.Name, name)
			}
		}
		i := Index{Name: m.Name, Table: m.Table, Keys: slices.Clone(m.Columns), Stored: slices.Clone(m.Stored), NullFiltered: m.NullFiltered, Managed: m.Managed, ObservedUnique: &m.Unique, Origin: "observed_snapshot"}
		clone.Indexes[strings.ToLower(m.Table)] = append(clone.Indexes[strings.ToLower(m.Table)], i)
	}
	for key, declared := range s.Indexes {
		for _, d := range declared {
			found := false
			for n, i := range clone.Indexes[key] {
				if strings.EqualFold(d.Name, i.Name) {
					if !mutationPrefixEqual(i.Keys, d.Keys) || !mutationNameSetEqual(i.Stored, d.Stored) || i.NullFiltered != d.NullFiltered {
						return nil, fmt.Errorf("snapshot disagrees with declared index %s", d.Name)
					}
					found = true
					clone.Indexes[key][n].PredicateUnknown = d.PredicateUnknown
				}
			}
			if !found {
				return nil, fmt.Errorf("snapshot omits declared index %s", d.Name)
			}
		}
	}
	for _, fk := range s.ForeignKeys {
		clone.inferFKSelectors(fk)
	}
	return &clone, nil
}

func (s *mutationCountSchemaModel) potentialManaged(table string) (count int64, cyclic bool) {
	if s.IndexSource != "ddl_declared_only" {
		return 0, false
	}
	// Count shared predictions once. Keep a separate upper bound for
	// unresolved sides and for cycles without a successful write sample.
	count = s.backing.cyclicPrefixes[strings.ToLower(table)]
	cyclic = count > 0
	for _, idx := range s.backing.Indexes {
		if strings.EqualFold(idx.Table, table) {
			count++
		}
	}
	for _, side := range s.backing.Unresolved {
		if strings.EqualFold(side.Table, table) {
			count++
		}
	}
	return count, cyclic
}

func mutationPrimaryKeys(t *catalogmodel.Table) []string {
	var out []string
	for _, p := range t.PrimaryKey {
		out = append(out, p.Name)
	}
	return out
}
func mutationPathName(p *ast.Path) string {
	if p == nil {
		return ""
	}
	var parts []string
	for _, i := range p.Idents {
		parts = append(parts, i.Name)
	}
	return strings.Join(parts, ".")
}
func mutationIdentNames(in []*ast.Ident) []string {
	var out []string
	for _, i := range in {
		out = append(out, i.Name)
	}
	return out
}
func mutationPrefixEqual(a, b []string) bool {
	if len(a) < len(b) {
		return false
	}
	return mutationEqualNames(a[:len(b)], b)
}
func mutationEqualNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i], b[i]) {
			return false
		}
	}
	return true
}

func mutationNameSetEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	left := make([]string, len(a))
	right := make([]string, len(b))
	for i := range a {
		left[i] = strings.ToLower(a[i])
		right[i] = strings.ToLower(b[i])
	}
	slices.Sort(left)
	slices.Sort(right)
	return slices.Equal(left, right)
}

func (s *mutationCountSchemaModel) cascadeDescendants(parent string) []*mutationCountTableModel {
	var out []*mutationCountTableModel
	seen := map[string]bool{strings.ToLower(parent): true}
	queue := []string{parent}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for key, t := range s.Tables {
			if !seen[key] && t.Cascade && strings.EqualFold(t.Parent, p) {
				seen[key] = true
				out = append(out, t)
				queue = append(queue, t.Table.Name.String())
			}
		}
	}
	return out
}
