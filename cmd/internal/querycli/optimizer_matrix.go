package querycli

import (
	"errors"
	"flag"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/profile"
	"google.golang.org/protobuf/types/known/structpb"
)

const optimizerMatrixMode = "optimizer_matrix"

// Use an explicit numeric list. Aliases such as "latest" could refer to
// different versions between requests or repeat another entry.
type optimizerVersions []string

func (vs *optimizerVersions) bind(fs *flag.FlagSet) {
	fs.Func("optimizer-versions", "compare a comma-separated list of distinct optimizer versions (e.g. 4,5,6), instead of --optimizer-version", func(value string) error {
		if *vs != nil {
			return errors.New("specify --optimizer-versions only once")
		}
		versions, err := parseOptimizerVersions(value)
		if err != nil {
			return err
		}
		if len(versions) < 2 {
			return errors.New("supply at least two versions or use --optimizer-version")
		}
		*vs = versions
		return nil
	})
}

// An inspector can select a single version from an existing comparison.
func parseOptimizerVersions(value string) (optimizerVersions, error) {
	versions := strings.Split(value, ",")
	seen := make(map[string]bool)
	for i, token := range versions {
		v := strings.TrimSpace(token)
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != v || seen[v] {
			return nil, errors.New("expected distinct positive decimal versions without leading zeros")
		}
		seen[v] = true
		versions[i] = v
	}
	return versions, nil
}

func (vs optimizerVersions) checkFlags(fs *flag.FlagSet, allowed ...string) error {
	if vs == nil {
		return nil
	}
	var invalid []string
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "optimizer-versions" && f.Name != "optimizer-statistics-package" && f.Name != "runtime-targets" && f.Name != "omni-tag" && !slices.Contains(allowed, f.Name) {
			invalid = append(invalid, "--"+f.Name)
		}
	})
	if len(invalid) > 0 {
		return fmt.Errorf("--optimizer-versions cannot be combined with %s", strings.Join(invalid, ", "))
	}
	return nil
}

// A statement-level optimizer hint can override a request option. Fail
// closed when either the override or the SQL cannot be checked.
func matrixHintError(sql, pkg string, analyze bool) string {
	_, present, err := profileStatementHint(sql, "OPTIMIZER_VERSION")
	if err != nil {
		return "unverified_hint"
	}
	if present {
		return "version_hint"
	}
	if analyze || pkg != "" {
		hint, present, err := profileStatementHint(sql, "OPTIMIZER_STATISTICS_PACKAGE")
		if err != nil {
			return "unverified_hint"
		}
		if present && (analyze || !strings.EqualFold(pkg, hint)) {
			return "statistics_package_hint"
		}
	}
	return ""
}

// A matrix has a separate preview format. In particular it never labels
// a PLAN request as the effective optimizer version, or a missing seek
// counter as zero. One failed cell does not erase other observations.
type optimizerMatrix struct {
	RowPolicy         *profileRowPolicy    `json:"row_policy,omitempty"`
	Versions          optimizerVersions    `json:"versions"`
	Rows              []optimizerMatrixRow `json:"rows"`
	Complete          bool                 `json:"complete"`
	VersionMismatches int                  `json:"version_mismatches"`
}

func newOptimizerMatrix(versions optimizerVersions) *optimizerMatrix {
	return &optimizerMatrix{Versions: versions, Rows: []optimizerMatrixRow{}, Complete: true}
}

type optimizerMatrixRow struct {
	Variant                 string                `json:"variant,omitempty"`
	RenderedTree            string                `json:"rendered_tree,omitempty"`
	Schedule                *profileSchedule      `json:"schedule,omitempty"`
	Samples                 []profileMatrixSample `json:"samples,omitempty"`
	Summary                 *profileSideSummary   `json:"summary,omitempty"`
	Axis                    string                `json:"axis,omitempty"`
	VersusPhaseZero         *optimizerResultCheck `json:"vs_phase_zero,omitempty"`
	OperatorCounts          *operatorCounts       `json:"operator_counts,omitempty"`
	Target                  string                `json:"target_id"`
	PairNumber              int                   `json:"pair_number,omitempty"`
	DDLSHA256               string                `json:"ddl_sha256,omitempty"`
	ProtoDescriptorSHA256   string                `json:"proto_descriptor_sha256,omitempty"`
	Side                    string                `json:"side,omitempty"`
	Status                  string                `json:"status"`
	ErrorCode               string                `json:"error_code,omitempty"`
	SQLSHA256               string                `json:"sql_sha256,omitempty"`
	ExecutionSQLSHA256      string                `json:"execution_sql_sha256,omitempty"`
	Requested               string                `json:"requested_version"`
	Effective               *string               `json:"effective_version"`
	VersionMatches          *bool                 `json:"version_matches"`
	Package                 string                `json:"requested_statistics_package,omitempty"`
	EffectivePackage        *string               `json:"effective_statistics_package"`
	PlanNodesSHA256         string                `json:"plan_nodes_sha256,omitempty"`
	OperatorTreeDigest      string                `json:"operator_tree_digest,omitempty"`
	FullScans               *int                  `json:"full_scans"`
	SpoolBuilds             *int                  `json:"spool_builds"`
	SpoolScans              *int                  `json:"spool_scans"`
	ServerStatisticsPartial bool                  `json:"server_statistics_partial,omitempty"`
	RowsScanned             *structpb.Value       `json:"rows_scanned"`
	SeekCount               *int64                `json:"seek_count"`
	ReportingScans          int                   `json:"scans_reporting_seeks"`
	Scans                   []profile.Scan        `json:"scans,omitempty"`
	ResultRows              *int                  `json:"result_rows"`
	VersusBaseline          *optimizerResultCheck `json:"vs_baseline,omitempty"`
	VersusFirst             *optimizerResultCheck `json:"vs_first_version,omitempty"`
}

