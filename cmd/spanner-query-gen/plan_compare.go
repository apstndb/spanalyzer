package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanemuboost"
	"github.com/apstndb/spannerplan/plantree/reference"
)

const planCompareVersionV1Alpha = "v1alpha-plan-compare-v1"

// Target statuses. analysis_mismatch means the two sides did not plan the
// same SQL with the same typed bindings, so a plan difference there is not
// attributable to the schema alone.
const (
	planCompareSamePlan         = "same_plan"
	planCompareDifferentPlan    = "different_plan"
	planCompareAnalysisMismatch = "analysis_mismatch"
	planCompareError            = "error"
	planCompareMissingBaseline  = "missing_baseline"
	planCompareMissingCandidate = "missing_candidate"
)

// planCompareReport plans the same registered targets of one catalog under
// two DDL files on one runtime. Each side keeps its complete plan-report.
type planCompareReport struct {
	ReportVersion   string                    `json:"report_version"`
	Catalog         string                    `json:"catalog"`
	Input           planCompareInput          `json:"input"`
	BackendIdentity planReportBackendIdentity `json:"backend_identity"`
	Optimizer       planReportOptimizer       `json:"optimizer"`
	Summary         map[string]int            `json:"summary"`
	Targets         []planCompareTarget       `json:"targets"`
	Sides           planCompareSides          `json:"sides"`
}

type planCompareInput struct {
	ConfigSHA256       string `json:"config_sha256"`
	BaselineDDLSHA256  string `json:"baseline_ddl_sha256"`
	CandidateDDLSHA256 string `json:"candidate_ddl_sha256"`
}

// planCompareSides holds each side's plan-report: the full report, or its
// summary projection with --summary.
type planCompareSides struct {
	Baseline  any `json:"baseline"`
	Candidate any `json:"candidate"`
}

type planCompareTarget struct {
	TargetID string `json:"target_id"`
	Name     string `json:"name"`
	Scope    string `json:"scope,omitempty"`
	Status   string `json:"status"`
	// AccessPathsEqual compares the normalized access paths, including
	// schema-derived key annotations, when both sides planned.
	AccessPathsEqual *bool            `json:"access_paths_equal,omitempty"`
	Baseline         *planCompareSide `json:"baseline,omitempty"`
	Candidate        *planCompareSide `json:"candidate,omitempty"`
}

type planCompareSide struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	// SQLSHA256 digests the SQL sent to Spanner; BindingsSHA256 digests the
	// typed bind parameter names and types. Parameter values are not part of
	// either.
	SQLSHA256          string            `json:"sql_sha256"`
	BindingsSHA256     string            `json:"bindings_sha256"`
	DDLSHA256          string            `json:"ddl_sha256,omitempty"`
	OperatorTreeSHA256 string            `json:"operator_tree_sha256,omitempty"`
	Scans              []planCompareScan `json:"scans"`
}

type planCompareScan struct {
	ScanIndex      int32  `json:"scan_index"`
	ScanTarget     string `json:"scan_target"`
	ScanTargetKind string `json:"scan_target_kind,omitempty"`
	BaseTable      string `json:"base_table,omitempty"`
}

type planCompareOptions struct {
	Catalog                   string
	BaselineDDL, CandidateDDL string
	Report                    planReportOptions
}

