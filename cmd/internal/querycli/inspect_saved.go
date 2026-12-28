package querycli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/plancontract"
	"google.golang.org/protobuf/types/known/structpb"
)

type savedInspectOptions struct {
	target     string
	versions   optimizerVersions
	predicates bool
}

func (o *savedInspectOptions) bind(fs *flag.FlagSet) {
	fs.Func("target", "show one exact target_id or case_id in a saved report (all matching pairs)", func(s string) error {
		if o.target != "" || strings.TrimSpace(s) == "" {
			return errors.New("expected one nonempty target")
		}
		o.target = s
		return nil
	})
	fs.Func("optimizer-versions", "show one or more comma-separated requested versions in a saved report (effective if unpinned)", func(s string) error {
		if o.versions != nil {
			return errors.New("specify --optimizer-versions only once")
		}
		v, err := parseOptimizerVersions(s)
		o.versions = v
		return err
	})
	fs.BoolVar(&o.predicates, "include-predicates", false, "include predicate text from saved rendered trees (may expose literals)")
}

func isSavedReport(fields map[string]json.RawMessage) bool {
	return fields["report_version"] != nil || fields["optimizer_matrix"] != nil || fields["ddl_phases"] != nil ||
		fields["comparisons"] != nil || fields["rewrites"] != nil || fields["baseline"] != nil || fields["timing_use"] != nil
}

// A saved report is a projection. It cannot be normalized again or used to
// re-run result equality checks. Only forward fields used by this view: the
// input can also contain SQL, row differences, diagnostics and raw RPC errors.
type savedInspection struct {
	Source       string        `json:"source"`
	Evidence     string        `json:"evidence"`
	Complete     bool          `json:"complete"`
	Issues       []string      `json:"issues,omitempty"`
	Measurement  *savedReceipt `json:"measurement,omitempty"`
	MetadataOnly bool          `json:"metadata_only,omitempty"`
	Rows         []savedRow    `json:"rows"`
	predicates   bool
}

type savedReceipt struct {
	Purpose   string `json:"purpose"`
	Status    string `json:"status"`
	TimingUse string `json:"timing_use"`
	WallUS    int64  `json:"wall_us"`
}

// The aggregate belongs to the entire side across rounds. Expose it
// once, on round one, after checking it against the recorded samples.
type savedSummary struct {
	CPUTimeMS   profileStatSummary `json:"cpu_time_ms"`
	RowsScanned profileStatSummary `json:"rows_scanned"`
}

func savedRanges(s profileSideSummary) *savedSummary {
	return &savedSummary{CPUTimeMS: s.CPUTimeMS, RowsScanned: s.RowsScanned}
}

type savedRow struct {
	Summary          *savedSummary         `json:"summary,omitempty"`
	Reused           bool                  `json:"reused_baseline,omitempty"`
	Target           string                `json:"target_id"`
	Pair             int                   `json:"pair_number,omitempty"`
	Phase            *int                  `json:"phase,omitempty"`
	PhaseKind        string                `json:"phase_kind,omitempty"`
	Side             string                `json:"side,omitempty"`
	Axis             string                `json:"axis,omitempty"`
	Variant          string                `json:"variant,omitempty"`
	Round            int                   `json:"round,omitempty"`
	First            string                `json:"first,omitempty"`
	Status           string                `json:"status"`
	ErrorCode        string                `json:"error_code,omitempty"`
	Policy           *profileRowPolicy     `json:"row_policy,omitempty"`
	ResultRows       *int                  `json:"result_rows"`
	RewriteMatches   *bool                 `json:"matches_baseline,omitempty"`
	SameOptimizer    *bool                 `json:"same_effective_optimizer,omitempty"`
	VersusBaseline   *optimizerResultCheck `json:"vs_baseline,omitempty"`
	VersusFirst      *optimizerResultCheck `json:"vs_first_version,omitempty"`
	VersusPhaseZero  *optimizerResultCheck `json:"vs_phase_zero,omitempty"`
	Requested        string                `json:"requested_version,omitempty"`
	Effective        *string               `json:"effective_version"`
	Matches          *bool                 `json:"version_matches"`
	Package          string                `json:"requested_statistics_package,omitempty"`
	EffectivePackage *string               `json:"effective_statistics_package"`
	Partial          bool                  `json:"server_statistics_partial,omitempty"`
	RowsScanned      *structpb.Value       `json:"rows_scanned"`
	Seeks            *int64                `json:"seek_count"`
	ReportingScans   *int                  `json:"scans_reporting_seeks"`
	Scans            []savedScan           `json:"scans,omitempty"`
	Counts           savedCounts           `json:"operator_counts,omitempty"`
	FullScans        *int                  `json:"full_scans"`
	SpoolBuilds      *int                  `json:"spool_builds"`
	SpoolScans       *int                  `json:"spool_scans"`
	Operators        []savedOperator       `json:"operators,omitempty"`
	TreeDigest       string                `json:"operator_tree_digest,omitempty"`
}

