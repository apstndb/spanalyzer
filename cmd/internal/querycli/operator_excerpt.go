package querycli

import (
	"fmt"
	"io"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"
)

// Keep the excerpt independent of the optional rendered tree. Labels and
// identifiers can contain table delimiters, line breaks and backticks.
type operatorExcerpt struct {
	target, version, status string
	counts                  *operatorCounts
	scanned                 *structpb.Value
	partial                 bool
}

func validOperatorOutput(output string) bool {
	return output == "json" || output == "markdown" || output == "md"
}

func operatorCell(s string) string {
	if s == "" {
		return "-"
	}
	return extractionCode(strings.ReplaceAll(s, "|", `\|`))
}

func metricText(v *structpb.Value) string {
	if s := matrixText(v); s != nil {
		return *s
	}
	return ""
}

func renderOperatorExcerpt(w io.Writer, rows []operatorExcerpt) error {
	var out strings.Builder
	out.WriteString("## Physical operators\n\nThe Scans column totals table and index nodes. The batchScan column counts batch inputs separately. Rows scanned is a server counter. A dash means unavailable. See JSON for full results, warnings and diagnostics.\n\n")
	out.WriteString("| Target | Version | Status | Rows scanned | Scans | tableScan | indexScan | batchScan | Full scan targets | Distributed Cross Apply | Hash Aggregate | Stream Aggregate | SpoolBuild | SpoolScan |\n|---|---|---|---:|---:|---:|---:|---:|---|---:|---:|---:|---:|---:|\n")
	for _, r := range rows {
		status := r.status
		if r.partial {
			status = strings.TrimSpace(status + " partial since restart")
		}
		fmt.Fprintf(&out, "| %s | %s | %s | %s |", operatorCell(r.target), operatorCell(r.version), operatorCell(status), operatorCell(metricText(r.scanned)))
		if r.counts == nil {
			out.WriteString(" - | - | - | - | - | - | - | - | - | - |\n")
			continue
		}
		c := r.counts
		names := make([]string, len(c.FullScans))
		for i, name := range c.FullScans {
			names[i] = operatorCell(name)
			if name == "" {
				names[i] = "(unnamed)"
			}
		}
		full := "none"
		if len(names) > 0 {
			full = strings.Join(names, ", ")
		}
		fmt.Fprintf(&out, " %d | %d | %d | %d | %s | %d | %d | %d | %d | %d |\n",
			c.ScanCount, c.TableScan, c.IndexScan, c.BatchScan, full, c.DistributedCrossApply, c.HashAggregate, c.StreamAggregate, c.SpoolBuild, c.SpoolScan)
	}
	if len(rows) == 0 {
		out.WriteString("\nNo operator measurements. See the JSON report for other observations.\n")
	}
	out.WriteByte('\n')
	_, err := io.WriteString(w, out.String())
	return err
}

// Keep opt-in comparison rules visible even when the JSON is not saved.
func (p *profileRowPolicy) label(target string) string {
	if p == nil {
		return target
	}
	text := "rows=" + p.Mode
	for _, column := range p.Columns {
		text += fmt.Sprintf(" unordered=%q", column)
	}
	return strings.TrimSpace(text + " " + target)
}

func variantLabel(target, variant string) string {
	if variant == "" {
		return target
	}
	return target + " variant " + variant
}

func matrixOperators(m *optimizerMatrix) []operatorExcerpt {
	var rows []operatorExcerpt
	for _, r := range m.Rows {
		version := "requested " + r.Requested
		if r.Effective != nil {
			version += " / effective " + *r.Effective
		}
		status := strings.TrimSpace(r.Status + " " + r.ErrorCode)
		for _, check := range r.checks() {
			if check != nil && check.Reason != "" {
				status += " " + check.Reason
			}
		}
		side := r.Side
		if r.Axis != "" {
			side = r.Axis
		}
		target := strings.TrimSpace(variantLabel(r.Target, r.Variant) + " " + side)
		if r.PairNumber > 0 {
			target = fmt.Sprintf("pair %d %s", r.PairNumber, target)
		}
		if len(r.Samples) > 0 {
			for _, s := range r.Samples {
				op := operatorMeasurement(fmt.Sprintf("%s round %d", m.RowPolicy.label(target), s.Round), status, s.Metrics)
				op.version = version
				rows = append(rows, op)
			}
			continue
		}
		rows = append(rows, operatorExcerpt{target: m.RowPolicy.label(target), version: version, status: status,
			counts: r.OperatorCounts, scanned: r.RowsScanned, partial: r.ServerStatisticsPartial})
	}
	return rows
}

func writeProfileExcerpt(w io.Writer, report any) error {
	rows, err := profileOperatorRows("", report)
	if err != nil {
		return err
	}
	if batch, ok := report.(profileBatchComparison); ok {
		if err := writeAxisScans(w, batch.DDLPhases); err != nil {
			return err
		}
	}
	return renderOperatorExcerpt(w, rows)
}

