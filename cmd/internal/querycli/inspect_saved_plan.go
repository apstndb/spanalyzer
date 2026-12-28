package querycli

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/apstndb/spanalyzer/internal/profilecheck"
)

type savedPath struct {
	planReportAccessPath
	ScanIndex *int32 `json:"scan_index"`
	FullScan  *bool  `json:"full_scan"`
}

type savedPlanQuery struct {
	serializedPlanReportQuery
	Counts savedCounts              `json:"operator_counts"`
	Paths  []savedPath              `json:"access_paths"`
	Edges  []planReportOperatorEdge `json:"operator_edges"`
}

func (r *savedInspection) plan(data, rawVersion []byte) error {
	var version string
	if json.Unmarshal(rawVersion, &version) != nil {
		return errSavedInput
	}
	var doc struct {
		planReport
		Queries []savedPlanQuery `json:"queries"`
	}
	// Summary and full reports have distinct contracts. Keep the summary
	// closed to SQL and operator graphs, then share the narrow projection.
	switch version {
	case planReportSummaryVersionV1Alpha:
		r.Source = "plan_summary"
		var summary planReportSummary
		if decodeStrictJSON(data, &summary) != nil {
			return errSavedInput
		}
	case planReportVersionV1Alpha:
		r.Source = "plan_report"
	default:
		return errSavedInput
	}
	if decodeStrictJSON(data, &doc) != nil || doc.Status != planReportStatusOK || doc.Backend != "omni" || len(doc.Queries) == 0 {
		return errSavedInput
	}
	if doc.Optimizer.Effective.Version != "not_recorded" || doc.Optimizer.Effective.StatisticsPackage != "not_recorded" {
		return errors.New("PLAN reports cannot attest effective optimizer settings")
	}
	if doc.ContractSummary != nil && doc.ContractSummary.Status != planContractStatusPass {
		r.fail("recorded plan contract failures")
	}
	for _, warning := range doc.Warnings {
		if reason := planReportOperationFailure(warning.ID); reason != "" {
			r.fail(reason)
		}
	}
	targets := map[string]string{}
	for _, q := range doc.Queries {
		if targets[q.TargetID] != "" || q.Name == "" || q.Kind == "" {
			return errors.New("invalid or duplicate PLAN target")
		}
		targets[q.TargetID] = q.Status
		row := savedRow{Target: q.TargetID, Status: q.Status, Requested: doc.Optimizer.Requested.Version, Package: doc.Optimizer.Requested.StatisticsPackage, Counts: q.Counts, TreeDigest: q.OperatorTreeSHA256}
		if q.Variant != nil {
			row.Variant = q.Variant.Label
		}
		if q.VariantLabel != "" && q.VariantLabel != row.Variant || q.RenderedTree != "" && q.RenderedTree != q.Plan {
			return errors.New("conflicting PLAN aliases")
		}
		switch q.Status {
		case "ok":
			if !profilecheck.IsDigest(q.SQLSHA256) || !profilecheck.IsDigest(q.DDLSHA256) || row.TreeDigest == "" || q.Paths == nil || q.Error != "" {
				return errors.New("missing or conflicting PLAN evidence")
			}
			if version == planReportVersionV1Alpha {
				if len(q.NormalizedOperators) == 0 || q.Edges == nil || q.Plan == "" || validatePlanReportQueryTopology(planReportQuery{TargetID: q.TargetID, NormalizedOperators: q.NormalizedOperators, OperatorEdges: q.Edges, OperatorFamilyCounts: q.OperatorFamilyCounts}) != nil {
					return errors.New("invalid full PLAN topology")
				}
			}
			for _, p := range q.Paths {
				if p.ScanIndex == nil {
					return errors.New("missing scan index")
				}
				row.Scans = append(row.Scans, savedScan{Index: *p.ScanIndex, Target: p.ScanTarget, Type: p.ScanType, Full: p.FullScan})
			}
		case "error", "skipped":
			if q.Error == "" || q.Paths != nil || q.Counts != nil || q.Plan != "" || row.TreeDigest != "" {
				return errSavedInput
			}
		default:
			return errSavedInput
		}
		if err := r.add(row, q.Plan); err != nil {
			return err
		}
	}
	return validateSavedTargets(targets, doc.TargetSummary)
}