func runPlanCompare(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("spanner-query-gen plan-compare", flag.ContinueOnError)
	fs.SetOutput(flagOutput(args, stdout, stderr))
	configPath := fs.String("config", "spanner-query-gen.yaml", "query code generation config file")
	catalog := fs.String("catalog", "", "Spanner catalog whose DDL each side replaces; only its query and write targets are planned")
	baselineDDL := fs.String("baseline-ddl", "", "DDL file for the baseline side")
	candidateDDL := fs.String("candidate-ddl", "", "DDL file for the candidate side")
	output := fs.String("output", "json", "report output format: json, yaml, or markdown")
	stable := fs.Bool("stable", false, "omit free-form per-target errors from the report")
	summary := fs.Bool("summary", false, "embed each side's plan-report --summary projection instead of the full report")
	dropCreatedDatabases := fs.Bool("drop-created-databases", false, "drop databases created by this command when closing clients; default retains random databases on attached endpoints")
	omniTag := fs.String("omni-tag", "", "cold-start Omni tag from the selected registry (omit to use its default)")
	runtimeTargets := fs.String("runtime-targets", "", "runtime target registry file for cold starts; default uses pins bundled with this binary")
	optimizerVersion := fs.String("optimizer-version", "", "Spanner optimizer version to pass to AnalyzeQuery")
	optimizerStatisticsPackage := fs.String("optimizer-statistics-package", "", "Spanner optimizer statistics package to pass to AnalyzeQuery")
	backendVersion := fs.String("backend-version", "", "attached-endpoint identity assertion, or a cold-start check that must match the configured Omni pin tag")
	backendImageDigest := fs.String("backend-image-digest", "", "attached-endpoint identity assertion, or a cold-start check that must match the configured Omni pin digest, for example sha256:<64 hex chars>")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	if strings.TrimSpace(*catalog) == "" || strings.TrimSpace(*baselineDDL) == "" || strings.TrimSpace(*candidateDDL) == "" {
		return errors.New("plan-compare requires --catalog, --baseline-ddl and --candidate-ddl")
	}
	switch *output {
	case "json", "yaml", "markdown", "md":
	default:
		return fmt.Errorf("unsupported --output %q; use json, yaml, or markdown", *output)
	}
	identity, err := planReportBackendIdentityFromFlags("omni", *backendVersion, *backendImageDigest)
	if err != nil {
		return err
	}
	config, err := readConfig(*configPath)
	if err != nil {
		return err
	}
	configDigest, err := planReportFileDigest(*configPath)
	if err != nil {
		return err
	}
	opts := planCompareOptions{
		Catalog: *catalog, BaselineDDL: *baselineDDL, CandidateDDL: *candidateDDL,
		Report: planReportOptions{
			Backend: "omni", Format: reference.FormatCurrent, RenderMode: reference.RenderModePlan,
			Summary: *summary, Stable: *stable, DropCreatedDatabases: *dropCreatedDatabases, RuntimeTargets: *runtimeTargets, OmniTag: *omniTag, Identity: identity,
			Optimizer: planReportOptimizerEnvironment{
				Version:           strings.TrimSpace(*optimizerVersion),
				StatisticsPackage: strings.TrimSpace(*optimizerStatisticsPackage),
			},
		},
	}
	sides, err := preparePlanCompareSides(config, filepath.Dir(*configPath), opts)
	if err != nil {
		return err
	}
	report, err := runPlanCompareSides(context.Background(), sides, opts, defaultPlanReportRuntimeDeps(), nil)
	if err != nil {
		return err
	}
	report.Input.ConfigSHA256 = configDigest
	return errors.Join(writePlanCompareReport(stdout, report, *output), planCompareCleanupErrors(sides))
}

// planCompareInputSide is one prepared side: the config with the catalog's DDL
// replaced, its offline plan restricted to that catalog, and the report.
type planCompareInputSide struct {
	label     string
	config    querygen.QueryCodegenConfig
	plan      *querygen.QueryCodegenPlan
	baseDir   string
	ddlDigest string
	report    planReport
}

