package querycli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

// profileRewrites is prepared before opening a database. Every variant uses
// the same typed inputs and the same read-only transaction as the baseline.
type profileRewrites struct {
	order  string
	values bool
	names  []string
	pairs  []preparedProfilePair
}

func prepareProfileRewrites(fs *flag.FlagSet, path string, values bool, fixtures int, database string, phases bool) (*profileRewrites, error) {
	var enabled, diffFlag bool
	fs.Visit(func(f *flag.Flag) {
		enabled = enabled || f.Name == "rewrites"
		diffFlag = diffFlag || f.Name == "include-diff-values"
	})
	if !enabled {
		if diffFlag {
			return nil, errors.New("--include-diff-values requires --rewrites")
		}
		return nil, nil
	}
	var conflict string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "output", "equivalence-mode", "unordered-array-column", "rewrites", "include-diff-values", "include-rendered-tree", "fixture", "database",
			"optimizer-version", "optimizer-statistics-package", "measurement-out", "measurement-purpose":
		case "phase-ddl", "phase-wait", "compare-axes", "warmup", "repeat", "optimizer-versions":
			if !phases && conflict == "" {
				conflict = f.Name
			}
		case "omni-tag", "runtime-targets", "fixture-timeout":
			if fixtures == 0 && conflict == "" {
				conflict = f.Name
			}
		case "scan-ddl":
			if strings.TrimSpace(database) == "" && conflict == "" {
				conflict = f.Name
			}
		default:
			if conflict == "" {
				conflict = f.Name
			}
		}
	})
	if conflict != "" {
		return nil, fmt.Errorf("--rewrites cannot be combined with --%s", conflict)
	}
	if strings.TrimSpace(path) == "" || fixtures > 1 || (fixtures == 1) == (strings.TrimSpace(database) != "") {
		return nil, errors.New("--rewrites requires a JSON file and either one --fixture or one --database")
	}
	if fs.Lookup("measurement-purpose").Value.String() == "performance" {
		return nil, errors.New("--rewrites reuses one baseline and cannot measure performance")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return readProfileRewrites(data, values)
}

func readProfileRewrites(data []byte, values bool) (*profileRewrites, error) {
	var input struct {
		Version  string            `json:"version"`
		CaseID   string            `json:"case_id"`
		Order    string            `json:"comparison"`
		Baseline string            `json:"baseline_sql"`
		Bindings profileBindings   `json:"bindings"`
		Variants []json.RawMessage `json:"variants"`
	}
	if err := profilecheck.ValidateCaptureKeys(data); err != nil {
		return nil, err
	}
	if err := decodeProfilePairManifest(data, &input); err != nil {
		return nil, err
	}
	if input.Version != "v1alpha1" || len(input.Variants) == 0 || (input.Order != "ordered" && input.Order != "multiset") {
		return nil, errors.New("PROFILE rewrites require version v1alpha1, comparison ordered or multiset and at least one variant")
	}
	r := &profileRewrites{order: input.Order, values: values}
	seen := make(map[string]bool)
	for i, v := range input.Variants {
		var variant struct {
			Name string `json:"name"`
			SQL  string `json:"sql"`
		}
		if err := decodeProfilePairManifest(v, &variant); err != nil {
			return nil, fmt.Errorf("variant %d: %w", i+1, err)
		}
		if variant.Name == "" || strings.TrimSpace(variant.Name) != variant.Name || seen[variant.Name] {
			return nil, fmt.Errorf("variant %d needs a unique, nonempty name without surrounding whitespace", i+1)
		}
		seen[variant.Name] = true
		pair, err := prepareProfilePair(profileWorkloadPair{
			CaseID: input.CaseID, Baseline: input.Baseline, Candidate: variant.SQL, Bindings: input.Bindings,
		}, false)
		if err != nil {
			return nil, fmt.Errorf("PROFILE rewrite %d: %w", i+1, err)
		}
		r.names = append(r.names, variant.Name)
		pair.variant = variant.Name
		r.pairs = append(r.pairs, pair)
	}
	return r, nil
}

func (r *profileRewrites) workload(path string, writes bool) ([]preparedProfilePair, error) {
	if r != nil {
		return r.pairs, nil
	}
	return readProfileWorkloadFile(path, writes)
}

func readProfileWorkloadFile(path string, writes bool) ([]preparedProfilePair, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return readProfileWorkload(data, writes)
}

type rewriteReport struct {
	RowPolicy              *profileRowPolicy  `json:"row_policy,omitempty"`
	CaseID                 string             `json:"case_id"`
	Comparison             string             `json:"comparison"`
	MatchesBaseline        *bool              `json:"matches_baseline"`
	Baseline               rewriteCapture     `json:"baseline"`
	BaselineRepeat         rewriteCapture     `json:"baseline_repeat"`
	RepeatSameOptimizer    *bool              `json:"baseline_repeat_same_effective_optimizer"`
	Stable                 *bool              `json:"baseline_repeat_matches"`
	BaselineRepeatWarnings []string           `json:"baseline_repeat_warnings,omitempty"`
	RepeatDifference       *rewriteDifference `json:"baseline_repeat_difference,omitempty"`
	Variants               []rewriteVariant   `json:"variants"`
}

