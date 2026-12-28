package querycli

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

type savedOperator struct {
	ID            int      `json:"id"`
	PlanNode      *int     `json:"plan_node,omitempty"`
	Name          string   `json:"name,omitempty"`
	HasPredicates bool     `json:"has_predicates,omitempty"`
	Predicates    []string `json:"predicates,omitempty"`
}

var (
	savedTreeRow       = regexp.MustCompile(`^\|\s*(\*?)([0-9]+)\s*\|\s*([^\n]*)`)
	savedTreePredicate = regexp.MustCompile(`^\s*([0-9]+):\s*(.+)$`)
	savedTreeAlias     = regexp.MustCompile(`^ID ([0-9]+) = plan node ([0-9]+)$`)
	// A node title can contain arbitrary SQL, identifiers and scalar values.
	// Admit known operator names only, never the rest of the title.
	savedTreeName = regexp.MustCompile(`(?i)^((?:(?:Local|Global|Distributed|Push|Broadcast|` +
		`Left|Right|Full|Outer|Inner|Semi|Anti|Cross|Hash|Stream|Merge|Minor|` +
		`Loop|Nested|Apply|Batch|Table|Index|Filter|Array|Row|Sort|Scalar|Vector|Search|Parallel|Partitioned|Recursive|Ordered|` +
		`Back|Key|Partial|Final) )*(?:Join(?: (?:Outer|(?:Anti )?Semi) Apply)?|` +
		`Apply(?: Mutations)?|Aggregate|Union(?: All| Input)?|Spool ?(?:Scan|Build)|Scan|Sort(?: Limit)?|Limit|` +
		`Compute(?: Struct)?|Serialize Result|Create Batch|KeyRangeAccumulator|Unit Relation|Subquery|Filter|Concatenate|Offset|Distinct|Window|` +
		`Array Unnest|Empty Relation|Generate Relation|Local Split Union|RowCount|MiniBatchAssign|MiniBatchKeyOrder|` +
		`Random Id Assign|Search Predicate|BloomFilterBuild|DataBlockToRow(?:Adapter)?|RowToDataBlock(?:Adapter)?))(?:\s+on\s+|\s*(?:[<(|\[]|$))`)
)

// IDs belong to the rendered tree. PROFILE can explicitly remap them to a
// sparse original node index. A shared child can appear in more than one
// branch. Do not count expanded text rows as physical operators.
func savedOperators(tree string, include bool) ([]savedOperator, error) {
	var ops []savedOperator
	ids := map[int]int{}
	inPredicates := false
	owner := -1
	for line := range strings.SplitSeq(tree, "\n") {
		line = strings.TrimRight(line, "\r")
		if m := savedTreeRow.FindStringSubmatch(line); m != nil {
			id, err := strconv.Atoi(m[2])
			if err != nil {
				return nil, errSavedInput
			}
			title := strings.TrimLeft(m[3], " \t|+-")
			if strings.HasPrefix(title, "[") {
				if _, after, ok := strings.Cut(title, "]"); ok {
					title = strings.TrimSpace(after)
				}
			}
			// Match the whole title up to the known annotation delimiters.
			// A future "Hash Join Wrapper" must not become "Hash Join".
			name := ""
			if match := savedTreeName.FindStringSubmatch(title); match != nil {
				name = match[1]
			}
			if pos, ok := ids[id]; ok {
				if ops[pos].Name != name || ops[pos].HasPredicates != (m[1] == "*") {
					return nil, errors.New("conflicting rendered operator IDs")
				}
				continue
			}
			ids[id] = len(ops)
			ops = append(ops, savedOperator{ID: id, Name: name, HasPredicates: m[1] == "*"})
			continue
		}
		if line == "Predicates(identified by ID):" {
			inPredicates = true
			owner = -1
			continue
		}
		if m := savedTreeAlias.FindStringSubmatch(line); m != nil {
			id, e1 := strconv.Atoi(m[1])
			node, e2 := strconv.Atoi(m[2])
			if e1 != nil || e2 != nil {
				return nil, errSavedInput
			}
			if pos, ok := ids[id]; ok {
				if ops[pos].PlanNode != nil {
					return nil, errors.New("duplicate rendered node mapping")
				}
				ops[pos].PlanNode = &node
			}
		}
		if !inPredicates {
			continue
		}
		var text string
		if m := savedTreePredicate.FindStringSubmatch(line); m != nil {
			id, err := strconv.Atoi(m[1])
			pos, ok := ids[id]
			if err != nil || !ok || !ops[pos].HasPredicates {
				return nil, errors.New("unreferenced rendered predicate")
			}
			owner, text = pos, m[2]
		} else if owner >= 0 && strings.HasPrefix(line, "  ") {
			text = strings.TrimSpace(line)
		} else {
			inPredicates = false
		}
		if include && text != "" {
			ops[owner].Predicates = append(ops[owner].Predicates, text)
		}
	}
	if len(ops) == 0 {
		return nil, errors.New("unrecognized rendered tree")
	}
	return ops, nil
}