type savedScan struct {
	Index   int32           `json:"index"`
	Target  string          `json:"target"`
	Type    string          `json:"scan_type,omitempty"`
	Full    *bool           `json:"full_scan,omitempty"`
	Scanned *structpb.Value `json:"scanned_rows"`
	Seeks   *structpb.Value `json:"seek_count"`
}

// Keep field presence when the producer predates some physical counters.
// Decoding into operatorCounts and re-encoding it would invent zeroes.
type savedCounts map[string]any

func (c *savedCounts) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if fields == nil {
		return nil
	}
	if err := decodeStrictJSON(data, new(operatorCounts)); err != nil {
		return err
	}
	values := make(savedCounts, len(fields))
	for key, raw := range fields {
		if string(raw) == "null" {
			return errors.New("null operator count")
		}
		switch key {
		case "by_display_name":
			var names map[string]int
			if err := json.Unmarshal(raw, &names); err != nil {
				return err
			}
			for _, n := range names {
				if n <= 0 {
					return errors.New("invalid display name count")
				}
			}
			values[key] = names
		case "full_scans":
			var names []string
			if err := json.Unmarshal(raw, &names); err != nil {
				return err
			}
			values[key] = names
		default:
			var n int
			if err := json.Unmarshal(raw, &n); err != nil || n < 0 || key != strings.ToLower(key) {
				return errors.New("invalid operator count")
			}
			values[key] = n
		}
	}
	if values["by_display_name"] == nil {
		return errors.New("missing display names")
	}
	// Older producers counted batch input among scans. Only the newer
	// shape has all three counters, so only check its physical total.
	if n, ok := values["scan_count"].(int); ok {
		table, hasTable := values["table_scan"].(int)
		index, hasIndex := values["index_scan"].(int)
		if hasTable && hasIndex && (table > n || index != n-table) {
			return errors.New("inconsistent physical scan count")
		}
		if names, ok := values["full_scans"].([]string); ok && len(names) > n {
			return errors.New("too many full scan targets")
		}
	}
	*c = values
	return nil
}

func (o savedInspectOptions) inspect(kind string, data []byte, fields map[string]json.RawMessage, format string, w io.Writer) error {
	report := savedInspection{Evidence: "recorded_only", Complete: true, Rows: []savedRow{}, predicates: o.predicates}
	var err error
	switch {
	case kind == "plan" && fields["report_version"] != nil:
		err = report.plan(data, fields["report_version"])
	case kind == "plan":
		err = report.planMatrix(data)
	case fields["timing_use"] != nil:
		report.Source, report.MetadataOnly = "profile_measurement", true
		var receipt profileMeasurement
		if decodeStrictJSON(data, &receipt) != nil || fields["wall_us"] == nil || string(fields["wall_us"]) == "null" {
			return errSavedInput
		}
		err = report.measurement(&receipt)
	case fields["baseline"] != nil:
		report.Source = "profile_comparison"
		var comparison savedComparison
		if decodeStrictJSON(data, &comparison) != nil {
			return errSavedInput
		}
		err = report.comparisons([]savedComparison{comparison}, savedContext{})
	default:
		err = report.profile(data)
	}
	if err != nil {
		return err
	}
	if report.Complete && !report.MetadataOnly && len(report.Rows) == 0 {
		return errors.New("no recorded observations in saved report")
	}
	// Select only after validating every target, version and phase. A filter
	// must not turn a failed run into a successful one.
	if err := report.selectRows(o); err != nil {
		return err
	}
	if format == "json" {
		err = json.NewEncoder(w).Encode(report)
	} else {
		err = report.markdown(w)
	}
	if err != nil {
		return err
	}
	if !report.Complete {
		return errors.New("saved report is incomplete or contains failed checks")
	}
	return nil
}

var errSavedInput = errors.New("invalid or unsupported saved report for this inspector")

func (r *savedInspection) fail(reason string) {
	r.Complete = false
	if !slices.Contains(r.Issues, reason) {
		r.Issues = append(r.Issues, reason)
	}
}

func (r *savedInspection) selectRows(o savedInspectOptions) error {
	if r.MetadataOnly && (o.target != "" || o.versions != nil || o.predicates) {
		return errors.New("measurement receipt contains no comparison rows. Use profile compare JSON output")
	}
	selected := r.Rows[:0]
	seen := map[string]bool{}
	for _, row := range r.Rows {
		if o.target != "" && row.Target != o.target {
			continue
		}
		version := row.Requested
		if !plancontract.OptimizerVersionPinned(version) && row.Effective != nil {
			version = *row.Effective
		}
		if o.versions != nil && !slices.Contains(o.versions, version) {
			continue
		}
		selected = append(selected, row)
		seen[version] = true
	}
	if o.target != "" && len(selected) == 0 || o.versions != nil && len(seen) != len(o.versions) {
		return errors.New("no match for one or more requested targets or optimizer versions")
	}
	r.Rows = selected
	return nil
}

