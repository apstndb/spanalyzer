package querycli

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/plancontract"
)

// Reuse the wire definitions but retain the presence of older counters.
type savedMatrix struct {
	optimizerMatrix
	Complete *bool            `json:"complete"`
	Rows     []savedMatrixRow `json:"rows"`
	versions map[string]bool
}

type savedMatrixRow struct {
	optimizerMatrixRow
	Counts  savedCounts         `json:"operator_counts"`
	Samples []savedMatrixSample `json:"samples"`
}

type savedMatrixSample struct {
	Round   int          `json:"round"`
	First   string       `json:"first"`
	Metrics savedMetrics `json:"metrics"`
}

func (c savedMatrixRow) row() savedRow {
	return savedRow{Target: c.Target, Pair: c.PairNumber, Side: c.Side, Axis: c.Axis, Variant: c.Variant, Status: c.Status, ErrorCode: c.ErrorCode,
		Requested: c.Requested, Effective: c.Effective, Matches: c.VersionMatches, Package: c.Package, EffectivePackage: c.EffectivePackage,
		Partial: c.ServerStatisticsPartial, RowsScanned: c.RowsScanned, Seeks: c.SeekCount, ResultRows: c.ResultRows,
		VersusBaseline: c.VersusBaseline, VersusFirst: c.VersusFirst, VersusPhaseZero: c.VersusPhaseZero,
		Counts: c.Counts, FullScans: c.FullScans, SpoolBuilds: c.SpoolBuilds, SpoolScans: c.SpoolScans, TreeDigest: c.OperatorTreeDigest}
}

func (r *savedInspection) matrixHeader(m *savedMatrix) error {
	if len(m.Versions) < 2 || len(m.Rows) == 0 || m.Complete == nil || !validSavedPolicy(m.RowPolicy) {
		return errSavedInput
	}
	versions, err := parseOptimizerVersions(strings.Join(m.Versions, ","))
	if err != nil || !slices.Equal(versions, m.Versions) {
		return errors.New("invalid declared optimizer versions")
	}
	m.versions = make(map[string]bool, len(versions))
	for _, version := range versions {
		m.versions[version] = true
	}
	if !*m.Complete {
		r.fail("incomplete optimizer matrix")
	}
	return nil
}

func validSavedPolicy(p *profileRowPolicy) bool {
	if p == nil {
		return true
	}
	if p.Mode != "multiset" && p.Mode != "ordered" {
		return false
	}
	seen := map[string]bool{}
	for _, column := range p.Columns {
		if strings.TrimSpace(column) == "" || seen[column] {
			return false
		}
		seen[column] = true
	}
	return true
}

// Compare only the recorded verdicts. A column rename and a change in order
// under multiset comparison can both be valid, even in a controlled matrix.
func (r *savedInspection) checkRows(policy *profileRowPolicy, check *optimizerResultCheck) error {
	if check == nil {
		return errors.New("missing recorded row comparison")
	}
	if check.Reason != "" {
		if !savedCode.MatchString(check.Reason) {
			return errSavedInput
		}
		r.fail("recorded row comparison failed")
		return nil
	}
	if check.Equal == nil || check.Ordered == nil || check.Names == nil {
		return errors.New("incomplete recorded row comparison")
	}
	if !*check.Equal || policy.ordered() && !*check.Ordered {
		r.fail("recorded rows disagree under row policy")
	}
	return nil
}

type savedCellKey struct {
	pair          int
	side, version string
}

type savedMatrixCells map[savedCellKey]*savedMatrixRow