func savedCell(s string) string {
	// An existing backslash immediately before a table delimiter cannot
	// cancel the escape inserted by operatorCell.
	return operatorCell(strings.ReplaceAll(s, `\`, `\\`))
}

func savedValue[T any](v *T) string {
	if v == nil {
		return "-"
	}
	return savedCell(fmt.Sprint(*v))
}

// The historical distributed_cross_apply counter omitted Distributed
// Outer Apply. Preserve the producer's total and show differing display
// names alongside it. A name alone cannot establish a physical family.
func (c savedCounts) writeJoinNames(dst *strings.Builder, ordinal int) {
	byName, _ := c["by_display_name"].(map[string]int)
	groups := make(map[string][]string)
	totals := make(map[string]int)
	for name, n := range byName {
		words := strings.Fields(strings.ToLower(strings.ReplaceAll(name, "·", " ")))
		if len(words) == 0 {
			continue
		}
		if last := words[len(words)-1]; last != "apply" && last != "join" {
			continue
		}
		family := physicalOperatorFamily(&spannerpb.PlanNode{DisplayName: name})
		groups[family] = append(groups[family], fmt.Sprintf("%s=%d", name, n))
		totals[family] += n
	}
	for _, family := range slices.Sorted(maps.Keys(groups)) {
		counter := "-"
		if n, ok := c[family].(int); ok {
			if n == totals[family] {
				continue
			}
			counter = savedCell(fmt.Sprintf("%s=%d", family, n))
		}
		names := groups[family]
		slices.Sort(names)
		fmt.Fprintf(dst, "| %d | %s | %s |\n", ordinal, counter, savedCell(strings.Join(names, ", ")))
	}
}

func (r savedInspection) markdown(w io.Writer) error {
	var b strings.Builder
	fmt.Fprintf(&b, "## Saved %s\n\nThis view uses recorded evidence only. The original plans and row comparisons were not replayed. A dash means unavailable.\n\n", savedCell(r.Source))
	if m := r.Measurement; m != nil {
		fmt.Fprintf(&b, "Measurement %s (%s), %d µs wall time, timing use %s.\n\n", savedCell(m.Status), savedCell(m.Purpose), m.WallUS, savedCell(m.TimingUse))
	}
	for _, issue := range r.Issues {
		fmt.Fprintf(&b, "- %s\n", savedCell(issue))
	}
	if r.MetadataOnly {
		b.WriteString("\nMetadata only. The measurement receipt contains no comparisons. Use the JSON written to standard output by profile compare.\n")
	} else if len(r.Rows) > 0 {
		b.WriteString("\n| # | Target | Pair | Phase | Side | Axis | Variant | Round | First | Status |\n|---:|---|---:|---|---|---|---|---:|---|---|\n")
		var operators, scans, checks, counters, rewrites, ranges, displayNames strings.Builder
		counters.WriteString("\n### Optimizer versions and measurements\n\n| # | Requested | Effective | Version matches | Requested package | Effective package | Rows scanned | Seeks | Reporting scans | Result rows |\n|---:|---|---|---|---|---|---:|---:|---:|---:|\n")
		for i, row := range r.Rows {
			n := i + 1
			phase := ""
			if row.Phase != nil {
				phase = fmt.Sprintf("%d %s", *row.Phase, row.PhaseKind)
			}
			status := strings.TrimSpace(row.Status + " " + row.ErrorCode)
			if row.Reused {
				status += " (replayed)"
			}
			if s := row.Summary; s != nil {
				writeRange := func(label string, x profileStatSummary) {
					fmt.Fprintf(&ranges, "| %d | %s | %d | %d | %d | %s | %s | %s | %s |\n", n, label, x.Valid, x.Missing, x.Invalid, savedValue(x.Min), savedValue(x.Median), savedValue(x.Max), savedValue(x.P95))
				}
				writeRange("Rows scanned", s.RowsScanned)
				writeRange("CPU (ms)", s.CPUTimeMS)
			}
			if row.Partial {
				status += " partial since restart"
			}
			fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n",
				n, savedCell(row.Target), savedOrdinal(row.Pair), savedCell(phase), savedCell(row.Side), savedCell(row.Axis),
				savedCell(row.Variant), savedOrdinal(row.Round), savedCell(row.First), savedCell(status))
			fmt.Fprintf(&counters, "| %d | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n",
				n, savedCell(row.Requested), savedValue(row.Effective), savedValue(row.Matches), savedCell(row.Package),
				savedValue(row.EffectivePackage), savedCell(metricText(row.RowsScanned)), savedValue(row.Seeks),
				savedValue(row.ReportingScans), savedValue(row.ResultRows))
			for _, s := range row.Scans {
				fmt.Fprintf(&scans, "| %d | %d | %s | %s | %s | %s | %s |\n", n, s.Index, savedCell(s.Target), savedCell(s.Type), savedValue(s.Full), savedCell(metricText(s.Scanned)), savedCell(metricText(s.Seeks)))
			}
			for _, op := range row.Operators {
				fmt.Fprintf(&operators, "| %d | %d | %s | %s | %t | %s |\n", n, op.ID, savedValue(op.PlanNode), savedCell(op.Name), op.HasPredicates, savedCell(strings.Join(op.Predicates, " / ")))
			}
			if r.Source == "profile_rewrites" && row.Side != "baseline" {
				fmt.Fprintf(&rewrites, "| %d | %s | %s | %s |\n", n, savedCell(row.Policy.label("")), savedValue(row.RewriteMatches), savedValue(row.SameOptimizer))
			}
			for j, c := range []*optimizerResultCheck{row.VersusBaseline, row.VersusFirst, row.VersusPhaseZero} {
				if c == nil {
					continue
				}
				policy := "multiset (default)"
				if row.Policy != nil {
					policy = row.Policy.label("")
				}
				fmt.Fprintf(&checks, "| %d | %s | %s | %s | %s | %s | %s |\n", n, []string{"Baseline", "First version", "Phase zero"}[j], savedCell(policy), savedValue(c.Equal), savedValue(c.Ordered), savedValue(c.Names), savedCell(c.Reason))
			}
		}
		b.WriteString(counters.String())
		if ranges.Len() > 0 {
			b.WriteString("\n### Measured rounds by side\n\nEach row refers to the first round for that side and covers every measured round. Replayed samples reuse the original observations.\n\n| # | Metric | Valid | Missing | Invalid | Min | Median | Max | P95 |\n|---:|---|---:|---:|---:|---:|---:|---:|---:|\n")
			b.WriteString(ranges.String())
		}
		b.WriteString("\n### Recorded operators\n\n| # | Reported scans | Full scans | Full scan targets | Hash Aggregate | Stream Aggregate | Join and Apply counts | SpoolBuild | SpoolScan | Other counts |\n|---:|---:|---:|---|---:|---:|---|---:|---:|---|\n")
		for i, row := range r.Rows {
			count := func(name string) string {
				if n, ok := row.Counts[name].(int); ok {
					return strconv.Itoa(n)
				}
				return "-"
			}
			var joins, other []string
			knownJoins, knownOther := false, false
			full := "-"
			if names, ok := row.Counts["full_scans"].([]string); ok {
				full = "none"
				if len(names) > 0 {
					labels := make([]string, len(names))
					for j, name := range names {
						labels[j] = savedCell(name)
						if name == "" {
							labels[j] = "(unnamed)"
						}
					}
					full = strings.Join(labels, ", ")
				}
			}
			for key, value := range row.Counts {
				n, ok := value.(int)
				if !ok {
					continue
				}
				switch key {
				case "scan_count", "hash_aggregate", "stream_aggregate", "spool_build", "spool_scan":
					continue
				}
				label := fmt.Sprintf("%s=%d", key, n)
				if strings.Contains(key, "join") || strings.Contains(key, "apply") {
					knownJoins = true
					if n > 0 {
						joins = append(joins, label)
					}
				} else {
					knownOther = true
					if n > 0 || key == "table_scan" || key == "index_scan" || key == "batch_scan" {
						other = append(other, label)
					}
				}
			}
			row.Counts.writeJoinNames(&displayNames, i+1)
			if knownJoins && len(joins) == 0 {
				joins = append(joins, "none recorded")
			}
			if knownOther && len(other) == 0 {
				other = append(other, "none recorded")
			}
			slices.Sort(joins)
			slices.Sort(other)
			fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n", i+1, count("scan_count"), savedValue(row.FullScans), full, count("hash_aggregate"), count("stream_aggregate"), savedCell(strings.Join(joins, ", ")), savedValue(row.SpoolBuilds), savedValue(row.SpoolScans), savedCell(strings.Join(other, ", ")))
		}
		if displayNames.Len() > 0 {
			b.WriteString("\n### Reference Join and Apply display names\n\nThese recorded display names are references only. The matching counter is absent or differs from the visible name total. Do not add these nodes to the reported counts.\n\n| # | Reported counter | Display names |\n|---:|---|---|\n")
			b.WriteString(displayNames.String())
		}
		if rewrites.Len() > 0 {
			b.WriteString("\n### Recorded rewrite checks\n\n| # | Policy | Matches baseline | Same effective optimizer |\n|---:|---|---|---|\n")
			b.WriteString(rewrites.String())
		}
		if checks.Len() > 0 {
			b.WriteString("\n### Recorded row checks\n\n| # | Compared with | Policy | Multiset equal | Ordered equal | Column names equal | Mismatch |\n|---:|---|---|---|---|---|---|\n")
			b.WriteString(checks.String())
		}
		if scans.Len() > 0 {
			b.WriteString("\n### Recorded scans\n\n| # | Plan node | Target | Type | Full scan | Rows scanned | Seeks |\n|---:|---:|---|---|---|---:|---:|\n")
			b.WriteString(scans.String())
		}
		if operators.Len() > 0 {
			b.WriteString("\n### Rendered operators\n\n| # | Rendered ID | Remapped plan node | Operator | References predicates | Predicate text (opt-in) |\n|---:|---:|---:|---|---|---|\n")
			b.WriteString(operators.String())
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func savedOrdinal(n int) string {
	if n == 0 {
		return "-"
	}
	return strconv.Itoa(n)
}