type rewriteCapture struct {
	SQLSHA256  string          `json:"sql_sha256"`
	Status     string          `json:"status"`
	ErrorCode  string          `json:"error_code,omitempty"`
	ResultRows *int            `json:"result_rows"`
	Metrics    *profileMetrics `json:"metrics,omitempty"`
}

type rewriteVariant struct {
	Name string `json:"name"`
	rewriteCapture
	rewriteComparison
	SameOptimizer *bool `json:"same_effective_optimizer"`
}

type rewriteComparison struct {
	Warnings     []string           `json:"warnings,omitempty"`
	Matches      *bool              `json:"matches_baseline"`
	Reason       string             `json:"reason,omitempty"`
	NamesEqual   *bool              `json:"column_names_equal,omitempty"`
	OrderedEqual *bool              `json:"ordered_equal,omitempty"`
	Difference   *rewriteDifference `json:"first_difference,omitempty"`
}

// Ordered differences use a one-based row number. Multiset differences
// identify the smallest differing deterministic row key and both counts.
// A nil row number on one side distinguishes absence from a row of NULLs.
type rewriteDifference struct {
	BaselineRow     *int                `json:"baseline_row_number"`
	CandidateRow    *int                `json:"candidate_row_number"`
	BaselineCount   *int                `json:"baseline_count,omitempty"`
	CandidateCount  *int                `json:"candidate_count,omitempty"`
	BaselineValues  *structpb.ListValue `json:"baseline_values,omitempty"`
	CandidateValues *structpb.ListValue `json:"candidate_values,omitempty"`
}

// Policy, type and multiset mismatches can occur before Compare supplies
// any warnings. Retain the bounded restart signal on these paths too.
func (out *rewriteComparison) warnOnRestart(a, b *loadedProfile) {
	if a.PartialStats() || b.PartialStats() {
		out.Warnings = append(out.Warnings, "statistics_since_last_restart is true on at least one side. Server counters cover only the last segment.")
	}
}

// compareRewrite uses the same binding, type and row identity as standard
// PROFILE comparison. A changed type has no comparable first row.
func compareRewrite(a, b *loadedProfile, order string, values bool) (rewriteComparison, error) {
	if err := compatibleRowPolicy(a, b); err != nil {
		out := rewriteComparison{Matches: new(false), Reason: err.reason}
		out.warnOnRestart(a, b)
		return out, nil
	}
	e, err := profilecheck.Compare(a.Decoded, b.Decoded)
	out := rewriteComparison{NamesEqual: e.ColumnNamesEqual, OrderedEqual: e.OrderedEqual, Warnings: e.Warnings}
	switch {
	case err != nil:
		m, ok := errors.AsType[*profilecheck.Mismatch](err)
		if !ok {
			return out, err
		}
		out.warnOnRestart(a, b)
		out.Reason = m.Reason
		if m.Reason == "result_type" {
			out.Matches = new(false)
			return out, nil
		}
		if m.Reason != "result_multiset" {
			return out, err
		}
		out.OrderedEqual = new(false)
	case order == "ordered" && !*e.OrderedEqual:
		out.Reason = "result_order"
	default:
		out.Matches = new(true)
		return out, nil
	}
	out.Matches = new(false)
	out.Difference, err = firstRewriteDifference(a.Result.Rows, b.Result.Rows, order, values)
	return out, err
}

func firstRewriteDifference(a, b []*structpb.ListValue, order string, values bool) (*rewriteDifference, error) {
	left, err := profilecheck.RowKeys(a)
	if err != nil {
		return nil, err
	}
	right, err := profilecheck.RowKeys(b)
	if err != nil {
		return nil, err
	}
	var d rewriteDifference
	var i, j int
	if order == "ordered" {
		for i < len(left) && i < len(right) && left[i] == right[i] {
			i++
		}
		j = i
	} else {
		// There is no first output row in a multiset. Use the smallest
		// differing wire key regardless of iteration order, then locate
		// its first occurrence on each side, preserving original ordinals.
		counts := make(map[string]int, len(left))
		for _, k := range left {
			counts[k]++
		}
		for _, k := range right {
			counts[k]--
		}
		var key string
		found := false
		for k, n := range counts {
			if n != 0 && (!found || k < key) {
				key, found = k, true
			}
		}
		if !found {
			return nil, errors.New("missing PROFILE multiset difference")
		}
		i, j = slices.Index(left, key), slices.Index(right, key)
		n := 0
		for _, k := range left {
			if k == key {
				n++
			}
		}
		d.BaselineCount, d.CandidateCount = new(n), new(n-counts[key])
	}
	if i >= 0 && i < len(a) {
		d.BaselineRow = new(i + 1)
		if values {
			d.BaselineValues = a[i]
		}
	}
	if j >= 0 && j < len(b) {
		d.CandidateRow = new(j + 1)
		if values {
			d.CandidateValues = b[j]
		}
	}
	return &d, nil
}