// The scan table is a projection of complete observations only. Keep the
// detailed rows (including failed cells) even when no comparison is valid.
func writeAxisScans(w io.Writer, phases *profilePhaseReport) error {
	if phases == nil || !phases.Complete || len(phases.Phases) != 2 || phases.Phases[0].OptimizerMatrix == nil {
		return nil
	}
	type cells struct {
		target string
		scans  [4]string
	}
	var order []axisAnchor
	grid := make(map[axisAnchor]*cells)
	for i, phase := range phases.Phases {
		m := phase.OptimizerMatrix
		if m == nil || !m.Complete {
			return nil
		}
		for _, row := range m.Rows {
			key := axisAnchor{row.PairNumber, row.Requested}
			if grid[key] == nil {
				order = append(order, key)
				grid[key] = &cells{target: variantLabel(row.Target, row.Variant)}
			}
			index := 2 * i
			if row.Side == "candidate" {
				index++
			}
			grid[key].scans[index] = metricText(row.RowsScanned)
		}
	}
	var b strings.Builder
	b.WriteString("## Rows scanned by optimizer version\n\nEach row shares a phase 0 baseline. Phase 1 includes fresh statistics. A dash means the counter was unavailable.\n\n")
	if rows := phases.Phases[0].OptimizerMatrix.Rows; len(rows) > 0 && rows[0].Schedule != nil {
		b.WriteString("The scan table shows the first measured round. See JSON for all measured samples and summaries.\n\n")
	}
	b.WriteString("| Pair | Target | Version | Baseline | SQL only | DDL only | SQL and DDL |\n|---:|---|---:|---:|---:|---:|---:|\n")
	for _, key := range order {
		c := grid[key]
		fmt.Fprintf(&b, "| %d | %s | %s |", key.pair, operatorCell(c.target), operatorCell(key.version))
		for _, v := range c.scans {
			fmt.Fprintf(&b, " %s |", operatorCell(v))
		}
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	_, err := io.WriteString(w, b.String())
	return err
}

func operatorMeasurement(name, status string, m profileMetrics) operatorExcerpt {
	return operatorExcerpt{target: strings.TrimSpace(name), version: metricText(m.OptimizerVersion), status: status,
		counts: m.OperatorCounts, scanned: m.RowsScanned, partial: m.ServerStatisticsPartial}
}

// Scheduled comparisons repeat their first sample at top level. Emit each
// measurement once, retaining the fixture, schema, phase and round labels.
func comparisonOperators(prefix string, p profileComparison) []operatorExcerpt {
	label := prefix + p.RowPolicy.label(variantLabel(p.CaseID, p.Variant))
	if p.InputPair > 0 {
		label += fmt.Sprintf(" pair %d", p.InputPair)
	}
	if p.Axis != "" {
		label += " " + p.Axis
	}
	if len(p.Samples) == 0 {
		return []operatorExcerpt{operatorMeasurement(label+" baseline", "", p.Baseline),
			operatorMeasurement(label+" candidate", "", p.Candidate)}
	}
	var rows []operatorExcerpt
	for _, s := range p.Samples {
		round := fmt.Sprintf("%s round %d ", label, s.Round)
		rows = append(rows, operatorMeasurement(round+"baseline", "", s.Baseline), operatorMeasurement(round+"candidate", "", s.Candidate))
	}
	return rows
}

func profileOperatorRows(prefix string, report any) ([]operatorExcerpt, error) {
	var rows []operatorExcerpt
	switch r := report.(type) {
	case profileFixtureMatrixReport:
		for _, fixture := range r.Fixtures {
			nested, err := profileOperatorRows(fmt.Sprintf("%sfixture %d ", prefix, fixture.Ordinal), fixture.Report)
			if err != nil {
				return nil, err
			}
			rows = append(rows, nested...)
		}
	case profileSchemaMatrixReport:
		for i, batch := range r.Candidates {
			rows = append(rows, batchOperators(fmt.Sprintf("%sschema %d ", prefix, i+1), batch)...)
		}
	case profileBatchComparison:
		rows = batchOperators(prefix, r)
	case profileComparison:
		rows = comparisonOperators(prefix, r)
	default:
		return nil, fmt.Errorf("unsupported PROFILE report %T", report)
	}
	return rows, nil
}

func excerptStatus(status, code, reason string) string {
	return strings.TrimSpace(strings.TrimSpace(status+" "+code) + " " + reason)
}

func batchOperators(prefix string, r profileBatchComparison) []operatorExcerpt {
	var rows []operatorExcerpt
	switch {
	case r.OptimizerMatrix != nil:
		rows = matrixOperators(r.OptimizerMatrix)
		for i := range rows {
			rows[i].target = prefix + rows[i].target
		}
	case r.DDLPhases != nil:
		for _, phase := range r.DDLPhases.Phases {
			label := fmt.Sprintf("%sphase %d %s ", prefix, phase.Number, phase.Kind)
			if phase.OptimizerMatrix != nil {
				details := matrixOperators(phase.OptimizerMatrix)
				for i := range details {
					details[i].target = label + details[i].target
				}
				rows = append(rows, details...)
			}
			for _, c := range phase.Comparisons {
				rows = append(rows, comparisonOperators(label, c)...)
			}
			if phase.Status != "ok" || (phase.OptimizerMatrix == nil && len(phase.Comparisons) == 0) {
				if phase.FailedPair > 0 {
					label += fmt.Sprintf("pair %d %s", phase.FailedPair, phase.FailedAxis)
				}
				rows = append(rows, operatorExcerpt{target: strings.TrimSpace(label), version: phase.FailedVersion, status: excerptStatus(phase.Status, phase.ErrorCode, phase.ComparisonReason)})
			}
		}
	case r.Rewrites != nil:
		q := r.Rewrites
		add := func(name string, c rewriteCapture, reason string) {
			m := profileMetrics{}
			if c.Metrics != nil {
				m = *c.Metrics
			}
			rows = append(rows, operatorMeasurement(prefix+q.RowPolicy.label(q.CaseID)+" "+name, excerptStatus(c.Status, c.ErrorCode, reason), m))
		}
		add("baseline", q.Baseline, "")
		var reason string
		if q.Stable != nil && !*q.Stable {
			reason = "baseline_unstable"
		}
		add("baseline repeat", q.BaselineRepeat, reason)
		for _, v := range q.Variants {
			add(v.Name, v.rewriteCapture, v.Reason)
		}
	default:
		for _, c := range r.Comparisons {
			rows = append(rows, comparisonOperators(prefix, c)...)
		}
	}
	return rows
}
