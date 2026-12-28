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

type savedBatch struct {
	profileBatchComparison
	RewriteData *savedRewrites    `json:"rewrites"`
	Matrix      *savedMatrix      `json:"optimizer_matrix"`
	Phases      *savedPhases      `json:"ddl_phases"`
	Comparisons []savedComparison `json:"comparisons"`
}

type savedPhases struct {
	profilePhaseReport
	Complete *bool        `json:"complete"`
	Phases   []savedPhase `json:"phases"`
}

type savedPhase struct {
	profilePhase
	Number      *int              `json:"number"`
	Matrix      *savedMatrix      `json:"optimizer_matrix"`
	Comparisons []savedComparison `json:"comparisons"`
}

type savedComparison struct {
	profileComparisonFields
	ResultRows *int          `json:"result_rows"`
	Baseline   savedMetrics  `json:"baseline"`
	Candidate  savedMetrics  `json:"candidate"`
	Samples    []savedSample `json:"samples"`
}

type savedMetrics struct {
	profileMetrics
	Counts savedCounts `json:"operator_counts"`
}

type savedSample struct {
	profileSample
	Baseline  savedMetrics `json:"baseline"`
	Candidate savedMetrics `json:"candidate"`
}

type savedContext struct {
	phase, initial *savedPhase
	settings       [2]*profileOptimizerReceipt
	packages       [2]string
	schedule       *profileSchedule
	reused         bool
}

func (r *savedInspection) profile(data []byte) error {
	var b savedBatch
	if decodeStrictJSON(data, &b) != nil || b.Version != "v1alpha1" || (b.RewriteData != nil) != (b.Mode == "rewrites") ||
		(b.Matrix != nil) != (b.Mode == optimizerMatrixMode) || (b.Phases != nil) != (b.Mode == "ddl_phases") {
		return errSavedInput
	}
	if err := r.measurement(b.Measurement); err != nil {
		return err
	}
	if b.RewriteData != nil {
		if b.Schedule != nil || len(b.Comparisons) != 0 || b.Schemas != nil || len(b.MutationScenarios) != 0 {
			return errSavedInput
		}
		return r.rewrites(&b)
	}
	if b.Matrix != nil || b.Phases != nil {
		if b.Schedule != nil || len(b.Comparisons) != 0 || b.Schemas != nil || b.Optimizer != nil || len(b.MutationScenarios) > 0 {
			return errSavedInput
		}
		if b.Matrix != nil {
			r.Source = "profile_optimizer_matrix"
			_, err := r.profileMatrix(b.Matrix, nil, nil)
			return err
		}
		r.Source = "profile_ddl_phases"
		return r.phases(b.Phases)
	}
	if b.Mode != "" && b.Mode != profileSchemaPairMode || (b.Schemas != nil) != (b.Mode == profileSchemaPairMode) {
		return errSavedInput
	}
	r.Source = "profile_batch"
	ctx := savedContext{schedule: b.Schedule, settings: [2]*profileOptimizerReceipt{b.Optimizer, b.Optimizer}}
	if b.Schemas != nil {
		ctx.packages = [2]string{b.Schemas.Baseline.StatisticsPackage, b.Schemas.Candidate.StatisticsPackage}
	} else if b.Fixture != nil {
		ctx.packages = [2]string{b.Fixture.StatisticsPackage, b.Fixture.StatisticsPackage}
	}
	ctx.reused = b.BaselineCapture != nil && b.BaselineCapture.Mode == profileBaselineReused
	return r.comparisons(b.Comparisons, ctx)
}