// Pair numbers, not case IDs, identify anchors. A matrix may contain
// several instances of the same label and cells need not be in file order.
func (r *savedInspection) profileMatrix(m *savedMatrix, phase *savedPhase, original savedMatrixCells) (savedMatrixCells, error) {
	if err := r.matrixHeader(m); err != nil {
		return nil, err
	}
	cells := savedMatrixCells{}
	pairs := map[int]string{}
	mismatches := 0
	for i := range m.Rows {
		c := &m.Rows[i]
		k := savedCellKey{c.PairNumber, c.Side, c.Requested}
		if k.pair < 1 || k.side != "baseline" && k.side != "candidate" || !m.versions[k.version] || cells[k] != nil {
			return nil, errors.New("invalid or duplicate PROFILE matrix cell")
		}
		if name, ok := pairs[k.pair]; ok && name != c.Target {
			return nil, errors.New("inconsistent PROFILE target within pair")
		}
		pairs[k.pair] = c.Target
		cells[k] = c
		if c.VersionMatches != nil && !*c.VersionMatches {
			mismatches++
		}
	}
	if mismatches != m.VersionMismatches {
		return nil, errors.New("inconsistent version_mismatches")
	}
	if len(cells) != len(pairs)*len(m.Versions)*2 || original != nil && len(cells) != len(original) {
		return nil, errors.New("missing PROFILE matrix cells")
	}
	for i := range m.Rows {
		c := &m.Rows[i]
		if c.PairNumber > len(pairs) {
			return nil, errors.New("missing PROFILE pair number")
		}
		key := savedCellKey{c.PairNumber, c.Side, c.Requested}
		base := cells[savedCellKey{c.PairNumber, "baseline", c.Requested}]
		first := cells[savedCellKey{c.PairNumber, c.Side, m.Versions[0]}]
		if c.Status == "ok" && m.Rows[0].Status == "ok" && !reflect.DeepEqual(c.Schedule, m.Rows[0].Schedule) {
			return nil, errors.New("inconsistent PROFILE matrix schedules")
		}
		if c.SQLSHA256 != first.SQLSHA256 || c.ExecutionSQLSHA256 != first.ExecutionSQLSHA256 || c.Package != m.Rows[0].Package || c.Variant != first.Variant || c.Variant != base.Variant {
			return nil, errors.New("inconsistent PROFILE matrix workload")
		}
		if original != nil {
			prev := original[key]
			if prev == nil || c.Target != prev.Target || c.Status == "ok" && prev.Status == "ok" && !reflect.DeepEqual(c.Schedule, prev.Schedule) || c.SQLSHA256 != prev.SQLSHA256 || c.ExecutionSQLSHA256 != prev.ExecutionSQLSHA256 || c.Variant != prev.Variant {
				return nil, errors.New("inconsistent workload across DDL phases")
			}
		}
		if err := r.profileCell(c, phase, m.RowPolicy, first, base, original[savedCellKey{c.PairNumber, "baseline", c.Requested}], cells[savedCellKey{c.PairNumber, "candidate", c.Requested}]); err != nil {
			return nil, fmt.Errorf("pair %d, version %s, %s: %w", c.PairNumber, c.Requested, c.Side, err)
		}
	}
	return cells, nil
}

func (r *savedInspection) profileCell(c *savedMatrixRow, phase *savedPhase, policy *profileRowPolicy, first, base, anchor, candidate *savedMatrixRow) error {
	row := c.row()
	row.Policy = policy
	side := 0
	if c.Side == "candidate" {
		side = 1
	}
	var axes *profileMatrixAxes
	if phase != nil {
		row.Phase, row.PhaseKind = phase.Number, phase.Kind
		axes = &profileMatrixAxes{phase: *phase.Number}
		if phase.Package == "" || !strings.EqualFold(c.Package, phase.Package) {
			return errors.New("phase statistics package does not match request")
		}
	}
	if c.Axis != axes.axis(side) || !profilecheck.IsDigest(c.SQLSHA256) ||
		c.ExecutionSQLSHA256 != "" && !profilecheck.IsDigest(c.ExecutionSQLSHA256) ||
		c.PlanNodesSHA256 != "" && !profilecheck.IsDigest(c.PlanNodesSHA256) {
		return errors.New("invalid PROFILE axis or SQL identity")
	}
	if c.Status == "ok" && (c.ErrorCode != "" || c.OperatorTreeDigest == "") || c.Status == "skipped" {
		return errSavedInput
	}
	// A failed warmup comparison retains only the request and error.
	// Missing measurements cannot prove a version or package mismatch.
	discarded := c.Status == "comparison_error" && c.Schedule != nil && c.Schedule.Warmup > 0 && c.ResultRows == nil
	if c.Status == "capture_error" || discarded {
		if c.Samples != nil || c.Summary != nil || c.ResultRows != nil || c.RowsScanned != nil || c.Effective != nil || c.EffectivePackage != nil ||
			c.VersionMatches != nil || c.Counts != nil || c.RenderedTree != "" || c.SeekCount != nil || c.ReportingScans != 0 || len(c.Scans) > 0 ||
			c.ServerStatisticsPartial || c.PlanNodesSHA256 != "" || c.FullScans != nil || c.SpoolBuilds != nil || c.SpoolScans != nil || c.OperatorTreeDigest != "" || c.checks() != [3]*optimizerResultCheck{} {
			return errSavedInput
		}
		return r.add(row, "")
	}
	if c.Status == "ok" && c.ResultRows == nil || (c.Effective == nil) != (c.VersionMatches == nil) || c.Effective != nil && (*c.Effective == "" || *c.VersionMatches != (*c.Effective == c.Requested)) {
		return errors.New("missing result count or inconsistent version evidence")
	}
	if plancontract.OptimizerStatisticsPackagePinned(c.Package) && (c.EffectivePackage == nil || !strings.EqualFold(c.Package, *c.EffectivePackage)) {
		r.fail("statistics package mismatch")
	}
	// Standalone captures deliberately retain version drift and partial
	// statistics. Controlled axes require an exact version and full counters.
	if phase != nil && (c.VersionMatches == nil || !*c.VersionMatches || c.ServerStatisticsPartial) {
		r.fail("DDL axes require exact versions and complete statistics")
	}
	for _, ref := range []struct {
		check    *optimizerResultCheck
		other    *savedMatrixRow
		expected bool
	}{
		{c.VersusBaseline, base, c.Side == "candidate"},
		{c.VersusFirst, first, c != first},
		{c.VersusPhaseZero, anchor, anchor != nil},
	} {
		if !ref.expected {
			if ref.check != nil {
				return errors.New("unexpected row comparison anchor")
			}
			continue
		}
		if ref.check == nil && (c.Status != "ok" || ref.other.Status != "ok") {
			continue
		}
		if err := r.checkRows(policy, ref.check); err != nil {
			return err
		}
		if !reflect.DeepEqual(c.ResultRows, ref.other.ResultRows) {
			r.fail("inconsistent result counts")
		}
	}
	row.ReportingScans = &c.ReportingScans
	for _, s := range c.Scans {
		row.Scans = append(row.Scans, savedScan{Index: s.Index, Target: s.Target, Type: s.ScanType, Scanned: s.ScannedRows, Seeks: s.SeekCount})
	}
	if c.Schedule == nil && c.Samples == nil && c.Summary == nil || c.Status != "ok" && len(c.Samples) == 0 {
		return r.add(row, c.RenderedTree)
	}
	return r.matrixSamples(c, row, base.Status != "ok" || candidate.Status != "ok")
}