// preparePlanCompareSides validates the inputs and builds both offline plans
// before any runtime starts.
func preparePlanCompareSides(config querygen.QueryCodegenConfig, baseDir string, opts planCompareOptions) ([2]*planCompareInputSide, error) {
	var sides [2]*planCompareInputSide
	index := slices.IndexFunc(config.Schemas, func(s querygen.QueryCodegenSchema) bool { return s.Name == opts.Catalog })
	if index < 0 {
		return sides, fmt.Errorf("catalog %q was not found", opts.Catalog)
	}
	if config.Schemas[index].Dialect != "spanner" {
		return sides, fmt.Errorf("catalog %q has dialect %q; plan-compare supports Spanner GoogleSQL catalogs", opts.Catalog, config.Schemas[index].Dialect)
	}
	for i, side := range []struct{ label, ddl string }{{"baseline", opts.BaselineDDL}, {"candidate", opts.CandidateDDL}} {
		path, err := filepath.Abs(side.ddl)
		if err != nil {
			return sides, err
		}
		digest, err := planReportFileDigest(path)
		if err != nil {
			return sides, fmt.Errorf("--%s-ddl: %w", side.label, err)
		}
		sideConfig := config
		sideConfig.Schemas = slices.Clone(config.Schemas)
		sideConfig.Schemas[index].DDL = path
		plan := querygen.BuildQueryCodegenReportPlan(sideConfig, baseDir)
		configQueries := queryCodegenQueriesByName(sideConfig.Queries)
		plan.Queries = slices.DeleteFunc(plan.Queries, func(q querygen.QueryCodegenPlanQuery) bool {
			return q.Catalog != opts.Catalog || !planReportFederatedQueryIsZero(planReportConfigQuery(configQueries, q).Federated)
		})
		plan.Writes = slices.DeleteFunc(plan.Writes, func(w querygen.QueryCodegenPlanWrite) bool { return w.Catalog != opts.Catalog })
		sides[i] = &planCompareInputSide{label: side.label, config: sideConfig, plan: plan, baseDir: baseDir, ddlDigest: digest}
	}
	if len(sides[0].plan.Queries) == 0 && len(sides[1].plan.Queries) == 0 {
		return sides, fmt.Errorf("catalog %q has no query or write targets", opts.Catalog)
	}
	return sides, nil
}

// runPlanCompareSides plans both sides on one runtime. open replaces the
// analyzer for tests; nil uses each side's own random database.
func runPlanCompareSides(ctx context.Context, sides [2]*planCompareInputSide, opts planCompareOptions, deps planReportRuntimeDeps, open planReportOpenAnalyzer) (report planCompareReport, err error) {
	var runtime spanemuboost.RuntimeHandle
	needsRuntime := planReportNeedsRuntime(sides[0].config, sides[0].plan) || planReportNeedsRuntime(sides[1].config, sides[1].plan)
	reportOpts := opts.Report
	if needsRuntime {
		selected, err := selectPlanReportRuntime(reportOpts, sides[0].baseDir, deps)
		if err != nil {
			return report, err
		}
		if selected.Close {
			defer func() {
				if closeErr := closePlanReportRuntime(selected.Runtime); closeErr != nil {
					err = errors.Join(err, fmt.Errorf("close runtime: %w", closeErr))
				}
			}()
		}
		runtime, reportOpts.Identity = selected.Runtime, selected.Identity
	} else {
		if err := validateUnusedOmniTag(reportOpts, deps); err != nil {
			return report, err
		}
		reportOpts.Identity = attachedPlanReportIdentity("omni", reportOpts.Identity)
	}
	if open == nil {
		open = func(ctx context.Context, runtime spanemuboost.RuntimeHandle, schema querygen.QueryCodegenSchema, baseDir string, descriptors *spanalyzer.ProtoDescriptorSet, optimizer planReportOptimizer) (planReportAnalyzer, error) {
			return openPlanReportAnalyzer(ctx, runtime, schema, baseDir, descriptors, optimizer, reportOpts.DropCreatedDatabases)
		}
	}
	for _, side := range sides {
		side.report, err = buildPlanReportWithAnalyzer(ctx, side.config, side.plan, side.baseDir, reportOpts, runtime, open)
		if err != nil {
			return report, fmt.Errorf("%s: %w", side.label, err)
		}
		if err := validatePlanReportInvariants(side.report); err != nil {
			return report, fmt.Errorf("%s: %w", side.label, err)
		}
		if reportOpts.Stable {
			// Backend messages may include random database names and request IDs.
			// Keep the structured failure status on both comparison projections.
			for i := range side.report.Queries {
				side.report.Queries[i].Error = ""
			}
		}
	}
	report = comparePlanReports(sides, opts.Catalog)
	report.BackendIdentity, report.Optimizer = sides[0].report.BackendIdentity, sides[0].report.Optimizer
	return report, nil
}

