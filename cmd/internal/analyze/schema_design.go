package analyze

import (
	"fmt"
	"slices"
	"strings"

	"github.com/apstndb/spanalyzer/schema"
	"github.com/cloudspannerecosystem/memefish/token"
	googlesql "github.com/goccy/go-googlesql"
)

type indexDesignReport struct {
	Queries    []queryDesign    `json:"queries"`
	Candidates []indexCandidate `json:"candidates"`
}

type queryDesign struct {
	Ordinal             int       `json:"ordinal"`
	Equality            []keyInfo `json:"equality"`
	Range               []keyInfo `json:"range"`
	OrderBy             []keyInfo `json:"order_by"`
	GroupBy             []keyInfo `json:"group_by"`
	UnhandledPredicates int       `json:"unhandled_predicates,omitempty"`
	UnhandledOrder      bool      `json:"unhandled_order_by,omitempty"`
	UnhandledGroup      bool      `json:"unhandled_group_by,omitempty"`
	Skipped             string    `json:"skipped,omitempty"`
}

type indexCandidate struct {
	Keys                    []keyInfo        `json:"keys"`
	Implicit                []keyInfo        `json:"implicit"`
	Queries                 []int            `json:"queries"`
	StoringCandidates       []string         `json:"storing_candidates"`
	StoringCandidateQueries map[string][]int `json:"storing_candidate_queries"`
	MatchingIndexes         []string         `json:"matching_indexes,omitempty"`
	CreateIndexSQL          string           `json:"create_index_sql,omitempty"`
}

func (r *indexDesignReport) add(ordinal int, stmt *googlesql.ResolvedQueryStmt, u *columnUses) error {
	q, err := resolveDesign(stmt, u)
	if err != nil {
		return err
	}
	row := queryDesign{Ordinal: ordinal, Equality: describeKeys(q.equality), Range: describeKeys(q.ranges),
		OrderBy: describeKeys(q.order), GroupBy: describeKeys(q.group),
		UnhandledPredicates: q.unhandledPredicates, UnhandledOrder: q.unhandledOrder, UnhandledGroup: q.unhandledGroup}
	switch {
	case q.unsupported:
		row.Skipped = "unsupported_query"
	case u.scanned[""] == nil:
		row.Skipped = "forced_index"
	case q.nullOnRequired:
		row.Skipped = "null_test_on_not_null"
	default:
		row.Skipped = r.suggest(q, u, ordinal)
	}
	r.Queries = append(r.Queries, row)
	return nil
}

// Terms in the equality prefix can move within that prefix. Only ORDER BY
// imposes a direction. Grouping and range-only keys can also use a DESC PK.
type designOrder struct {
	keys    []schema.Key
	ordered int
}

// Derive key orders independently of existing indexes. Append any remaining
// group keys after sort keys rather than suggesting a second index for the
// same group in ascending order.
func (q *designQuery) orders() []designOrder {
	// A complete primary key identifies one row. Later sort terms
	// cannot break any more ties. Keep them in the reported terms and
	// account for coverage separately from the physical key order.
	pk := q.table.PrimaryKey
	keys := slices.Clone(q.equality)
	for _, k := range q.order {
		if coversPrimaryKey(keys, pk) {
			break
		}
		if !containsTerm(keys, k) {
			keys = append(keys, k)
		}
	}
	ordered := len(keys) - len(q.equality)
	group := q.group
	if coversPrimaryKey(slices.Concat(keys, group), pk) {
		// Grouping is unordered. Prefer the implicit primary key to any
		// remaining terms when each group can contain at most one row.
		group = pk
	}
	for _, k := range group {
		if !containsTerm(keys, k) {
			keys = append(keys, k)
		}
	}
	suffix := keys[len(q.equality):]
	var choices []designOrder
	for _, k := range q.ranges {
		if containsTerm(q.equality, k) || len(suffix) > 0 && sameTerm(suffix[0], k) {
			continue
		}
		// Offer an alternative range-first scan when the sort would
		// otherwise put a different key immediately after the equalities.
		choices = append(choices, designOrder{keys: slices.Concat(q.equality, []schema.Key{k})})
	}
	if len(suffix) > 0 || len(choices) == 0 && len(keys) > 0 {
		choices = append(choices, designOrder{keys: keys, ordered: ordered})
	}
	return choices
}

func coversPrimaryKey(keys, pk []schema.Key) bool {
	return len(pk) > 0 && !slices.ContainsFunc(pk, func(k schema.Key) bool { return !containsTerm(keys, k) })
}

func containsTerm(keys []schema.Key, k schema.Key) bool {
	return slices.ContainsFunc(keys, func(x schema.Key) bool { return sameTerm(x, k) })
}

func sameTerm(a, b schema.Key) bool {
	return a.Name == b.Name && a.Expression == b.Expression
}

func (o designOrder) matches(effective []schema.Key, fixed int) bool {
	if len(effective) < len(o.keys) {
		return false
	}
	// The candidate and PK each contain distinct terms. Matching the set
	// here also handles PK order differing from column declaration order.
	for _, k := range effective[:fixed] {
		if !containsTerm(o.keys[:fixed], k) {
			return false
		}
	}
	end := fixed + o.ordered
	if !slices.Equal(o.keys[fixed:end], effective[fixed:end]) {
		return false
	}
	for _, k := range effective[end:len(o.keys)] {
		if !containsTerm(o.keys[end:], k) {
			return false
		}
	}
	return true
}