// Scheduled matrices repeat the first round at the top of each cell.
// Keep cross-version and cross-schema verdicts on that round only.
func (r *savedInspection) matrixSamples(c *savedMatrixRow, top savedRow, incompletePair bool) error {
	if !savedScheduleValid(c.Schedule, len(c.Samples)) || c.Summary == nil {
		return errors.New("incomplete matrix sample schedule")
	}
	if err := top.scanTotals(); err != nil {
		return err
	}
	metrics := make([]profileSample, 0, len(c.Samples))
	for i, s := range c.Samples {
		m := s.Metrics
		// An interrupted pair may have no recorded first side.
		expected := []string{"baseline", "candidate"}[i%2]
		validOrder := s.First == expected || incompletePair && s.First == ""
		if s.Round != i+1 || !validOrder || m.SQLSHA256 != c.SQLSHA256 || m.ExecutionSQLSHA256 != c.ExecutionSQLSHA256 {
			return errors.New("inconsistent matrix sample identity")
		}
		row := savedRow{Target: top.Target, Pair: top.Pair, Phase: top.Phase, PhaseKind: top.PhaseKind, Side: top.Side, Axis: top.Axis, Variant: top.Variant,
			Round: s.Round, First: s.First, Status: top.Status, ErrorCode: top.ErrorCode, Policy: top.Policy, Requested: top.Requested, Package: top.Package}
		if err := row.metrics(m); err != nil {
			return err
		}
		if row.Effective != nil {
			row.Matches = new(*row.Effective == row.Requested)
		}
		if row.Phase != nil && (row.Matches == nil || !*row.Matches || row.Partial) {
			r.fail("inconsistent DDL matrix sample")
		}
		if plancontract.OptimizerStatisticsPackagePinned(row.Package) && (row.EffectivePackage == nil || !strings.EqualFold(*row.EffectivePackage, row.Package)) {
			r.fail("sample statistics package mismatch")
		}
		if i == 0 {
			if !reflect.DeepEqual(top.RowsScanned, row.RowsScanned) || !reflect.DeepEqual(top.Counts, row.Counts) || !reflect.DeepEqual(top.Effective, row.Effective) ||
				!reflect.DeepEqual(top.EffectivePackage, row.EffectivePackage) || top.Partial != row.Partial || c.PlanNodesSHA256 != m.PlanNodesSHA256 || c.RenderedTree != m.RenderedTree ||
				len(c.Scans) != len(m.Scans) {
				return errors.New("matrix cell disagrees with first sample")
			}
			for j, scan := range c.Scans {
				if !reflect.DeepEqual(scan, m.Scans[j].Scan) {
					return errors.New("matrix scans disagree with first sample")
				}
			}
			row.Summary = savedRanges(*c.Summary)
			row.ResultRows, row.TreeDigest = top.ResultRows, top.TreeDigest
			row.VersusBaseline, row.VersusFirst, row.VersusPhaseZero = top.VersusBaseline, top.VersusFirst, top.VersusPhaseZero
			row.FullScans, row.SpoolBuilds, row.SpoolScans = top.FullScans, top.SpoolBuilds, top.SpoolScans
		}
		if err := r.add(row, m.RenderedTree); err != nil {
			return err
		}
		metrics = append(metrics, profileSample{Baseline: m.profileMetrics})
	}
	if !reflect.DeepEqual(summarizeProfileSamples(metrics).Baseline, *c.Summary) {
		return errors.New("inconsistent PROFILE sample summary")
	}
	return nil
}