func (r *savedInspection) phases(doc *savedPhases) error {
	if len(doc.Phases) < 2 || doc.Complete == nil {
		return errSavedInput
	}
	if !*doc.Complete {
		r.fail("incomplete DDL phases")
	}
	first := &doc.Phases[0]
	if first.Kind != "baseline" && first.Kind != "before_analyze" {
		return errSavedInput
	}
	axes := first.Matrix != nil || len(first.Comparisons) > 0 && first.Comparisons[0].Axis != ""
	if axes && (len(doc.Phases) != 2 || first.Kind != "baseline" || doc.Phases[1].Kind != "additive_ddl") {
		return errors.New("invalid comparison axes")
	}
	packages := map[string]bool{}
	var original savedMatrixCells
	for i := range doc.Phases {
		p := &doc.Phases[i]
		if p.Number == nil || *p.Number != i || i > 0 && p.Kind != "analyze_only" && p.Kind != "additive_ddl" || p.Matrix != nil && len(p.Comparisons) > 0 {
			return errSavedInput
		}
		if p.Status == "" || p.FailedPair < 0 {
			return errSavedInput
		}
		for _, token := range []string{p.Status, p.ErrorCode, p.ComparisonReason, p.FailedAxis, p.FailedVersion} {
			if token != "" && !savedCode.MatchString(token) {
				return errSavedInput
			}
		}
		if p.Status == "ok" && (p.FailedPair != 0 || p.ErrorCode != "" || p.ComparisonReason != "" || p.FailedAxis != "" || p.FailedVersion != "") {
			return errors.New("successful phase has conflicting failure details")
		}
		if p.Status != "ok" {
			label := fmt.Sprintf("phase %d", i)
			if p.FailedPair > 0 {
				label += fmt.Sprintf(" pair %d", p.FailedPair)
			}
			if p.FailedAxis != "" {
				label += " " + p.FailedAxis
			}
			if p.FailedVersion != "" {
				label += " version " + p.FailedVersion
			}
			r.fail(label + " " + excerptStatus(p.Status, p.ErrorCode, p.ComparisonReason))
			if p.Matrix == nil && len(p.Comparisons) == 0 {
				continue
			}
		}
		if p.Statements != p.Confirmed || p.Statements < 0 {
			r.fail("incomplete phase DDL")
		}
		pkg := strings.ToLower(p.Package)
		if p.Kind != "before_analyze" && (pkg == "" || packages[pkg]) {
			return errors.New("missing or repeated phase statistics package")
		}
		packages[pkg] = true
		if s := p.SeedCheck; s != nil {
			if !s.UnchangedAfterWorkload || s.ExpectedRowsMatched != nil && !*s.ExpectedRowsMatched || first.SeedCheck != nil && (s.Rows != first.SeedCheck.Rows || s.RowsSHA256 != first.SeedCheck.RowsSHA256) {
				r.fail("phase seed check failed")
			}
		}
		if (p.Matrix != nil) != (first.Matrix != nil) || !reflect.DeepEqual(p.Schedule, first.Schedule) || p.Matrix != nil && p.Schedule != nil {
			return errors.New("inconsistent DDL report shape")
		}
		if p.Matrix != nil {
			if !slices.Equal(p.Matrix.Versions, first.Matrix.Versions) || !reflect.DeepEqual(p.Matrix.RowPolicy, first.Matrix.RowPolicy) || p.Optimizer != nil {
				return errors.New("inconsistent DDL optimizer versions or row policy")
			}
			cells, err := r.profileMatrix(p.Matrix, p, original)
			if err != nil {
				return fmt.Errorf("phase %d: %w", i, err)
			}
			if i == 0 {
				original = cells
			}
			continue
		}
		n := len(first.Comparisons)
		if axes && i > 0 {
			n *= 2
		}
		if len(p.Comparisons) != n {
			return errors.New("incomplete DDL phase comparisons")
		}
		// Later comparisons reuse the baseline from phase zero, including
		// the optimizer package actually requested on the original schema.
		ctx := savedContext{
			phase: p, initial: first, schedule: p.Schedule, reused: i > 0,
			settings: [2]*profileOptimizerReceipt{first.Optimizer, p.Optimizer}, packages: [2]string{first.Package, p.Package},
		}
		if err := r.comparisons(p.Comparisons, ctx); err != nil {
			return fmt.Errorf("phase %d: %w", i, err)
		}
	}
	return nil
}