// comparePlanReports aligns targets by their stable target ID, which
// includes the variant identity.
func comparePlanReports(sides [2]*planCompareInputSide, catalog string) planCompareReport {
	report := planCompareReport{
		ReportVersion: planCompareVersionV1Alpha,
		Catalog:       catalog,
		Input:         planCompareInput{BaselineDDLSHA256: sides[0].ddlDigest, CandidateDDLSHA256: sides[1].ddlDigest},
		Summary:       map[string]int{},
		Targets:       []planCompareTarget{},
	}
	bySide := [2]map[string]int{{}, {}}
	var order []string
	bindings := [2]map[string]string{}
	for i, side := range sides {
		bindings[i] = planCompareBindingDigests(side.config, side.plan)
		for j, query := range side.report.Queries {
			if _, seen := bySide[0][query.TargetID]; !seen && bySide[1][query.TargetID] == 0 && !slices.Contains(order, query.TargetID) {
				order = append(order, query.TargetID)
			}
			bySide[i][query.TargetID] = j + 1
		}
	}
	for _, id := range order {
		target := planCompareTarget{TargetID: id}
		var queries [2]*planReportQuery
		for i, side := range sides {
			if position := bySide[i][id]; position != 0 {
				query := &side.report.Queries[position-1]
				queries[i] = query
				target.Name, target.Scope = query.Name, query.Scope
				compared := &planCompareSide{
					Status: query.Status, Error: query.Error, SQLSHA256: query.SQLSHA256, BindingsSHA256: bindings[i][id],
					DDLSHA256: query.DDLSHA256, OperatorTreeSHA256: query.OperatorTreeSHA256, Scans: []planCompareScan{},
				}
				for _, path := range query.AccessPaths {
					compared.Scans = append(compared.Scans, planCompareScan{
						ScanIndex: path.ScanIndex, ScanTarget: path.ScanTarget, ScanTargetKind: path.ScanTargetKind, BaseTable: path.BaseTable,
					})
				}
				if i == 0 {
					target.Baseline = compared
				} else {
					target.Candidate = compared
				}
			}
		}
		switch {
		case queries[0] == nil:
			target.Status = planCompareMissingBaseline
		case queries[1] == nil:
			target.Status = planCompareMissingCandidate
		case target.Baseline.SQLSHA256 != target.Candidate.SQLSHA256 || target.Baseline.BindingsSHA256 != target.Candidate.BindingsSHA256:
			target.Status = planCompareAnalysisMismatch
		case queries[0].Status != planReportStatusOK || queries[1].Status != planReportStatusOK:
			target.Status = planCompareError
		default:
			target.Status = planCompareDifferentPlan
			if queries[0].OperatorTreeSHA256 == queries[1].OperatorTreeSHA256 {
				target.Status = planCompareSamePlan
			}
			left, _ := json.Marshal(queries[0].AccessPaths)
			right, _ := json.Marshal(queries[1].AccessPaths)
			equal := string(left) == string(right)
			target.AccessPathsEqual = &equal
		}
		report.Summary[target.Status]++
		report.Targets = append(report.Targets, target)
	}
	for i, side := range sides {
		var artifact any = side.report
		if side.report.Summary {
			artifact = summarizePlanReport(side.report)
		}
		if i == 0 {
			report.Sides.Baseline = artifact
		} else {
			report.Sides.Candidate = artifact
		}
	}
	return report
}

// planCompareBindingDigests digests each target's bound parameter names and
// declared types, in the same scope rules plan-report uses to bind them.
// Choice selectors become SQL, not bind parameters, so they are excluded.
func planCompareBindingDigests(config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan) map[string]string {
	out := map[string]string{}
	if plan == nil {
		return out
	}
	configQueries := queryCodegenQueriesByName(config.Queries)
	for _, query := range querygen.ExpandPlanReportQueries(plan.Queries) {
		reportQuery, params := initialReportQuery(query, planReportConfigQuery(configQueries, query))
		var typed []string
		for _, param := range params {
			switch strings.ToLower(strings.TrimSpace(param.Optional)) {
			case "orderby_choice", "sql_choice":
				continue
			}
			typed = append(typed, param.Name+"\x00"+strings.TrimSpace(param.Type))
		}
		sort.Strings(typed)
		out[reportQuery.TargetID] = planReportDigest(strings.Join(typed, "\x01"))
	}
	return out
}

func planCompareCleanupErrors(sides [2]*planCompareInputSide) error {
	var errs []error
	for _, side := range sides {
		for _, warning := range side.report.Warnings {
			if warning.ID == "plan-report-cleanup-error" {
				errs = append(errs, fmt.Errorf("%s cleanup failed: %s", side.label, warning.Message))
			}
		}
	}
	return errors.Join(errs...)
}
