package mutationcount

import (
	"fmt"
	"slices"
	"strings"
)

// MaxMutationsPerCommit is the mutation-only ceiling used by this model.
// See https://docs.cloud.google.com/spanner/quotas.
const MaxMutationsPerCommit int64 = 80_000

// UpdateBudgetReport describes separate existing-row updates on distinct keys.
// The estimates assume a successful commit with no other writes.
type UpdateBudgetReport struct {
	Table            string                 `json:"table" yaml:"table"`
	PrimaryKey       []string               `json:"primary_key" yaml:"primary_key"`
	Excluded         []ExcludedUpdateColumn `json:"excluded,omitempty" yaml:"excluded,omitempty"`
	MutationLimit    int64                  `json:"mutation_limit" yaml:"mutation_limit"`
	LimitSource      string                 `json:"limit_source" yaml:"limit_source"`
	IndexSource      string                 `json:"index_source" yaml:"index_source"`
	ByteLimitChecked bool                   `json:"commit_size_limit_checked" yaml:"commit_size_limit_checked"`
	Updates          []UpdateBudget         `json:"updates" yaml:"updates"`
}

// ExcludedUpdateColumn explains why a column is not a direct update target.
type ExcludedUpdateColumn struct {
	Column string `json:"column" yaml:"column"`
	Reason string `json:"reason" yaml:"reason"`
}

// UpdateBudget charges one full primary key and the whole set of written
// columns. Indexes includes only potentially affected layouts.
type UpdateBudget struct {
	Columns         []string          `json:"columns" yaml:"columns"`
	StoredGenerated []string          `json:"stored_generated,omitempty" yaml:"stored_generated,omitempty"`
	OnUpdate        []string          `json:"on_update,omitempty" yaml:"on_update,omitempty"`
	Base            Interval          `json:"base" yaml:"base"`
	Indexes         []UpdateIndexCost `json:"indexes,omitempty" yaml:"indexes,omitempty"`
	DML             UpdateCost        `json:"dml" yaml:"dml"`
	Mutation        UpdateCost        `json:"mutation" yaml:"mutation"`
	Uncertainties   []string          `json:"uncertainties,omitempty" yaml:"uncertainties,omitempty"`
}

// UpdateIndexCost identifies a declared or observed index by name and
// a predicted FK layout by columns only.
type UpdateIndexCost struct {
	Name         string   `json:"name,omitempty" yaml:"name,omitempty"`
	Keys         []string `json:"keys" yaml:"keys"`
	Origin       string   `json:"origin" yaml:"origin"`
	NullFiltered bool     `json:"null_filtered" yaml:"null_filtered"`
	Managed      bool     `json:"managed" yaml:"managed"`
	Count        Interval `json:"count" yaml:"count"`
}

// UpdateCost keeps conditional STORED scenarios separate from the bounds.
// IfStoredWritten assumes one write of every affected generated cell and,
// for Mutation API writes, a second write of the primary key. The presence
// of this scenario never makes an unknown upper bound finite.
type UpdateCost struct {
	UpdateCapacity  `yaml:",inline"`
	IfStoredWritten *UpdateCapacity `json:"if_stored_written,omitempty" yaml:"if_stored_written,omitempty"`
}

// UpdateCapacity divides the mutation limit by each endpoint of PerRow,
// rounding down. RowsAtLowerCost is an optimistic ceiling. RowsAtUpperCost
// fits the mutation budget under this model, and is nil if unbounded.
// Neither number checks commit size, deadlines or contention.
type UpdateCapacity struct {
	PerRow          Interval `json:"per_row" yaml:"per_row"`
	RowsAtLowerCost *int64   `json:"rows_at_lower_cost" yaml:"rows_at_lower_cost"`
	RowsAtUpperCost *int64   `json:"rows_at_upper_cost" yaml:"rows_at_upper_cost"`
}

func updateCapacity(count Interval, limit int64) UpdateCapacity {
	out := UpdateCapacity{PerRow: count}
	if !count.Overflow && count.Lower > 0 {
		n := limit / count.Lower
		out.RowsAtLowerCost = &n
	}
	if !count.Overflow && count.Upper != nil && *count.Upper > 0 {
		n := limit / *count.Upper
		out.RowsAtUpperCost = &n
	}
	return out
}

// UpdateBudgets estimates DML and Mutation API [lower, upper] per-row costs and
// mutation-only row ceilings for existing-row full-PK updates with distinct keys
// against limit (such as MaxMutationsPerCommit). Empty columns inspect each non-key
// writable column alone. Explicit columns model one combined update.
// Unmodeled features and unbounded stored/ON UPDATE totals leave upper bounds nil.
// Validate separate IfStoredWritten scenarios against actual CommitStats.
func (a *Analyzer) UpdateBudgets(table string, columns []string, limit int64) (UpdateBudgetReport, error) {
	var out UpdateBudgetReport
	if limit < 1 || limit > MaxMutationsPerCommit {
		return out, fmt.Errorf("mutation limit must be between 1 and %d", MaxMutationsPerCommit)
	}
	t := a.schema.Tables[strings.ToLower(table)]
	if t == nil || t.Queue {
		return out, fmt.Errorf("unknown update table %q", table)
	}
	out = UpdateBudgetReport{Table: t.Table.Name.String(), PrimaryKey: mutationPrimaryKeys(t.Table),
		MutationLimit: limit, LimitSource: "https://docs.cloud.google.com/spanner/quotas", IndexSource: a.schema.IndexSource, Updates: []UpdateBudget{}}
	requested := make(map[string]bool, len(columns))
	for _, name := range columns {
		c, _ := t.Table.Column(name)
		if c == nil {
			return UpdateBudgetReport{}, fmt.Errorf("unknown update column %q on %s", name, out.Table)
		}
		key := strings.ToLower(c.Name)
		if requested[key] {
			return UpdateBudgetReport{}, fmt.Errorf("duplicate update column %q", name)
		}
		requested[key] = true
	}
	var set []string
	for _, col := range t.Table.Columns {
		k := strings.ToLower(col.Name)
		var reason string
		switch {
		case mutationContainsFold(out.PrimaryKey, col.Name):
			reason = "primary_key"
		case t.Identity[k]:
			reason = "identity_not_modeled"
		case t.Expressions[k] != "":
			reason = "generated"
		}
		if reason != "" {
			if requested[k] {
				return UpdateBudgetReport{}, fmt.Errorf("update budget unavailable for %s.%s (%s)", out.Table, col.Name, reason)
			}
			out.Excluded = append(out.Excluded, ExcludedUpdateColumn{Column: col.Name, Reason: reason})
			continue
		}
		if len(columns) == 0 {
			out.Updates = append(out.Updates, a.schema.updateBudget(t, []string{col.Name}, limit))
		} else if requested[k] {
			set = append(set, col.Name)
		}
	}
	if len(set) > 0 {
		out.Updates = append(out.Updates, a.schema.updateBudget(t, set, limit))
	}
	return out, nil
}