// Choose the shortest declared prefix whose implicit PK suffix preserves
// all requirements. Never omit a tie-breaker just because it is in the PK.
func (o designOrder) layout(pk []schema.Key, fixed int) schema.Index {
	for n := 0; ; n++ {
		idx := schema.Index{Keys: o.keys[:n]}
		for _, k := range pk {
			if !idx.ContainsColumns(k.Name) {
				idx.Implicit = append(idx.Implicit, k)
			}
		}
		if n == len(o.keys) || o.matches(slices.Concat(idx.Keys, idx.Implicit), fixed) {
			return idx
		}
	}
}

func (r *indexDesignReport) suggest(q *designQuery, u *columnUses, ordinal int) string {
	pk := q.table.PrimaryKey
	if coversPrimaryKey(q.equality, pk) {
		return "primary_key_prefix"
	}
	if q.unresolvedPrimaryKey && len(q.equality)+len(q.ranges)+len(q.order)+len(q.group) > 0 {
		return "unresolved_primary_key_filter"
	}
	reason := "no_key"
	added := false
	// Spanner counts missing base PK columns toward the 16-key limit.
	// https://docs.cloud.google.com/spanner/quotas
	const maxKeyColumns = 16
	for _, order := range q.orders() {
		if len(order.keys) > maxKeyColumns {
			reason = "key_column_limit"
			continue
		}
		idx := order.layout(pk, len(q.equality))
		switch {
		case len(idx.Keys) == 0:
			reason = "primary_key_prefix"
			continue
		case len(idx.Keys)+len(idx.Implicit) > maxKeyColumns:
			reason = "key_column_limit"
			continue
		}
		c := r.candidate(idx, u.inspector.indexes)
		if len(c.Queries) > 0 && c.Queries[len(c.Queries)-1] == ordinal {
			continue
		}
		added = true
		c.Queries = append(c.Queries, ordinal)
		for id, name := range q.columns {
			if idx.ContainsColumns(name) {
				continue
			}
			if u.countOnly[id] && q.notNull(name) {
				continue
			}
			if !q.raw[name] && q.coveredExpression(name, idx.Keys) {
				continue
			}
			c.StoringCandidateQueries[name] = append(c.StoringCandidateQueries[name], ordinal)
		}
	}
	if added {
		return ""
	}
	return reason
}

func (q *designQuery) coveredExpression(name string, keys []schema.Key) bool {
	found := false
	for expr, col := range q.expressions {
		if name == col {
			if !containsTerm(keys, schema.Key{Expression: expr}) {
				return false
			}
			found = true
		}
	}
	return found
}

func (r *indexDesignReport) candidate(idx schema.Index, indexes []schema.Index) *indexCandidate {
	keys := describeKeys(idx.Keys)
	for i := range r.Candidates {
		if slices.Equal(r.Candidates[i].Keys, keys) {
			return &r.Candidates[i]
		}
	}
	c := indexCandidate{Keys: keys, Implicit: describeKeys(idx.Implicit),
		StoringCandidates: []string{}, StoringCandidateQueries: make(map[string][]int)}
	effective := slices.Concat(idx.Keys, idx.Implicit)
	for _, other := range indexes {
		if other.NullFiltered || other.PredicateSQL != "" || other.InterleaveIn != "" {
			continue
		}
		have := slices.Concat(other.Keys, other.Implicit)
		// Generated expressions only contain LOWER or UPPER and a column.
		// Never fold literal-bearing expressions in general overlap checks.
		if slices.EqualFunc(effective, have, func(a, b schema.Key) bool {
			return a.Desc == b.Desc && strings.EqualFold(a.Name, b.Name) && strings.EqualFold(a.Expression, b.Expression)
		}) {
			c.MatchingIndexes = append(c.MatchingIndexes, other.Name)
		}
	}
	r.Candidates = append(r.Candidates, c)
	return &r.Candidates[len(r.Candidates)-1]
}

// Draft each DDL once, after the workload's column union is complete.
func (r *indexDesignReport) finish(s schema.Snapshot, t schema.Table) {
	reserved := make(map[string]bool)
	for _, name := range slices.Concat(s.TableNames(), s.IndexNames()) {
		reserved[strings.ToLower(name)] = true
	}
	parts := strings.Split(t.Name, ".")
	for i, p := range parts {
		parts[i] = token.QuoteSQLIdent(p)
	}
	table := strings.Join(parts, ".")
	prefix := t.Name[:strings.LastIndexByte(t.Name, '.')+1]
	next := 1
	for i := range r.Candidates {
		c := &r.Candidates[i]
		for _, col := range t.Columns {
			if len(c.StoringCandidateQueries[col.Name]) > 0 {
				c.StoringCandidates = append(c.StoringCandidates, col.Name)
			}
		}
		if len(c.MatchingIndexes) > 0 {
			continue
		}
		for {
			name := fmt.Sprintf("IdxSuggested%d", next)
			next++
			if !reserved[strings.ToLower(prefix+name)] {
				c.CreateIndexSQL = c.ddl(strings.Join(append(slices.Clone(parts[:len(parts)-1]), name), "."), table)
				break
			}
		}
	}
}

func (c indexCandidate) ddl(name, table string) string {
	var parts []string
	for _, k := range c.Keys {
		var text string
		if k.Name != "" {
			text = token.QuoteSQLIdent(k.Name)
		} else {
			text = "(" + k.Expression + ")"
		}
		if k.Desc {
			text += " DESC"
		}
		parts = append(parts, text)
	}
	sql := "CREATE INDEX " + name + " ON " + table + " (" + strings.Join(parts, ", ") + ")"
	if len(c.StoringCandidates) > 0 {
		var stored []string
		for _, name := range c.StoringCandidates {
			stored = append(stored, token.QuoteSQLIdent(name))
		}
		sql += " STORING (" + strings.Join(stored, ", ") + ")"
	}
	return sql + ";"
}
