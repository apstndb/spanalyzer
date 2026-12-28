package querycli

import (
	"errors"
	"reflect"
	"strings"

	"github.com/apstndb/spanalyzer/internal/profilecheck"
)

// A standalone rewrite report has a shared baseline and a stability
// control. Its matches_baseline includes ordering when requested, so it
// cannot be relabeled as a multiset verdict.
type savedRewrites struct {
	rewriteReport
	Baseline       savedRewriteCapture `json:"baseline"`
	BaselineRepeat savedRewriteCapture `json:"baseline_repeat"`
	Variants       []savedVariant      `json:"variants"`
}

type savedRewriteCapture struct {
	rewriteCapture
	Metrics *savedMetrics `json:"metrics,omitempty"`
}

type savedVariant struct {
	Name string `json:"name"`
	savedRewriteCapture
	rewriteComparison
	SameOptimizer *bool `json:"same_effective_optimizer"`
}

func (c savedRewriteCapture) metrics() *profileMetrics {
	if c.Metrics == nil {
		return nil
	}
	return &c.Metrics.profileMetrics
}

func (r *savedInspection) rewrites(b *savedBatch) error {
	w := b.RewriteData
	r.Source = "profile_rewrites"
	policy := w.RowPolicy
	if policy == nil {
		policy = &profileRowPolicy{Mode: w.Comparison}
	}
	if !validSavedPolicy(policy) || policy.Mode != w.Comparison || len(w.Variants) == 0 || w.Baseline.SQLSHA256 != w.BaselineRepeat.SQLSHA256 {
		return errSavedInput
	}
	add := func(c savedRewriteCapture, side, name string, match, same *bool) error {
		row := savedRow{Target: w.CaseID, Variant: name, Side: side, Policy: policy, Status: c.Status, ErrorCode: c.ErrorCode, ResultRows: c.ResultRows, RewriteMatches: match, SameOptimizer: same}
		if !profilecheck.IsDigest(c.SQLSHA256) || c.Status == "skipped" {
			return errSavedInput
		}
		if side != "baseline" {
			if !reflect.DeepEqual(same, matchingOptimizer(w.Baseline.metrics(), c.metrics())) {
				return errors.New("inconsistent rewrite optimizer evidence")
			}
			if match == nil || !*match {
				r.fail("rewrite baseline or variant check incomplete or failed")
			} else if c.Status != "ok" || !reflect.DeepEqual(c.ResultRows, w.Baseline.ResultRows) {
				return errSavedInput
			}
		}
		if c.Status == "capture_error" {
			if c.Metrics != nil || c.ResultRows != nil {
				return errSavedInput
			}
			return r.add(row, "")
		}
		if c.Metrics == nil || c.ResultRows == nil || c.Metrics.SQLSHA256 != c.SQLSHA256 || c.Status == "ok" && c.ErrorCode != "" {
			return errSavedInput
		}
		if err := row.metrics(*c.Metrics); err != nil {
			return err
		}
		var pkg string
		if b.Fixture != nil {
			pkg = b.Fixture.StatisticsPackage
		}
		if err := r.checkOptimizer(&row, b.Optimizer, pkg); err != nil {
			return err
		}
		return r.add(row, c.Metrics.RenderedTree)
	}
	if err := add(w.Baseline, "baseline", "", nil, nil); err != nil {
		return err
	}
	if err := add(w.BaselineRepeat, "baseline_repeat", "", w.Stable, w.RepeatSameOptimizer); err != nil {
		return err
	}
	if w.Stable != nil && *w.Stable && w.RepeatDifference != nil {
		return errors.New("inconsistent repeated baseline evidence")
	}
	if w.Stable == nil || !*w.Stable || w.MatchesBaseline == nil || !*w.MatchesBaseline {
		r.fail("incomplete or mismatched rewrites")
	}
	names := map[string]bool{}
	for _, v := range w.Variants {
		if v.Name == "" || strings.TrimSpace(v.Name) != v.Name || names[v.Name] {
			return errSavedInput
		}
		names[v.Name] = true
		if v.Matches != nil && *v.Matches && (w.Stable == nil || !*w.Stable || v.Reason != "" || v.Difference != nil || v.OrderedEqual == nil || v.NamesEqual == nil || policy.ordered() && !*v.OrderedEqual) {
			return errors.New("inconsistent rewrite verdict")
		}
		if err := add(v.savedRewriteCapture, "candidate", v.Name, v.Matches, v.SameOptimizer); err != nil {
			return err
		}
	}
	return nil
}