func (r *profileRewrites) run(ctx context.Context, target profileCaptureTarget, includeTree bool) (profileBatchComparison, error) {
	tx := target.client.ReadOnlyTransaction()
	defer tx.Close()
	report, err := r.capture(ctx, target, includeTree, func(sql string) (*loadedProfile, error) {
		return captureReadProfile(ctx, tx, r.pairs[0], sql, "", target.queryOptions)
	})
	if err != nil {
		return profileBatchComparison{}, err
	}
	batch := profileBatchComparison{Version: "v1alpha1", Mode: "rewrites", Rewrites: report, Comparisons: []profileComparison{}}
	if ts, err := tx.Timestamp(); err == nil {
		batch.ReadTimestamp = &ts
	}
	return batch, nil
}

// A failed or unstable anchor never promotes another variant to baseline.
// All successful reads share one timestamp, which does not constrain ties
// in an ORDER BY, the order within ARRAY_AGG, or volatile expressions.
func (r *profileRewrites) capture(ctx context.Context, target profileCaptureTarget, includeTree bool, read func(string) (*loadedProfile, error)) (*rewriteReport, error) {
	run := func(sql string, out *rewriteCapture) *loadedProfile {
		out.SQLSHA256 = planReportDigest(sql)
		p, err := read(sql)
		if err != nil {
			out.Status = "capture_error"
			out.ErrorCode = "profile_unavailable"
			if rpc, ok := status.FromError(err); ok {
				out.ErrorCode = rpc.Code().String()
			}
			return nil
		}
		p.Capture.FixtureSHA256 = target.fixtureDigest
		p.scanTargets = target.scanTargets
		out.Metrics = new(p.metrics())
		out.ResultRows = new(len(p.Result.Rows))
		if err := target.optimizer.observeOn(p, target.statisticsPackage); err != nil {
			out.Status = "optimizer_mismatch"
			return nil
		}
		if includeTree {
			out.Metrics.RenderedTree, err = renderProfileTree(p.Result.GetStats())
			if err != nil {
				out.Status = "render_error"
				return nil
			}
		}
		projected, err := r.pairs[0].rowPolicy.project(p)
		if err != nil {
			out.Status = "comparison_error"
			out.ErrorCode = rowPolicyCode(err)
			return nil
		}
		out.Status = "ok"
		return projected
	}
	first := r.pairs[0]
	report := &rewriteReport{RowPolicy: first.rowPolicy, CaseID: first.CaseID, Comparison: r.order}
	baseline := run(first.Baseline, &report.Baseline)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	repeat := run(first.Baseline, &report.BaselineRepeat)
	report.RepeatSameOptimizer = matchingOptimizer(report.Baseline.Metrics, report.BaselineRepeat.Metrics)
	if baseline != nil && repeat != nil {
		check, err := compareRewrite(baseline, repeat, r.order, r.values)
		if err != nil {
			return nil, err
		}
		report.Stable = check.Matches
		report.RepeatDifference = check.Difference
		report.BaselineRepeatWarnings = check.Warnings
	}
	stable := report.Stable != nil && *report.Stable
	complete, allMatch := stable, true
	for i, pair := range r.pairs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		v := rewriteVariant{Name: r.names[i]}
		candidate := run(pair.Candidate, &v.rewriteCapture)
		v.SameOptimizer = matchingOptimizer(report.Baseline.Metrics, v.Metrics)
		switch {
		case candidate == nil:
			complete = false
		case !stable:
			v.Reason = "baseline_unavailable"
			if report.Stable != nil {
				v.Reason = "baseline_unstable"
			}
		default:
			result, err := compareRewrite(baseline, candidate, r.order, r.values)
			if err != nil {
				return nil, err
			}
			v.rewriteComparison = result
			allMatch = allMatch && *result.Matches
		}
		report.Variants = append(report.Variants, v)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if complete {
		report.MatchesBaseline = new(allMatch)
	}
	return report, nil
}

func matchingOptimizer(a, b *profileMetrics) *bool {
	if a == nil || b == nil {
		return nil
	}
	unknown := false
	for _, p := range [][2]*structpb.Value{{a.OptimizerVersion, b.OptimizerVersion}, {a.OptimizerStatisticsPackage, b.OptimizerStatisticsPackage}} {
		if profilecheck.Metric(p[0]) == nil || profilecheck.Metric(p[1]) == nil {
			unknown = true
			continue
		}
		if !strings.EqualFold(profileOptimizerScalar(p[0]), profileOptimizerScalar(p[1])) {
			return new(false)
		}
	}
	if unknown {
		return nil
	}
	return new(true)
}

func (r profileBatchComparison) failedRewrites() bool {
	return r.Rewrites != nil && (r.Rewrites.MatchesBaseline == nil || !*r.Rewrites.MatchesBaseline)
}