func (r *savedInspection) measurement(m *profileMeasurement) error {
	if m == nil {
		return nil
	}
	if !slices.Contains([]string{"correctness", "work", "performance", "contention"}, m.Purpose) ||
		!slices.Contains([]string{"completed", "failed", "timeout", "cancelled"}, m.Status) ||
		!slices.Contains([]string{"descriptive", "under_load", "incomplete"}, m.TimingUse) ||
		m.StartedAt.IsZero() || m.WallUS < 0 || m.ClientGOMAXPROCS <= 0 || m.ClientPlatform == "" {
		return errSavedInput
	}
	if m.Status != "completed" || m.TimingUse == "incomplete" {
		r.fail("measurement incomplete")
	}
	// A completed command can still be missing the database or runtime
	// closure. Use the same lifecycle checks as profile assess, without
	// promoting a saved assessment to a claim of isolation.
	if m.Environment.OwnedRuntime {
		if err := validateOwnedMeasurement(*m); err != nil {
			r.fail(err.Error())
		}
	}
	for i, t := range m.Fixtures {
		if t.Ordinal != i+1 {
			return errSavedInput
		}
		if t.Status != "completed" {
			r.fail("fixture incomplete")
		}
	}
	r.Measurement = &savedReceipt{Purpose: m.Purpose, Status: m.Status, TimingUse: m.TimingUse, WallUS: m.WallUS}
	return nil
}

var savedCode = regexp.MustCompile("^[a-zA-Z0-9_]{1,80}$")

func (r *savedInspection) add(row savedRow, tree string) error {
	if strings.TrimSpace(row.Target) == "" || row.Status == "" || !savedCode.MatchString(row.Status) || row.ErrorCode != "" && !savedCode.MatchString(row.ErrorCode) {
		return errSavedInput
	}
	if row.Status != "ok" && row.Status != "skipped" {
		r.fail("failed observations")
	}
	if row.ResultRows != nil && *row.ResultRows < 0 || row.TreeDigest != "" && !profilecheck.IsDigest(row.TreeDigest) {
		return errSavedInput
	}
	for _, v := range []*string{&row.Requested, &row.Package, row.Effective, row.EffectivePackage} {
		if v != nil && *v != "" && !profileOptimizerVersionPattern.MatchString(*v) {
			return errSavedInput
		}
	}
	for key, dest := range map[string]**int{"spool_build": &row.SpoolBuilds, "spool_scan": &row.SpoolScans, "full_scans": &row.FullScans} {
		n, ok := row.Counts[key].(int)
		if names, yes := row.Counts[key].([]string); yes {
			n, ok = len(names), true
		}
		if *dest != nil && (**dest < 0 || ok && **dest != n) {
			return errors.New("inconsistent recorded operator counts")
		}
		if ok {
			*dest = &n
		}
	}
	if row.Effective != nil && *row.Effective == "" || row.EffectivePackage != nil && *row.EffectivePackage == "" {
		return errSavedInput
	}
	if row.RowsScanned != nil {
		if _, ok := profileCount(row.RowsScanned); !ok {
			return errors.New("invalid rows_scanned")
		}
	}
	if err := row.scanTotals(); err != nil {
		return err
	}
	if tree != "" {
		ops, err := savedOperators(tree, r.predicates)
		if err != nil {
			return err
		}
		row.Operators = ops
	}
	r.Rows = append(r.Rows, row)
	return nil
}

// Reconcile only the reported seeks. A scan without a counter contributes
// neither a value nor a zero. Don't infer totals from rows scanned.
func (row *savedRow) scanTotals() error {
	seen := map[int32]bool{}
	var sum int64
	reporting := 0
	valid := true
	for _, s := range row.Scans {
		if s.Index < 0 || seen[s.Index] {
			return errors.New("invalid or duplicate recorded scan index")
		}
		seen[s.Index] = true
		for _, n := range []*structpb.Value{s.Seeks, s.Scanned} {
			if n != nil {
				if _, ok := profileCount(n); !ok {
					return errors.New("invalid scan counter")
				}
			}
		}
		if s.Seeks != nil {
			reporting++
			n, ok := matrixSeekCount(s.Seeks)
			if !ok || n > math.MaxInt64-sum {
				valid = false
				continue
			}
			sum += n
		}
	}
	if row.ReportingScans != nil && reporting != *row.ReportingScans {
		return errors.New("inconsistent scans_reporting_seeks")
	}
	if row.Seeks != nil && (!valid || reporting == 0 || *row.Seeks != sum) {
		return fmt.Errorf("inconsistent seek count for %d reporting scans", reporting)
	}
	if reporting > 0 && valid {
		row.Seeks = &sum
	}
	return nil
}