func (r *savedInspection) comparisons(cs []savedComparison, ctx savedContext) error {
	if len(cs) == 0 {
		return errors.New("no recorded PROFILE comparisons")
	}
	for i, c := range cs {
		if !validSavedPolicy(c.RowPolicy) || c.ResultRows == nil || c.DistinctRows < 0 || c.DistinctRows > *c.ResultRows {
			return errSavedInput
		}
		pair := i + 1
		if ctx.phase != nil {
			if ctx.initial.Comparisons[0].Axis != "" {
				n, axis := axisPosition(*ctx.phase.Number, pair)
				if c.InputPair != n || c.Axis != axis {
					return errors.New("invalid or missing DDL comparison axis")
				}
				pair = n
			} else if c.Axis != "" || (c.InputPair != 0 && c.InputPair != pair) || c.Variant != "" && c.InputPair == 0 {
				return errSavedInput
			}
			anchor := ctx.initial.Comparisons[pair-1]
			if c.CaseID != anchor.CaseID || c.InputPair != anchor.InputPair || c.Variant != anchor.Variant ||
				!reflect.DeepEqual(c.RowPolicy, anchor.RowPolicy) || !samePhaseBaseline(c, anchor) {
				return errors.New("inconsistent phase-zero comparison anchor")
			}
			if !validPhaseCandidate(c, anchor, *ctx.phase.Number) {
				return errors.New("inconsistent phase candidate SQL")
			}
			if !reflect.DeepEqual(c.ResultRows, anchor.ResultRows) {
				r.fail("inconsistent result counts across DDL phases")
			}
		} else if c.Axis != "" || c.InputPair != 0 || c.Variant != "" {
			return errSavedInput
		}
		if err := r.comparison(c, pair, ctx); err != nil {
			return fmt.Errorf("pair %d: %w", pair, err)
		}
	}
	return nil
}

// DDL-only holds SQL constant. Combined cells run the SQL-only
// candidate. In a cumulative comparison only the original SQL must run
// before the schema changes, so there is no phase-zero candidate to check.
func validPhaseCandidate(c, anchor savedComparison, phase int) bool {
	var want savedMetrics
	switch {
	case c.Axis == "ddl_only", c.Axis == "" && phase == 0:
		want = anchor.Baseline
	case c.Axis == "sql_and_ddl":
		want = anchor.Candidate
	default:
		return true
	}
	return c.Candidate.SQLSHA256 == want.SQLSHA256 && c.Candidate.ExecutionSQLSHA256 == want.ExecutionSQLSHA256
}

// Every replayed round must point to the corresponding recorded baseline.
// A matching top-level projection only accounts for the first round.
func samePhaseBaseline(c, anchor savedComparison) bool {
	if len(c.Samples) != len(anchor.Samples) || !reflect.DeepEqual(c.Baseline, anchor.Baseline) {
		return false
	}
	for i, s := range c.Samples {
		if !reflect.DeepEqual(s.Baseline, anchor.Samples[i].Baseline) {
			return false
		}
	}
	return true
}

