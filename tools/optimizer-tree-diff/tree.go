package main

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/apstndb/spannerplan/plantree"
	"github.com/apstndb/spannerplan/stats"
)

type node = plantree.PlanTreeNode

// These fields can change without changing the access target. Show their
// differences explicitly alongside the owner instead of splitting the tree.
var attributes = []struct{ key, label string }{
	{"seekable_key_size", "k"},
	{"scan_method", "method"},
	{"Full scan", "full"},
}

func (c capture) metadata(n *node) map[string]any {
	return c.plan.GetNodeByIndex(n.ID).GetMetadata().AsMap()
}

func (c capture) identity(n *node) map[string]any {
	m := c.metadata(n)
	delete(m, "subquery_cluster_node") // Local plan-node ID.
	for _, a := range attributes {
		// Unknown metadata types must not turn into a silently matched pair.
		if _, ok := m[a.key].(string); ok {
			delete(m, a.key)
		}
	}
	return m
}

// Match ordered occurrences only. A change in predicates, seek width or
// counters can be shown in place. A different access target, ambiguous role,
// or DAG reuse calls for two independent trees, never a join on node IDs.
func comparableTrees(a, b capture) bool {
	left, right := make(map[int32]bool), make(map[int32]bool)
	var match func(*node, *node) bool
	match = func(x, y *node) bool {
		if left[x.ID] || right[y.ID] || x.DisplayName != y.DisplayName ||
			x.LinkType != y.LinkType || x.Text != y.Text || len(x.Children) != len(y.Children) ||
			!reflect.DeepEqual(a.identity(x), b.identity(y)) {
			return false
		}
		left[x.ID], right[y.ID] = true, true
		seen := make(map[string]bool)
		for i, child := range x.Children {
			if seen[child.Text] || !match(child, y.Children[i]) {
				return false
			}
			seen[child.Text] = true
		}
		return true
	}
	return match(a.root, b.root)
}

type counter struct {
	name  string
	value func(*stats.ExecutionStats) string
}

var counters = []counter{
	{"Read", func(s *stats.ExecutionStats) string { return s.ScannedRows.Total }},
	{"Seek", func(s *stats.ExecutionStats) string { return s.SeekCount.Total }},
	{"Deleted", func(s *stats.ExecutionStats) string { return s.DeletedRows.Total }},
	{"Filtered", func(s *stats.ExecutionStats) string { return s.FilteredRows.Total }},
	{"Rows", func(s *stats.ExecutionStats) string { return s.Rows.Total }},
	{"Exec", func(s *stats.ExecutionStats) string { return s.ExecutionSummary.NumExecutions }},
	{"Passes", func(s *stats.ExecutionStats) string { return s.HashJoinExtraBuildPasses.Total }},
}

func selectCounters(mode, selection string) ([]counter, error) {
	if mode == "PLAN" && selection == "" {
		return nil, nil
	}
	if mode != "PROFILE" {
		return nil, fmt.Errorf("choose PLAN without counters or PROFILE")
	}
	if selection == "" {
		return counters[:3], nil
	}
	var result []counter
	for _, name := range strings.Split(selection, ",") {
		i := slices.IndexFunc(counters, func(c counter) bool {
			return strings.EqualFold(c.name, strings.TrimSpace(name))
		})
		if i < 0 {
			return nil, fmt.Errorf("unknown counter %q", name)
		}
		if slices.ContainsFunc(result, func(c counter) bool { return c.name == counters[i].name }) {
			return nil, fmt.Errorf("duplicate counter %q", name)
		}
		result = append(result, counters[i])
	}
	return result, nil
}

// Keep totals as strings. Large counters can exceed float64 precision.
func count(s string) string {
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return s
	}
	var b strings.Builder
	for i, digit := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(digit)
	}
	return b.String()
}

func transition(x, y string) string {
	if x == y {
		return x
	}
	if x == "" {
		x = "absent"
	}
	if y == "" {
		y = "absent"
	}
	return x + " -> " + y
}

func predicates(n *node) []string {
	var out []string
	for _, p := range n.Predicates {
		out = append(out, p.Type+"  "+p.Description)
	}
	return out
}

// Predicates can be repeated. Cancel common occurrences without reporting
// changes just because two conjuncts were listed in a different order.
func difference(left, right []string) []string {
	common := make(map[string]int, len(right))
	for _, p := range right {
		common[p]++
	}
	var result []string
	for _, p := range left {
		if common[p] > 0 {
			common[p]--
		} else {
			result = append(result, p)
		}
	}
	return result
}

func fields(a, b capture, x, y *node, metrics []counter) []string {
	var result []string
	am := a.metadata(x)
	var bm map[string]any
	if y != nil {
		bm = b.metadata(y)
	}
	for _, attr := range attributes {
		l, ok := am[attr.key].(string)
		r, _ := bm[attr.key].(string)
		switch {
		case y == nil && ok:
			result = append(result, attr.label+" "+l)
		case y != nil && l != r:
			result = append(result, attr.label+" "+transition(l, r))
		}
	}
	for _, m := range metrics {
		value := count(m.value(&x.ExecutionStats))
		if y != nil {
			value = transition(value, count(m.value(&y.ExecutionStats)))
		}
		if value != "" {
			result = append(result, m.name+" "+value)
		}
	}
	return result
}

func draw(out *strings.Builder, a, b capture, metrics []counter) {
	// Keep the layout independent of the terminal's ambiguous-width setting.
	// Only the scaffolding is ASCII. Operator names and SQL stay untouched.
	const branch, last = "|-- ", "`-- "
	var visit func(*node, *node, string, string, bool)
	visit = func(x, y *node, prefix, edge string, elided bool) {
		id := fmt.Sprintf("#%d", x.ID)
		if elided {
			id = "... " + id
		}
		values := fields(a, b, x, y, metrics)
		old, next := predicates(x), []string(nil)
		if y != nil {
			if y.ID != x.ID {
				id += fmt.Sprintf("->#%d", y.ID)
			}
			next = predicates(y)
			old, next = difference(old, next), difference(next, old)
		}
		// Never hide an operator in two independent trees. Only elide
		// matched unary context without a role, change or selected counter.
		if y != nil && len(x.Children) == 1 && x.LinkType == "" && len(values)+len(old)+len(next) == 0 {
			visit(x.Children[0], y.Children[0], prefix, edge, true)
			return
		}
		fmt.Fprintf(out, "%s%s%s %s", prefix, edge, id, x.Text)
		for _, v := range values {
			fmt.Fprintf(out, "  %s", v)
		}
		out.WriteByte('\n')
		switch edge {
		case branch:
			prefix += "|   "
		case last:
			prefix += "    "
		}
		sign := "  "
		if y != nil {
			sign = "- "
		}
		for _, p := range old {
			fmt.Fprintf(out, "%s%s%s\n", prefix, sign, p)
		}
		for _, p := range next {
			fmt.Fprintf(out, "%s+ %s\n", prefix, p)
		}
		for i, child := range x.Children {
			var other *node
			if y != nil {
				other = y.Children[i]
			}
			connector := branch
			if i == len(x.Children)-1 {
				connector = last
			}
			visit(child, other, prefix, connector, false)
		}
	}
	visit(a.root, b.root, "", "", false)
}