func (row *optimizerMatrixRow) checks() [3]*optimizerResultCheck {
	return [3]*optimizerResultCheck{row.VersusFirst, row.VersusBaseline, row.VersusPhaseZero}
}

type optimizerResultCheck struct {
	Equal   *bool  `json:"multiset_equal"`
	Ordered *bool  `json:"ordered_equal"`
	Names   *bool  `json:"column_names_equal"`
	Reason  string `json:"mismatch,omitempty"`
}

func (m *optimizerMatrix) add(row optimizerMatrixRow) {
	// PLAN retains ineligible targets (e.g. mutation-only writes) for
	// accounting. They have no statement to run at any version.
	if row.Status != "ok" && row.Status != "skipped" {
		m.Complete = false
	}
	if row.VersionMatches != nil && !*row.VersionMatches {
		m.VersionMismatches++
	}
	m.Rows = append(m.Rows, row)
}

func (row *optimizerMatrixRow) observePlan(qp *spannerpb.QueryPlan) {
	row.PlanNodesSHA256 = profile.PlanNodesSHA256(qp)
	row.observeOperators(qp)
}

func (row *optimizerMatrixRow) observeOperators(qp *spannerpb.QueryPlan) {
	row.OperatorCounts = countOperators(qp)
	row.OperatorTreeDigest = planReportOperatorTreeDigest(qp)
	c := row.OperatorCounts
	if c == nil {
		row.FullScans, row.SpoolBuilds, row.SpoolScans = nil, nil, nil
		return
	}
	row.FullScans, row.SpoolBuilds, row.SpoolScans = new(len(c.FullScans)), new(c.SpoolBuild), new(c.SpoolScan)
}

func matrixText(value *structpb.Value) *string {
	if value == nil {
		return nil
	}
	v := strings.TrimSpace(value.GetStringValue())
	if n, ok := value.GetKind().(*structpb.Value_NumberValue); ok {
		v = strconv.FormatFloat(n.NumberValue, 'f', -1, 64)
	}
	if v == "" {
		return nil
	}
	return &v
}

func (row *optimizerMatrixRow) observeProfile(p *loadedProfile) {
	stats := p.Result.GetStats()
	summary := profile.Summarize(stats)
	row.PlanNodesSHA256 = summary.PlanNodesSHA256
	row.observeOperators(stats.GetQueryPlan())
	row.ServerStatisticsPartial = p.PartialStats()
	row.RowsScanned = summary.RowsScanned
	row.Scans = summary.Scans
	row.Effective = matrixText(summary.OptimizerVersion)
	if row.Effective != nil {
		matches := *row.Effective == row.Requested
		row.VersionMatches = &matches
	}
	row.EffectivePackage = matrixText(summary.OptimizerStatisticsPackage)
	count := len(p.Result.GetRows())
	row.ResultRows = &count
	// Only sum totals the service actually reported. Preserve per-node
	// counters even if a malformed or oversized value prevents a safe sum.
	var sum int64
	valid := true
	for _, s := range row.Scans {
		if s.SeekCount == nil {
			continue
		}
		row.ReportingScans++
		n, ok := matrixSeekCount(s.SeekCount)
		if !ok || math.MaxInt64-sum < n {
			valid = false
			continue
		}
		sum += n
	}
	if valid && row.ReportingScans > 0 {
		row.SeekCount = &sum
	}
}

// Protobuf Struct stores a numeric value as a double. Reject counts outside
// its consecutive integer range. A textual int64 has no such loss of precision.
func matrixSeekCount(v *structpb.Value) (int64, bool) {
	switch x := v.GetKind().(type) {
	case *structpb.Value_StringValue:
		n, err := strconv.ParseInt(strings.TrimSpace(x.StringValue), 10, 64)
		return n, err == nil && n >= 0
	case *structpb.Value_NumberValue:
		n := x.NumberValue
		if n >= 0 && n < 1<<53 && math.Trunc(n) == n {
			return int64(n), true
		}
	}
	return 0, false
}