func (r *savedInspection) comparison(c savedComparison, pair int, ctx savedContext) error {
	switch c.StatementKind {
	case "query":
		if c.Equivalence != "result_rows" || c.AffectedRows != nil {
			return errSavedInput
		}
	case "dml":
		if ctx.phase != nil || c.RowPolicy != nil || c.AffectedRows == nil || *c.AffectedRows < 0 || (c.Equivalence != "affected_row_count_only" && c.Equivalence != "returned_rows_and_affected_row_count") {
			return errSavedInput
		}
	default:
		return errSavedInput
	}
	if c.Equivalence == "affected_row_count_only" {
		if c.ResultMultisetEqual != nil || c.OrderedEqual != nil || c.ColumnNamesEqual != nil || *c.ResultRows != 0 {
			return errSavedInput
		}
	} else if err := r.checkRows(c.RowPolicy, &optimizerResultCheck{Equal: c.ResultMultisetEqual, Ordered: c.OrderedEqual, Names: c.ColumnNamesEqual}); err != nil {
		return err
	}
	if ctx.schedule == nil {
		if len(c.Samples) != 0 || c.SampleSummary != nil {
			return errSavedInput
		}
		return r.sample(c, pair, ctx, savedSample{profileSample: profileSample{OrderedEqual: c.OrderedEqual}, Baseline: c.Baseline, Candidate: c.Candidate})
	}
	if !savedScheduleValid(ctx.schedule, len(c.Samples)) || c.SampleSummary == nil || c.SampleSummary.MeasuredRounds != len(c.Samples) {
		return errors.New("incomplete scheduled comparison")
	}
	first := c.Samples[0]
	if !reflect.DeepEqual(first.Baseline, c.Baseline) || !reflect.DeepEqual(first.Candidate, c.Candidate) || !reflect.DeepEqual(first.OrderedEqual, c.OrderedEqual) {
		return errors.New("top-level metrics differ from first sample")
	}
	metrics := make([]profileSample, 0, len(c.Samples))
	for i, s := range c.Samples {
		expected := []string{"baseline", "candidate"}[i%2]
		if ctx.reused {
			expected = ""
		}
		if s.Round != i+1 || s.First != expected || (s.OrderedEqual == nil) != (c.OrderedEqual == nil) ||
			s.Baseline.SQLSHA256 != c.Baseline.SQLSHA256 || s.Candidate.SQLSHA256 != c.Candidate.SQLSHA256 ||
			s.Baseline.ExecutionSQLSHA256 != c.Baseline.ExecutionSQLSHA256 || s.Candidate.ExecutionSQLSHA256 != c.Candidate.ExecutionSQLSHA256 {
			return errors.New("inconsistent scheduled comparison")
		}
		if c.RowPolicy.ordered() && !*s.OrderedEqual {
			r.fail("recorded sample order mismatch")
		}
		metrics = append(metrics, profileSample{Baseline: s.Baseline.profileMetrics, Candidate: s.Candidate.profileMetrics})
		if err := r.sample(c, pair, ctx, s); err != nil {
			return err
		}
	}
	actual := summarizeProfileSamples(metrics)
	if ctx.reused {
		actual.TimingOverlap = profileTimingOverlap{}
		actual.TimingOverlapOmitted = "reused_baseline"
	}
	if !reflect.DeepEqual(actual, c.SampleSummary) {
		return errors.New("inconsistent sample statistics")
	}
	return nil
}

func (r *savedInspection) sample(c savedComparison, pair int, ctx savedContext, s savedSample) error {
	for side, m := range []savedMetrics{s.Baseline, s.Candidate} {
		row := savedRow{Target: c.CaseID, Pair: pair, Side: []string{"baseline", "candidate"}[side], Axis: c.Axis, Variant: c.Variant, Status: "ok", Policy: c.RowPolicy, Round: s.Round, First: s.First, ResultRows: c.ResultRows}
		if err := row.metrics(m); err != nil {
			return err
		}
		row.Reused = ctx.reused && side == 0
		if s.Round == 1 && c.SampleSummary != nil {
			if side == 0 {
				row.Summary = savedRanges(c.SampleSummary.Baseline)
			} else {
				row.Summary = savedRanges(c.SampleSummary.Candidate)
			}
		}
		if side == 1 && c.ResultMultisetEqual != nil {
			row.VersusBaseline = &optimizerResultCheck{Equal: c.ResultMultisetEqual, Ordered: s.OrderedEqual, Names: c.ColumnNamesEqual}
		}
		if p := ctx.phase; p != nil {
			row.Phase, row.PhaseKind = p.Number, p.Kind
		}
		if c.Axis != "" && (row.Partial || row.Effective == nil || *row.Effective != metricText(c.Baseline.OptimizerVersion)) {
			r.fail("DDL axes require matching versions and complete statistics")
		}
		if err := r.checkOptimizer(&row, ctx.settings[side], ctx.packages[side]); err != nil {
			return err
		}
		if err := r.add(row, m.RenderedTree); err != nil {
			return err
		}
	}
	return nil
}