func validateSavedTargets(targets map[string]string, summary planReportTargetSummary) error {
	for target, status := range targets {
		if strings.TrimSpace(target) == "" {
			return errSavedInput
		}
		switch status {
		case "ok":
			summary.Planned--
		case "skipped":
			summary.Skipped--
		case "error":
			summary.Errors--
		default:
			return errSavedInput
		}
	}
	if summary.IncludedCount != len(targets) || summary.Planned != 0 || summary.Skipped != 0 || summary.Errors != 0 {
		return errors.New("inconsistent PLAN target summary")
	}
	return nil
}

func (r *savedInspection) planMatrix(data []byte) error {
	var doc struct {
		planOptimizerMatrix
		Matrix *savedMatrix `json:"optimizer_matrix"`
	}
	if decodeStrictJSON(data, &doc) != nil || doc.Version != "v1alpha1" || doc.Mode != optimizerMatrixMode || doc.Matrix == nil {
		return errSavedInput
	}
	m := doc.Matrix
	if err := r.matrixHeader(m); err != nil {
		return err
	}
	if m.RowPolicy != nil || m.VersionMismatches != 0 || (doc.Status != "ok" && doc.Status != "incomplete") {
		return errSavedInput
	}
	if doc.Status == "incomplete" {
		r.fail("incomplete PLAN matrix")
	}
	r.Source = "plan_optimizer_matrix"
	targets := map[string]string{}
	type key struct{ target, version string }
	seen := map[key]bool{}
	first := map[string]savedMatrixRow{}
	for _, c := range m.Rows {
		k := key{c.Target, c.Requested}
		if seen[k] || !m.versions[c.Requested] {
			return errors.New("duplicate or undeclared PLAN matrix cell")
		}
		seen[k] = true
		if c.Schedule != nil || c.Samples != nil || c.Summary != nil || c.PairNumber != 0 || c.Side != "" || c.Axis != "" ||
			c.Effective != nil || c.VersionMatches != nil || c.EffectivePackage != nil || c.RowsScanned != nil || c.ResultRows != nil ||
			c.SeekCount != nil || c.ReportingScans != 0 || c.ServerStatisticsPartial || len(c.Scans) > 0 || c.checks() != [3]*optimizerResultCheck{} {
			return errors.New("unexpected PROFILE evidence in PLAN matrix")
		}
		if prev, ok := first[c.Target]; ok {
			if prev.SQLSHA256 != c.SQLSHA256 || prev.DDLSHA256 != c.DDLSHA256 || prev.Package != c.Package || (prev.Status == "skipped") != (c.Status == "skipped") {
				return errors.New("inconsistent PLAN matrix target")
			}
		} else {
			first[c.Target] = c
		}
		switch c.Status {
		case "ok":
			if !profilecheck.IsDigest(c.PlanNodesSHA256) || !profilecheck.IsDigest(c.SQLSHA256) || !profilecheck.IsDigest(c.DDLSHA256) || c.OperatorTreeDigest == "" || c.ErrorCode != "" {
				return errSavedInput
			}
			if targets[c.Target] == "" {
				targets[c.Target] = "ok"
			}
		case "skipped":
			targets[c.Target] = "skipped"
		case "plan_error", "error":
			targets[c.Target] = "error"
		default:
			return errSavedInput
		}
		if c.Status != "ok" && (c.Counts != nil || c.FullScans != nil || c.SpoolBuilds != nil || c.SpoolScans != nil || c.RenderedTree != "" || c.OperatorTreeDigest != "") {
			return errSavedInput
		}
		if err := r.add(c.row(), c.RenderedTree); err != nil {
			return err
		}
	}
	if len(seen) != len(targets)*len(m.Versions) {
		return errors.New("missing PLAN matrix cells")
	}
	return validateSavedTargets(targets, doc.TargetSummary)
}