func (s *mutationCountSchemaModel) updateBudget(t *mutationCountTableModel, columns []string, limit int64) UpdateBudget {
	pk := mutationPrimaryKeys(t.Table)
	key := strings.ToLower(t.Table.Name.String())
	op := mutationCountOperation{Kind: "update", Columns: append(slices.Clone(pk), columns...)}
	touched := mutationTouchedColumns(t, op, true)
	b := UpdateBudget{Columns: columns}
	b.Base = mutationBaseWriteCost(t, op, "bounds", true, touched, &Estimate{})
	for _, c := range t.Table.Columns {
		k := strings.ToLower(c.Name)
		if !touched[k] {
			continue
		}
		switch {
		case t.Generated[k] != "":
			b.StoredGenerated = append(b.StoredGenerated, c.Name)
		case t.OnUpdate[k] && !mutationContainsFold(columns, c.Name):
			b.OnUpdate = append(b.OnUpdate, c.Name)
		}
	}
	b.Uncertainties = append(b.Uncertainties, t.Unknown...)
	if len(b.StoredGenerated) > 0 {
		b.Uncertainties = append(b.Uncertainties, "generated_update_dependency_not_evaluated")
	}
	if len(b.OnUpdate) > 0 {
		b.Uncertainties = append(b.Uncertainties, "on_update_expression")
	}
	effects := mutationFixed(0)
	if len(t.Unknown) > 0 {
		effects.Upper = nil
	}
	w := indexWrite{table: t, touched: touched}
	add := func(i Index) {
		q := w.effect(i, true, "bounds", s.DeclaredIndexUnique, op)
		if q.exact() && q.Lower == 0 {
			return
		}
		effects = mutationAdd(effects, q)
		b.Indexes = append(b.Indexes, UpdateIndexCost{Name: i.Name, Keys: slices.Clone(i.Keys), Origin: i.Origin, NullFiltered: i.NullFiltered, Managed: i.Managed, Count: q})
		if i.PredicateUnknown {
			b.Uncertainties = append(b.Uncertainties, "index_predicate_not_evaluated:"+i.Name)
		}
		if !q.exact() {
			b.Uncertainties = append(b.Uncertainties, "index_values_or_membership")
		}
		if i.Origin == "predicted_fk" {
			b.Uncertainties = append(b.Uncertainties, "managed_fk_indexes_not_reconciled")
		}
	}
	for _, i := range s.Indexes[key] {
		add(i)
	}
	if s.IndexSource == "ddl_declared_only" {
		for _, i := range s.backing.Indexes {
			if strings.EqualFold(i.Table, t.Table.Name.String()) {
				add(Index{Origin: "predicted_fk", Keys: i.Keys, NullFiltered: i.NullFiltered, Managed: true})
			}
		}
		for _, u := range s.backing.Unresolved {
			if strings.EqualFold(u.Table, t.Table.Name.String()) {
				b.Uncertainties = append(b.Uncertainties, "unresolved_fk_layout:"+u.Reason)
				effects.Upper = nil
			}
		}
		if s.backing.cyclicPrefixes[key] > 0 {
			b.Uncertainties = append(b.Uncertainties, "cyclic_pk_permutation")
			effects.Upper = nil
		}
	}
	slices.Sort(b.Uncertainties)
	b.Uncertainties = slices.Compact(b.Uncertainties)
	// Allocate independent bounds so editing one channel cannot change the other.
	b.DML.UpdateCapacity = updateCapacity(mutationAdd(b.Base, effects), limit)
	b.Mutation.UpdateCapacity = updateCapacity(mutationAdd(b.Base, effects), limit)
	// A potentially changed generated PK invalidates the existing-key scenario.
	keyInputChanged := slices.ContainsFunc(pk, func(name string) bool { return touched[strings.ToLower(name)] })
	if len(b.StoredGenerated) > 0 && len(b.OnUpdate) == 0 && effects.Upper != nil && !keyInputChanged {
		cells := int64(len(op.Columns) + len(b.StoredGenerated))
		dml := updateCapacity(mutationAdd(mutationFixed(cells), effects), limit)
		api := updateCapacity(mutationAdd(mutationFixed(cells+int64(len(pk))), effects), limit)
		b.DML.IfStoredWritten = &dml
		b.Mutation.IfStoredWritten = &api
	}
	return b
}