func savedScheduleValid(schedule *profileSchedule, n int) bool {
	return schedule != nil && n > 0 && schedule.Warmup >= 0 && schedule.Order == profileAlternatingOrder && schedule.Repeat == n
}

func (row *savedRow) metrics(m savedMetrics) error {
	if !profilecheck.IsDigest(m.SQLSHA256) || m.ExecutionSQLSHA256 != "" && !profilecheck.IsDigest(m.ExecutionSQLSHA256) ||
		m.PlanNodesSHA256 != "" && !profilecheck.IsDigest(m.PlanNodesSHA256) || m.Scans == nil {
		return errors.New("incomplete PROFILE metrics")
	}
	row.Partial = m.ServerStatisticsPartial
	row.RowsScanned = m.RowsScanned
	row.Counts = m.Counts
	row.Effective = matrixText(m.OptimizerVersion)
	row.EffectivePackage = matrixText(m.OptimizerStatisticsPackage)
	if m.OptimizerVersion != nil && row.Effective == nil || m.OptimizerStatisticsPackage != nil && row.EffectivePackage == nil {
		return errors.New("invalid optimizer metrics")
	}
	if restart := m.StatisticsSinceLastRestart; restart != nil && (restart.GetBoolValue() || restart.GetStringValue() == "true") != row.Partial {
		return errors.New("conflicting PROFILE restart evidence")
	}
	row.ReportingScans = new(int)
	for _, scan := range m.Scans {
		item := savedScan{Index: scan.Index, Target: scan.Target, Type: scan.ScanType, Scanned: scan.ScannedRows, Seeks: scan.SeekCount}
		if scan.Access != nil {
			item.Full = &scan.Access.FullScan
		}
		if scan.SeekCount != nil {
			(*row.ReportingScans)++
		}
		row.Scans = append(row.Scans, item)
	}

	return nil
}

func (r *savedInspection) checkOptimizer(row *savedRow, settings *profileOptimizerReceipt, pkg string) error {
	if settings != nil {
		row.Requested = settings.Requested.Version
		row.Package = settings.Requested.StatisticsPackage
		for _, setting := range []struct {
			global string
			local  *string
		}{{settings.Effective.Version, row.Effective}, {settings.Effective.StatisticsPackage, row.EffectivePackage}} {
			switch setting.global {
			case "", "not_recorded", "mixed", profileStatisticsPackagePerDatabase:
			default:
				if setting.local == nil || !strings.EqualFold(*setting.local, setting.global) {
					r.fail("effective setting disagrees with optimizer receipt")
				}
			}
		}
	}
	if pkg != "" {
		if row.Package != profileStatisticsPackagePerDatabase && plancontract.OptimizerStatisticsPackagePinned(row.Package) && !strings.EqualFold(row.Package, pkg) {
			r.fail("inconsistent requested package")
		}
		row.Package = pkg
	}
	if row.Package == profileStatisticsPackagePerDatabase {
		return errors.New("missing per-database statistics package")
	}
	if plancontract.OptimizerStatisticsPackagePinned(row.Package) && (row.EffectivePackage == nil || !strings.EqualFold(row.Package, *row.EffectivePackage)) {
		r.fail("statistics package mismatch")
	}
	if plancontract.OptimizerVersionPinned(row.Requested) && row.Effective != nil {
		row.Matches = new(strings.EqualFold(*row.Effective, row.Requested))
		if !*row.Matches {
			r.fail("pinned optimizer version mismatch")
		}
	}
	return nil
}
