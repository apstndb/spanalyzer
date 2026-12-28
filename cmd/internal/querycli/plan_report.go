package querycli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"cloud.google.com/go/civil"
	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanalyzer/internal/workload"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/apstndb/spanemuboost"
	"github.com/apstndb/spannerplan/plantree/reference"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func runPlanReport(name string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(flagOutput(args, stdout, stderr))
	configPath := fs.String("config", "spanner-query-gen.yaml", "query code generation config file")
	extractionFile := fs.String("extraction-manifest", "", "config-relative JSON file of caller-declared SQL origins and unanalysed source ranges")
	seekTarget := fs.String("seek-compare", "", "compare SEEKABLE_KEY_SIZE for one registered query name or target ID")
	indexTarget := fs.String("index-compare", "", "compare the optimizer choice, base table and declared secondary indexes for a registered query or a write/<Name> UPDATE or DELETE")
	indexTable := fs.String("index-table", "", "physical table name or alias to vary for --index-compare")
	indexOccurrence := fs.Int("index-occurrence", 0, "1-based occurrence among matching tables in SQL text order for --index-compare")
	indexFile := fs.String("index-compare-file", "", "config-relative JSON list of --index-compare targets, each with optional table and occurrence selectors")
	seekSizes := fs.String("seekable-key-sizes", "", "comma-separated explicit sizes for --seek-compare (default 0,1,2,3,4)")
	output := fs.String("output", "markdown", "report output format: markdown, yaml, or json")
	includeTree := fs.Bool("include-rendered-tree", false, "in full JSON, also expose the existing plan and variant label as rendered_tree and variant_label")
	summary := fs.Bool("summary", false, "emit a lightweight JSON/YAML summary without rendered plans, SQL, or operator graphs")
	backend := fs.String("backend", "omni", "runtime backend: omni")
	dropCreatedDatabases := fs.Bool("drop-created-databases", false, "drop databases created by this command when closing clients; default retains random databases on attached endpoints")
	omniTag := fs.String("omni-tag", "", "cold-start Omni tag from the selected registry (omit to use its default)")
	runtimeTargets := fs.String("runtime-targets", "", "runtime target registry file for cold starts; default uses pins bundled with this binary")
	renderFormat := fs.String("format", "current", "spannerplan tree format: current, traditional, or compact")
	annotate := fs.String("annotate", "", "rendered annotation: seekability (k/N compares backend width with schema key width; prefix coverage is separate)")
	wrapWidth := fs.Int("wrap-width", 0, "maximum rendered plan width; 0 disables wrapping")
	stable := fs.Bool("stable", false, "omit volatile metadata from report output")
	var versions optimizerVersions
	versions.bind(fs)
	optimizerVersion := fs.String("optimizer-version", "", "Spanner optimizer version to pass to AnalyzeQuery")
	optimizerStatisticsPackage := fs.String("optimizer-statistics-package", "", "Spanner optimizer statistics package to pass to AnalyzeQuery")
	backendVersion := fs.String("backend-version", "", "attached-endpoint identity assertion, or a cold-start check that must match the configured Omni pin tag")
	backendImageDigest := fs.String("backend-image-digest", "", "attached-endpoint identity assertion, or a cold-start check that must match the configured Omni pin digest, for example sha256:<64 hex chars>")
	requireTargets := fs.Bool("require-targets", false, "fail when no Spanner query targets are available")
	requireOptimizerPinning := fs.Bool("require-optimizer-pinning", false, "fail when optimizer version or statistics package is not pinned")
	contractsPath := fs.String("contracts", "", "experimental plan contracts YAML file")
	checkContracts := fs.Bool("check", false, "evaluate --contracts and fail when a contract is violated")
	mutationFacts := fs.String("mutation-facts-file", "", "JSON one-row scenarios keyed by write name and API")
	mutationIndexes := fs.String("mutation-indexes-file", "", "JSON complete regular-index snapshots keyed by catalog")
	measureMutationCounts := fs.Bool("measure-mutation-counts", false, "commit explicit one-row scenarios only in command-created fixture databases and check CommitStats against intervals")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	if versions != nil {
		if err := versions.checkFlags(fs, "config", "output", "backend", "drop-created-databases", "backend-version", "backend-image-digest", "require-targets"); err != nil {
			return err
		}
		switch *output {
		case "markdown", "md", "json", "yaml":
		default:
			return fmt.Errorf("unsupported --output %q", *output)
		}
		var request profileOptimizerRequest
		if err := request.resolveStatisticsPackage(*optimizerStatisticsPackage, os.Getenv); err != nil {
			return err
		}
		*optimizerStatisticsPackage = request.StatisticsPackage
	}
	comparisonTarget := strings.TrimSpace(*seekTarget)
	if comparisonTarget == "" && *seekSizes != "" {
		return fmt.Errorf("--seekable-key-sizes requires --seek-compare")
	}
	occurrenceSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "index-occurrence" {
			occurrenceSet = true
		}
	})
	if occurrenceSet && (*indexOccurrence < 1 || *indexTarget == "") {
		return fmt.Errorf("--index-occurrence requires --index-compare and a positive position")
	}
	if *indexTable != "" && *indexTarget == "" {
		return fmt.Errorf("--index-table requires --index-compare")
	}
	if *indexTarget != "" && (comparisonTarget != "" || *measureMutationCounts) {
		return fmt.Errorf("--index-compare is incompatible with --seek-compare and mutation measurement")
	}
	if *indexFile != "" {
		if *indexTarget != "" || *indexTable != "" || occurrenceSet {
			return fmt.Errorf("--index-compare-file replaces --index-compare, --index-table and --index-occurrence")
		}
		if comparisonTarget != "" || *measureMutationCounts {
			return fmt.Errorf("--index-compare-file is incompatible with --seek-compare and mutation measurement")
		}
	}
	var explicitSeekSizes []int
	if comparisonTarget != "" {
		if *measureMutationCounts {
			return fmt.Errorf("--seek-compare cannot measure mutations")
		}
		var err error
		explicitSeekSizes, err = parseSeekableKeySizes(*seekSizes)
		if err != nil {
			return err
		}
	}
	if *includeTree && (*summary || *output != "json") {
		return errors.New("--include-rendered-tree requires --output json without --summary")
	}
	if *summary && *output != "json" && *output != "yaml" {
		return fmt.Errorf("--summary requires --output json or yaml")
	}
	if strings.ToLower(strings.TrimSpace(*backend)) != "omni" {
		return fmt.Errorf("unsupported --backend %q; use omni", *backend)
	}
	if *checkContracts && strings.TrimSpace(*contractsPath) == "" {
		return fmt.Errorf("--check requires --contracts")
	}
	if strings.TrimSpace(*annotate) != "" && strings.TrimSpace(*annotate) != "seekability" {
		return fmt.Errorf("unsupported --annotate %q; use seekability", *annotate)
	}
	format, err := reference.ParseFormat(*renderFormat)
	if err != nil {
		return err
	}
	identity, err := planReportBackendIdentityFromFlags(strings.ToLower(strings.TrimSpace(*backend)), *backendVersion, *backendImageDigest)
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
	baseDir := filepath.Dir(*configPath)
	// Reject malformed contracts before SQL analysis or starting a backend.
	var contracts planContractsFile
	var contractDigest, resolvedContractsPath string
	if strings.TrimSpace(*contractsPath) != "" {
		resolvedContractsPath = resolveOutputPath(baseDir, *contractsPath)
		contracts, err = readPlanContracts(resolvedContractsPath)
		if err != nil {
			return err
		}
		contractDigest, err = planReportFileDigest(resolvedContractsPath)
		if err != nil {
			return err
		}
	}

	plan := querygen.BuildQueryCodegenReportPlan(config, baseDir)
	mutationInputs, mutationInputDigests, err := readQuerygenMutationInputs(baseDir, *mutationFacts, *mutationIndexes)
	if err != nil {
		return err
	}
	if *measureMutationCounts {
		if len(mutationInputs.Writes) == 0 {
			return fmt.Errorf("--measure-mutation-counts requires explicit scenarios in --mutation-facts-file")
		}
		for name, methods := range mutationInputs.Writes {
			if len(methods) == 0 {
				return fmt.Errorf("write %s has no measurement scenarios", name)
			}
		}
	}
	if err := querygen.RefinePlanMutationCounts(plan, config, baseDir, mutationInputs); err != nil {
		return err
	}

	if *indexTarget != "" {
		if err := prepareIndexComparison(config, plan, baseDir, *indexTarget, *indexTable, *indexOccurrence); err != nil {
			return err
		}
	}
	var indexGroups []planReportIndexComparisonTarget
	var indexFileDigest string
	if *indexFile != "" {
		selectors, digest, err := readIndexCompareFile(resolveOutputPath(baseDir, *indexFile))
		if err != nil {
			return err
		}
		if indexGroups, err = prepareIndexComparisons(config, plan, baseDir, selectors); err != nil {
			return err
		}
		indexFileDigest = digest
	}
	var seekComparison *seekComparisonOptions
	if comparisonTarget != "" {
		seekComparison, err = prepareSeekComparison(config, plan, comparisonTarget, explicitSeekSizes)
		if err != nil {
			return err
		}
	}

	extraction, err := readExtractionManifest(baseDir, *extractionFile, config, plan)
	if err != nil {
		return err
	}
	report, err := buildPlanReport(context.Background(), config, plan, baseDir, planReportOptions{
		Versions:              versions,
		SeekComparison:        seekComparison,
		MutationInputs:        mutationInputs,
		MeasureMutationCounts: *measureMutationCounts,
		Backend:               strings.ToLower(strings.TrimSpace(*backend)),
		Format:                format,
		RenderMode:            reference.RenderModePlan,
		WrapWidth:             *wrapWidth,
		AnnotateSeekability:   strings.TrimSpace(*annotate) == "seekability",
		Stable:                *stable,
		Summary:               *summary,
		DropCreatedDatabases:  *dropCreatedDatabases,
		RuntimeTargets:        *runtimeTargets,
		OmniTag:               *omniTag,
		Identity:              identity,
		Optimizer: planReportOptimizerEnvironment{
			Version:           strings.TrimSpace(*optimizerVersion),
			StatisticsPackage: strings.TrimSpace(*optimizerStatisticsPackage),
		},
	})
	if err != nil {
		return err
	}
	report.Extraction = extraction
	report.IndexComparisonTarget = *indexTarget
	report.IndexComparisonTargets = indexGroups
	report.Input.IndexCompareFileSHA256 = indexFileDigest
	report.Input.ConfigSHA256 = configDigest
	report.Input.MutationFactsSHA256 = mutationInputDigests["facts"]
	report.Input.MutationIndexesSHA256 = mutationInputDigests["indexes"]
	if strings.TrimSpace(*contractsPath) != "" {
		if err := applyPlanContracts(&report, contracts); err != nil {
			return err
		}
		report.Input.ContractFileSHA256 = contractDigest
		report.Input.ContractFilePath = planReportStableInputPath(baseDir, resolvedContractsPath, *contractsPath, report.Stable)
		if *checkContracts {
			report.ContractEvalMode = planContractEvaluationModeCheck
			addPlanReportContractCheckWarnings(&report)
		} else {
			report.ContractEvalMode = planContractEvaluationModeReportOnly
		}
	}
	if *includeTree {
		report.includeRenderedTrees()
	}
	var operationErrors []error
	if versions != nil {
		matrix := buildPlanOptimizerMatrix(report, versions, *optimizerStatisticsPackage)
		if err := writePlanOptimizerMatrix(stdout, *output, matrix); err != nil {
			return err
		}
		if !matrix.OptimizerMatrix.Complete {
			operationErrors = append(operationErrors, errors.New("incomplete optimizer matrix: see each target and version in the report"))
		}
	} else if err := writePlanReport(stdout, *output, report); err != nil {
		return err
	}
	for _, warning := range report.Warnings {
		if reason := planReportOperationFailure(warning.ID); reason != "" {
			operationErrors = append(operationErrors, fmt.Errorf("%s: %s", reason, warning.Message))
		}
	}
	if len(operationErrors) > 0 {
		return errors.Join(operationErrors...)
	}
	if *requireTargets && report.Status == planReportStatusNoTargets {
		return fmt.Errorf("plan-report found no Spanner query targets")
	}
	if *requireOptimizerPinning {
		if warnings := planReportOptimizerPinningWarnings(report); len(warnings) > 0 {
			return fmt.Errorf("optimizer pinning is required but not satisfied: %s", strings.Join(warnings, ", "))
		}
	}
	if *checkContracts {
		if failures := planReportContractCheckFailureCount(report); failures > 0 {
			return fmt.Errorf("plan contract check failed: %d failed or not evaluated contract(s)", failures)
		}
	}
	return nil
}

// These warnings make the producer fail even when every target succeeded.
// Offline views can report the reason without exposing the original message.
func planReportOperationFailure(id string) string {
	switch id {
	case "mutation-count-measurement-failed":
		return "mutation count measurement failed"
	case "mutation-index-snapshot-rejected":
		return "mutation index snapshot rejected"
	case "plan-report-cleanup-error":
		return "plan-report cleanup failed"
	default:
		return ""
	}
}

type planReportOptions struct {
	Versions              optimizerVersions
	SeekComparison        *seekComparisonOptions
	MutationInputs        querygen.MutationCountInputs
	MeasureMutationCounts bool
	AnnotateSeekability   bool
	Backend               string
	Format                reference.Format
	RenderMode            reference.RenderMode
	WrapWidth             int
	Stable                bool
	Summary               bool
	DropCreatedDatabases  bool
	RuntimeTargets        string
	OmniTag               string
	Identity              planReportBackendIdentity
	Optimizer             planReportOptimizerEnvironment
}

const (
	planReportStatusOK        = "ok"
	planReportStatusNoTargets = "no_targets"

	planContractStatusPass         = plancontract.StatusPass
	planContractStatusFail         = plancontract.StatusFail
	planContractStatusNotEvaluated = plancontract.StatusNotEvaluated

	planReportVersionV1Alpha      = "v1alpha-plan-report-v1"
	planReportOperatorTreeVersion = "v1alpha.4"

	planReportIdentitySourceRuntimeTargets     = "runtime_targets"
	planReportIdentitySourceManual             = "manual"
	planReportIdentitySourceExternalUnverified = "external_unverified"
	planReportFamilyMappingVersion             = "v1alpha.2"
	planContractFileVersionV1Alpha             = plancontract.FileVersionV1Alpha
	planContractEvaluatorVersion               = plancontract.CurrentEvaluatorVersion
	planContractStabilityNormalized            = plancontract.StabilityNormalized
	planContractStabilityRawPlan               = plancontract.StabilityRawPlan

	planContractEvaluationModeNone       = plancontract.EvaluationModeNone
	planContractEvaluationModeReportOnly = plancontract.EvaluationModeReportOnly
	planContractEvaluationModeCheck      = plancontract.EvaluationModeCheck

	planContractFailureKindViolation             = plancontract.FailureKindViolation
	planContractFailureKindClassificationUnknown = plancontract.FailureKindClassificationUnknown
	planContractReasonTargetNotFound             = plancontract.ReasonTargetNotFound
	planContractReasonTargetError                = plancontract.ReasonTargetError
	planContractReasonEvaluationError            = plancontract.ReasonEvaluationError
)

const (
	planContractIdentifierPattern = plancontract.IdentifierPattern
	planContractTargetIDPattern   = plancontract.TargetIDPattern
)

type planReport struct {
	IndexComparisonTarget string `json:"index_comparison_target,omitempty" yaml:"index_comparison_target,omitempty"`
	// IndexComparisonTargets groups the variants of --index-compare-file.
	IndexComparisonTargets []planReportIndexComparisonTarget `json:"index_comparison_targets,omitempty" yaml:"index_comparison_targets,omitempty"`
	Summary                bool                              `json:"-" yaml:"-"`
	ReportVersion          string                            `json:"report_version" yaml:"report_version"`
	Status                 string                            `json:"status" yaml:"status"`
	Backend                string                            `json:"backend" yaml:"backend"`
	CreatedDatabaseCleanup string                            `json:"created_database_cleanup,omitempty" yaml:"created_database_cleanup,omitempty"`
	Input                  planReportInput                   `json:"input" yaml:"input"`
	Extraction             *extractionEvidence               `json:"extraction,omitempty" yaml:"extraction,omitempty"`
	PlanSource             planReportPlanSource              `json:"plan_source" yaml:"plan_source"`
	BackendIdentity        planReportBackendIdentity         `json:"backend_identity" yaml:"backend_identity"`
	Normalization          planReportNormalization           `json:"normalization" yaml:"normalization"`
	TargetSummary          planReportTargetSummary           `json:"target_summary" yaml:"target_summary"`
	Format                 string                            `json:"format" yaml:"format"`
	RenderMode             string                            `json:"render_mode" yaml:"render_mode"`
	Stable                 bool                              `json:"stable" yaml:"stable"`
	Queries                []planReportQuery                 `json:"queries" yaml:"queries"`
	ContractEvalMode       string                            `json:"contract_evaluation_mode" yaml:"contract_evaluation_mode"`
	ContractFileVersion    string                            `json:"contract_file_version,omitempty" yaml:"contract_file_version,omitempty"`
	ContractEvaluator      string                            `json:"contract_evaluator_version,omitempty" yaml:"contract_evaluator_version,omitempty"`
	ContractEvaluations    []planContractEvaluation          `json:"contract_evaluations,omitempty" yaml:"contract_evaluations,omitempty"`
	ContractSummary        *planContractEvaluationSummary    `json:"contract_summary,omitempty" yaml:"contract_summary,omitempty"`
	Warnings               []planReportDiagnostic            `json:"warnings" yaml:"warnings"`
	Optimizer              planReportOptimizer               `json:"optimizer" yaml:"optimizer"`
}

type planReportInput struct {
	MutationFactsSHA256    string `json:"mutation_facts_sha256,omitempty" yaml:"mutation_facts_sha256,omitempty"`
	MutationIndexesSHA256  string `json:"mutation_indexes_sha256,omitempty" yaml:"mutation_indexes_sha256,omitempty"`
	ConfigSHA256           string `json:"config_sha256,omitempty" yaml:"config_sha256,omitempty"`
	IndexCompareFileSHA256 string `json:"index_compare_file_sha256,omitempty" yaml:"index_compare_file_sha256,omitempty"`
	ContractFileSHA256     string `json:"contract_file_sha256,omitempty" yaml:"contract_file_sha256,omitempty"`
	ContractFilePath       string `json:"contract_file_path,omitempty" yaml:"contract_file_path,omitempty"`
}

type planReportPlanSource struct {
	Backend    string `json:"backend" yaml:"backend"`
	API        string `json:"api" yaml:"api"`
	RenderTool string `json:"render_tool" yaml:"render_tool"`
}

type planReportBackendIdentity struct {
	Kind        string `json:"kind" yaml:"kind"`
	Version     string `json:"version" yaml:"version"`
	ImageDigest string `json:"image_digest" yaml:"image_digest"`
	Source      string `json:"source" yaml:"source"`
}

type planReportNormalization struct {
	AccessPathsVersion           string                     `json:"access_paths_version" yaml:"access_paths_version"`
	OperatorTreeVersion          string                     `json:"operator_tree_version" yaml:"operator_tree_version"`
	OperatorFamilyMappingVersion string                     `json:"operator_family_mapping_version" yaml:"operator_family_mapping_version"`
	CELInputDefaults             planReportCELInputDefaults `json:"cel_input_defaults" yaml:"cel_input_defaults"`
}

type planReportCELInputDefaults struct {
	OptionalString  string   `json:"optional_string" yaml:"optional_string"`
	OptionalBoolean bool     `json:"optional_boolean" yaml:"optional_boolean"`
	AppliesTo       []string `json:"applies_to" yaml:"applies_to"`
}

type planReportTargetSummary struct {
	IncludedCount int                        `json:"included_count" yaml:"included_count"`
	Planned       int                        `json:"planned" yaml:"planned"`
	Errors        int                        `json:"errors" yaml:"errors"`
	Skipped       int                        `json:"skipped" yaml:"skipped"`
	Excluded      []planReportExcludedTarget `json:"excluded" yaml:"excluded"`
}

type planReportExcludedTarget struct {
	ID      string `json:"id" yaml:"id"`
	Query   string `json:"query" yaml:"query"`
	Catalog string `json:"catalog,omitempty" yaml:"catalog,omitempty"`
	Scope   string `json:"scope" yaml:"scope"`
	Reason  string `json:"reason" yaml:"reason"`
}

type planReportQuery struct {
	versionRows           []optimizerMatrixRow
	includeRenderedTree   bool
	MutationCounts        map[string]spanalyzer.MutationCountReport `json:"mutation_counts,omitempty" yaml:"mutation_counts,omitempty"`
	MutationCountError    string                                    `json:"mutation_count_error,omitempty" yaml:"mutation_count_error,omitempty"`
	Variant               *querygen.QueryCodegenPlanQueryVariant    `json:"variant,omitempty" yaml:"variant,omitempty"`
	SeekComparison        *planReportSeekComparison                 `json:"seek_comparison,omitempty" yaml:"seek_comparison,omitempty"`
	TargetID              string                                    `json:"target_id" yaml:"target_id"`
	Name                  string                                    `json:"name" yaml:"name"`
	Catalog               string                                    `json:"catalog" yaml:"catalog"`
	Scope                 string                                    `json:"scope,omitempty" yaml:"scope,omitempty"`
	Kind                  string                                    `json:"kind" yaml:"kind"`
	Status                string                                    `json:"status" yaml:"status"`
	SQL                   string                                    `json:"sql,omitempty" yaml:"sql,omitempty"`
	SQLSHA256             string                                    `json:"sql_sha256,omitempty" yaml:"sql_sha256,omitempty"`
	DDLSHA256             string                                    `json:"ddl_sha256,omitempty" yaml:"ddl_sha256,omitempty"`
	ProtoDescriptorSHA256 string                                    `json:"proto_descriptor_sha256,omitempty" yaml:"proto_descriptor_sha256,omitempty"`
	OperatorTreeSHA256    string                                    `json:"operator_tree_sha256,omitempty" yaml:"operator_tree_sha256,omitempty"`
	OperatorFamilies      []string                                  `json:"operator_families,omitempty" yaml:"operator_families,omitempty"`
	OperatorCounts        *operatorCounts                           `json:"operator_counts,omitempty" yaml:"operator_counts,omitempty"`
	OperatorFamilyCounts  map[string]int                            `json:"operator_family_counts,omitempty" yaml:"operator_family_counts,omitempty"`
	NormalizedOperators   []planReportOperator                      `json:"normalized_operators,omitempty" yaml:"normalized_operators,omitempty"`
	OperatorEdges         []planReportOperatorEdge                  `json:"operator_edges,omitempty" yaml:"operator_edges,omitempty"`
	AccessPaths           []planReportAccessPath                    `json:"access_paths,omitempty" yaml:"access_paths,omitempty"`
	ReferenceOrigins      []planReportReferenceOrigin               `json:"reference_origins,omitempty" yaml:"reference_origins,omitempty"`
	ComputedFields        []planReportComputedField                 `json:"computed_fields,omitempty" yaml:"computed_fields,omitempty"`
	Plan                  string                                    `json:"plan,omitempty" yaml:"plan,omitempty"`
	Error                 string                                    `json:"error,omitempty" yaml:"error,omitempty"`
	OptimizerNotPinned    bool                                      `json:"optimizer_not_pinned,omitempty" yaml:"optimizer_not_pinned,omitempty"`
	PlanEnvironmentNotes  []string                                  `json:"plan_environment_notes,omitempty" yaml:"plan_environment_notes,omitempty"`
	ClassificationNotes   []planReportDiagnostic                    `json:"classification_warnings,omitempty" yaml:"classification_warnings,omitempty"`
	RawPlan               *spannerpb.QueryPlan                      `json:"-" yaml:"-"`
}

type serializedPlanReportQuery struct {
	RenderedTree          string                                    `json:"rendered_tree,omitempty" yaml:"-"`
	VariantLabel          string                                    `json:"variant_label,omitempty" yaml:"-"`
	MutationCounts        map[string]spanalyzer.MutationCountReport `json:"mutation_counts,omitempty" yaml:"mutation_counts,omitempty"`
	MutationCountError    string                                    `json:"mutation_count_error,omitempty" yaml:"mutation_count_error,omitempty"`
	Variant               *querygen.QueryCodegenPlanQueryVariant    `json:"variant,omitempty" yaml:"variant,omitempty"`
	SeekComparison        *planReportSeekComparison                 `json:"seek_comparison,omitempty" yaml:"seek_comparison,omitempty"`
	TargetID              string                                    `json:"target_id" yaml:"target_id"`
	Name                  string                                    `json:"name" yaml:"name"`
	Catalog               string                                    `json:"catalog" yaml:"catalog"`
	Scope                 string                                    `json:"scope,omitempty" yaml:"scope,omitempty"`
	Kind                  string                                    `json:"kind" yaml:"kind"`
	Status                string                                    `json:"status" yaml:"status"`
	SQL                   string                                    `json:"sql,omitempty" yaml:"sql,omitempty"`
	SQLSHA256             string                                    `json:"sql_sha256,omitempty" yaml:"sql_sha256,omitempty"`
	DDLSHA256             string                                    `json:"ddl_sha256,omitempty" yaml:"ddl_sha256,omitempty"`
	ProtoDescriptorSHA256 string                                    `json:"proto_descriptor_sha256,omitempty" yaml:"proto_descriptor_sha256,omitempty"`
	OperatorTreeSHA256    string                                    `json:"operator_tree_sha256,omitempty" yaml:"operator_tree_sha256,omitempty"`
	OperatorFamilies      []string                                  `json:"operator_families,omitempty" yaml:"operator_families,omitempty"`
	OperatorCounts        *operatorCounts                           `json:"operator_counts,omitempty" yaml:"operator_counts,omitempty"`
	OperatorFamilyCounts  map[string]int                            `json:"operator_family_counts,omitempty" yaml:"operator_family_counts,omitempty"`
	NormalizedOperators   []planReportOperator                      `json:"normalized_operators,omitempty" yaml:"normalized_operators,omitempty"`
	OperatorEdges         interface{}                               `json:"operator_edges,omitempty" yaml:"operator_edges,omitempty"`
	AccessPaths           interface{}                               `json:"access_paths,omitempty" yaml:"access_paths,omitempty"`
	ReferenceOrigins      []planReportReferenceOrigin               `json:"reference_origins,omitempty" yaml:"reference_origins,omitempty"`
	ComputedFields        []planReportComputedField                 `json:"computed_fields,omitempty" yaml:"computed_fields,omitempty"`
	Plan                  string                                    `json:"plan,omitempty" yaml:"plan,omitempty"`
	Error                 string                                    `json:"error,omitempty" yaml:"error,omitempty"`
	OptimizerNotPinned    bool                                      `json:"optimizer_not_pinned,omitempty" yaml:"optimizer_not_pinned,omitempty"`
	PlanEnvironmentNotes  []string                                  `json:"plan_environment_notes,omitempty" yaml:"plan_environment_notes,omitempty"`
	ClassificationNotes   []planReportDiagnostic                    `json:"classification_warnings,omitempty" yaml:"classification_warnings,omitempty"`
}

// Add aliases only after contract evaluation. Keep the canonical target,
// normalization and ordinary JSON/YAML representation unchanged.
func (report *planReport) includeRenderedTrees() {
	for i := range report.Queries {
		report.Queries[i].includeRenderedTree = true
	}
}

func (q planReportQuery) MarshalJSON() ([]byte, error) {
	return json.Marshal(q.serialized())
}

func (q planReportQuery) MarshalYAML() (interface{}, error) {
	return q.serialized(), nil
}

func (q planReportQuery) serialized() serializedPlanReportQuery {
	var operatorEdges, accessPaths interface{}
	if q.Status == "ok" {
		edges := q.OperatorEdges
		if edges == nil {
			edges = []planReportOperatorEdge{}
		}
		operatorEdges = edges
		paths := q.AccessPaths
		if paths == nil {
			paths = []planReportAccessPath{}
		}
		accessPaths = paths
	}
	var tree, label string
	if q.includeRenderedTree {
		tree = q.Plan
		if q.Variant != nil {
			label = q.Variant.Label
		}
	}
	return serializedPlanReportQuery{
		RenderedTree: tree, VariantLabel: label,
		MutationCounts:        q.MutationCounts,
		MutationCountError:    q.MutationCountError,
		Variant:               q.Variant,
		SeekComparison:        q.SeekComparison,
		TargetID:              q.TargetID,
		Name:                  q.Name,
		Catalog:               q.Catalog,
		Scope:                 q.Scope,
		Kind:                  q.Kind,
		Status:                q.Status,
		SQL:                   q.SQL,
		SQLSHA256:             q.SQLSHA256,
		DDLSHA256:             q.DDLSHA256,
		ProtoDescriptorSHA256: q.ProtoDescriptorSHA256,
		OperatorTreeSHA256:    q.OperatorTreeSHA256,
		OperatorFamilies:      q.OperatorFamilies,
		OperatorCounts:        q.OperatorCounts,
		OperatorFamilyCounts:  q.OperatorFamilyCounts,
		NormalizedOperators:   q.NormalizedOperators,
		OperatorEdges:         operatorEdges,
		AccessPaths:           accessPaths,
		ReferenceOrigins:      q.ReferenceOrigins,
		ComputedFields:        q.ComputedFields,
		Plan:                  q.Plan,
		Error:                 q.Error,
		OptimizerNotPinned:    q.OptimizerNotPinned,
		PlanEnvironmentNotes:  q.PlanEnvironmentNotes,
		ClassificationNotes:   q.ClassificationNotes,
	}
}

type planReportOperator = plancontract.Operator
type planReportOperatorEdge = plancontract.OperatorEdge
type planReportDiagnostic = plancontract.Diagnostic
type planReportOptimizer = plancontract.Optimizer
type planReportOptimizerEnvironment = plancontract.OptimizerEnvironment
type planReportOptimizerEffective = plancontract.OptimizerEffective

func buildPlanReport(ctx context.Context, config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan, baseDir string, opts planReportOptions) (report planReport, err error) {
	if !planReportNeedsRuntime(config, plan) && !opts.MeasureMutationCounts {
		if err := validateUnusedOmniTag(opts, defaultPlanReportRuntimeDeps()); err != nil {
			return planReport{}, err
		}
		opts.Identity = attachedPlanReportIdentity(emptyDefault(opts.Backend, "omni"), opts.Identity)
		return buildPlanReportWithRuntime(ctx, config, plan, baseDir, opts, nil)
	}
	selected, err := selectPlanReportRuntime(opts, baseDir, defaultPlanReportRuntimeDeps())
	if err != nil {
		return planReport{}, err
	}
	if selected.Close {
		defer func() {
			if closeErr := closePlanReportRuntime(selected.Runtime); closeErr != nil {
				report.Warnings = append(report.Warnings, planReportDiagnostic{ID: "plan-report-cleanup-error", Message: fmt.Sprintf("close runtime: %v", closeErr)})
			}
		}()
	}
	opts.Identity = selected.Identity
	return buildPlanReportWithRuntime(ctx, config, plan, baseDir, opts, selected.Runtime)
}

func planReportNeedsRuntime(config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan) bool {
	if plan == nil {
		return false
	}
	schemas := queryCodegenSchemasByName(config.Schemas)
	configQueries := queryCodegenQueriesByName(config.Queries)
	for _, query := range plan.Queries {
		if query.PlanningError != "" || query.ReportSkipReason != "" {
			continue
		}
		configQuery := planReportConfigQuery(configQueries, query)
		catalog := query.Catalog
		if !planReportFederatedQueryIsZero(configQuery.Federated) {
			catalog = configQuery.Federated.SpannerSource
		}
		schema, ok := schemas[catalog]
		if ok && schema.Dialect == "spanner" {
			return true
		}
	}
	return false
}

func buildPlanReportWithRuntime(ctx context.Context, config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan, baseDir string, opts planReportOptions, runtime spanemuboost.RuntimeHandle) (planReport, error) {
	open := func(ctx context.Context, runtime spanemuboost.RuntimeHandle, schema querygen.QueryCodegenSchema, baseDir string, descriptors *spanalyzer.ProtoDescriptorSet, optimizer planReportOptimizer) (planReportAnalyzer, error) {
		return openPlanReportAnalyzer(ctx, runtime, schema, baseDir, descriptors, optimizer, opts.DropCreatedDatabases)
	}
	return buildPlanReportWithAnalyzer(ctx, config, plan, baseDir, opts, runtime, open)
}

func buildPlanReportWithAnalyzer(ctx context.Context, config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan, baseDir string, opts planReportOptions, runtime spanemuboost.RuntimeHandle, open planReportOpenAnalyzer) (report planReport, err error) {
	report = planReport{
		ReportVersion:          planReportVersionV1Alpha,
		Status:                 planReportStatusOK,
		Backend:                opts.Backend,
		CreatedDatabaseCleanup: "retain",
		Format:                 string(opts.Format),
		RenderMode:             string(opts.RenderMode),
		Stable:                 opts.Stable,
		Summary:                opts.Summary,
		ContractEvalMode:       planContractEvaluationModeNone,
		PlanSource: planReportPlanSource{
			Backend:    opts.Backend,
			API:        "analyze_query",
			RenderTool: "spannerplan",
		},
		BackendIdentity: planReportBackendIdentity{
			Kind:        opts.Backend,
			Version:     "not_recorded",
			ImageDigest: "not_recorded",
			Source:      planReportIdentitySourceExternalUnverified,
		},
		Normalization: defaultPlanReportNormalization(),
		TargetSummary: planReportTargetSummary{
			Excluded: []planReportExcludedTarget{},
		},
		Warnings:  []planReportDiagnostic{},
		Optimizer: planReportResolvedOptimizer(opts.Optimizer),
	}
	if opts.DropCreatedDatabases {
		report.CreatedDatabaseCleanup = "drop_created"
	}
	if opts.Identity.Kind != "" {
		report.BackendIdentity = opts.Identity
	}
	schemas := queryCodegenSchemasByName(config.Schemas)
	configQueries := queryCodegenQueriesByName(config.Queries)
	writesByName := map[string]querygen.QueryCodegenPlanWrite{}
	for _, write := range plan.Writes {
		writesByName[write.Name] = write
	}
	countModels := map[string]*spanalyzer.MutationCountAnalyzer{}
	countModelLoaded := map[string]bool{}
	countModelErrors := map[string]error{}
	measurementAttempted := map[string]bool{}
	clientsBySource := map[string]planReportAnalyzer{}
	openErrorsBySource := map[string]error{}
	scanTargetsBySource := map[string][]plancontract.ScanTarget{}
	scanTargetErrorsBySource := map[string]error{}
	schemaCatalogsBySource := map[string]*spanalyzer.Catalog{}
	enumsBySource := map[string]planReportEnumValues{}
	protoDescriptorsBySource := map[string]*spanalyzer.ProtoDescriptorSet{}
	protoDescriptorDigestsBySource := map[string]string{}
	defer func() {
		var sources []string
		for source := range clientsBySource {
			sources = append(sources, source)
		}
		sort.Strings(sources)
		for _, source := range sources {
			if closeErr := clientsBySource[source].Close(); closeErr != nil {
				report.Warnings = append(report.Warnings, planReportDiagnostic{ID: "plan-report-cleanup-error", Message: fmt.Sprintf("close catalog %s: %v", source, closeErr)})
			}
		}
	}()

	for _, d := range ordinalDiagnostics(config, plan) {
		if !d.Suppressed {
			report.Warnings = append(report.Warnings, planReportDiagnostic{ID: d.ID, Message: fmt.Sprintf("query %s: %s %s", d.Name, d.Message, d.Remediation)})
		}
	}
	targets := 0
	for _, query := range querygen.ExpandPlanReportQueries(plan.Queries) {
		reportQuery, params := initialReportQuery(query, planReportConfigQuery(configQueries, query))
		catalog, sql, scope := reportQuery.Catalog, reportQuery.SQL, reportQuery.Scope
		if opts.SeekComparison != nil && query.ReportVariant != nil {
			if size, ok := opts.SeekComparison.sizesByLabel[query.ReportVariant.Label]; ok {
				reportQuery.SeekComparison = &planReportSeekComparison{
					SourceTargetID: opts.SeekComparison.sourceTargetID,
					ForceIndex:     opts.SeekComparison.forceIndex,
					RequestedSize:  size,
				}
			}
		}
		if scope == "write" {
			write := writesByName[query.Name]
			reportQuery.MutationCounts, reportQuery.MutationCountError = write.MutationCounts, write.MutationCountError
		}
		report.TargetSummary.IncludedCount++
		schema, ok := schemas[catalog]
		if !ok {
			reportQuery.Status = "skipped"
			reportQuery.Error = fmt.Sprintf("source catalog %q not found", catalog)
			report.TargetSummary.Skipped++
			report.Queries = append(report.Queries, reportQuery)
			continue
		}
		if schema.Dialect != "spanner" {
			reportQuery.Status = "skipped"
			reportQuery.Error = fmt.Sprintf("source catalog %q has dialect %q; plan-report currently supports Spanner GoogleSQL catalogs", catalog, schema.Dialect)
			report.TargetSummary.Skipped++
			report.Queries = append(report.Queries, reportQuery)
			continue
		}
		targets++
		if query.PlanningError != "" || (query.ReportSkipReason != "" && !opts.MeasureMutationCounts) {
			if query.PlanningError != "" {
				reportQuery.Status = "error"
				reportQuery.Error = query.PlanningError
				report.TargetSummary.Errors++
			} else {
				reportQuery.Status = "skipped"
				reportQuery.Error = query.ReportSkipReason
				report.TargetSummary.Skipped++
			}
			report.Queries = append(report.Queries, reportQuery)
			continue
		}
		ddlDigest, err := planReportDDLDigest(schema, baseDir)
		if err != nil {
			reportQuery.Status = "error"
			reportQuery.Error = err.Error()
			report.TargetSummary.Errors++
			report.Queries = append(report.Queries, reportQuery)
			continue
		}
		reportQuery.DDLSHA256 = ddlDigest
		descriptors, descriptorsLoaded := protoDescriptorsBySource[catalog]
		if !descriptorsLoaded {
			loaded, err := planReportProtoDescriptorSet(schema, baseDir)
			if err != nil {
				reportQuery.Status = "error"
				reportQuery.Error = err.Error()
				report.TargetSummary.Errors++
				report.Queries = append(report.Queries, reportQuery)
				continue
			}
			descriptors = loaded
			digest, err := planReportProtoDescriptorDigest(descriptors)
			if err != nil {
				reportQuery.Status = "error"
				reportQuery.Error = err.Error()
				report.TargetSummary.Errors++
				report.Queries = append(report.Queries, reportQuery)
				continue
			}
			protoDescriptorsBySource[catalog] = descriptors
			protoDescriptorDigestsBySource[catalog] = digest
			descriptorsLoaded = true
		}
		if descriptorsLoaded {
			reportQuery.ProtoDescriptorSHA256 = protoDescriptorDigestsBySource[catalog]
		}
		reportQuery.OptimizerNotPinned = !plancontract.OptimizerVersionPinned(report.Optimizer.Requested.Version)
		if reportQuery.OptimizerNotPinned {
			reportQuery.PlanEnvironmentNotes = append(reportQuery.PlanEnvironmentNotes, "requested optimizer version is not pinned to a fixed value")
		}
		if !plancontract.OptimizerStatisticsPackagePinned(report.Optimizer.Requested.StatisticsPackage) {
			reportQuery.PlanEnvironmentNotes = append(reportQuery.PlanEnvironmentNotes, "requested optimizer statistics package is not pinned to a fixed value")
		}
		if openError := openErrorsBySource[catalog]; openError != nil {
			reportQuery.Status = "error"
			reportQuery.Error = openError.Error()
			report.TargetSummary.Errors++
			report.Queries = append(report.Queries, reportQuery)
			continue
		}
		clients, ok := clientsBySource[catalog]
		if !ok {
			started, err := open(ctx, runtime, schema, baseDir, descriptors, report.Optimizer)
			if err != nil {
				openErrorsBySource[catalog] = fmt.Errorf("open Omni database for catalog %s: %w", catalog, err)
				reportQuery.Status = "error"
				reportQuery.Error = openErrorsBySource[catalog].Error()
				report.TargetSummary.Errors++
				report.Queries = append(report.Queries, reportQuery)
				continue
			}
			clients = started
			clientsBySource[catalog] = clients
		}
		if !countModelLoaded[catalog] {
			countModelLoaded[catalog] = true
			var supplied *spanalyzer.MutationCountIndexSnapshot
			if snapshot, ok := opts.MutationInputs.Catalogs[catalog]; ok {
				supplied = &snapshot
			}
			model, observeErr := planReportObservedIndexModel(ctx, clients, schema, baseDir, supplied)
			countModels[catalog], countModelErrors[catalog] = model, observeErr
			if observeErr != nil {
				warningID := "plan-report-index-observation-error"
				if supplied != nil {
					warningID = "mutation-index-snapshot-rejected"
				}
				report.Warnings = append(report.Warnings, planReportDiagnostic{ID: warningID, Message: fmt.Sprintf("catalog %s: %v", catalog, observeErr)})
			}
			var targets []plancontract.ScanTarget
			schemaCatalog, targetErr := planReportSchemaCatalog(schema, baseDir)
			if targetErr != nil {
				scanTargetErrorsBySource[catalog] = targetErr
			} else {
				targets = catalogScanTargets(schemaCatalog)
				schemaCatalogsBySource[catalog] = schemaCatalog
				enums, err := planReportEnumPlaceholders(schemaCatalog, descriptors)
				if err != nil {
					openErrorsBySource[catalog] = fmt.Errorf("resolve plan-report enums for catalog %s: %w", catalog, err)
					reportQuery.Status = "error"
					reportQuery.Error = openErrorsBySource[catalog].Error()
					report.TargetSummary.Errors++
					report.Queries = append(report.Queries, reportQuery)
					continue
				}
				enumsBySource[catalog] = enums
			}
			if model != nil {
				kept := targets[:0]
				for _, target := range targets {
					if target.Kind != "secondary_index" {
						kept = append(kept, target)
					}
				}
				targets = append(kept, planReportIndexScanTargets(model.IndexCatalog())...)
			}
			scanTargetsBySource[catalog] = targets
		}
		if targetErr := scanTargetErrorsBySource[catalog]; targetErr != nil {
			reportQuery.Status = "error"
			reportQuery.Error = targetErr.Error()
			report.TargetSummary.Errors++
			report.Queries = append(report.Queries, reportQuery)
			continue
		}
		if scope == "write" {
			write := writesByName[query.Name]
			countErr := applyPlanReportMutationModel(&reportQuery, write, countModels[catalog], countModelErrors[catalog], opts.MutationInputs)
			if model := countModels[catalog]; model != nil {
				if opts.MeasureMutationCounts && len(opts.MutationInputs.Writes[write.Name]) > 0 && countErr == nil {
					measurementAttempted[write.Name] = true
					runtimeIdentity := report.Backend + "/" + report.BackendIdentity.Version + "@" + report.BackendIdentity.ImageDigest
					reportQuery.MutationCounts, reportQuery.MutationCountError = measurePlanReportWrite(ctx, clients, model, write, opts.MutationInputs.Writes[write.Name], query, runtimeIdentity, reportQuery.MutationCounts)
					if reportQuery.MutationCountError != "" {
						report.Warnings = append(report.Warnings, planReportDiagnostic{ID: "mutation-count-measurement-failed", Message: write.Name + ": " + reportQuery.MutationCountError})
					}
				}
			}
		}
		if query.ReportSkipReason != "" {
			reportQuery.Status = "skipped"
			reportQuery.Error = query.ReportSkipReason
			report.TargetSummary.Skipped++
			report.Queries = append(report.Queries, reportQuery)
			continue
		}
		stmt := spanner.NewStatement(sql)
		values, err := planReportParamValues(enumsBySource[catalog], params)
		if err != nil {
			reportQuery.Status = "error"
			reportQuery.Error = err.Error()
			report.TargetSummary.Errors++
			report.Queries = append(report.Queries, reportQuery)
			continue
		}
		stmt.Params = values
		dml := query.Result == "row_count" || query.Result == "row_set"
		if opts.Versions != nil {
			reportQuery.versionRows = planVersionRows(ctx, clients, stmt, dml, opts.Versions, opts.Optimizer.StatisticsPackage)
			reportQuery.Status = "ok"
			for _, row := range reportQuery.versionRows {
				if row.Status != "ok" {
					reportQuery.Status = "error"
					break
				}
			}
			if reportQuery.Status == "ok" {
				report.TargetSummary.Planned++
			} else {
				report.TargetSummary.Errors++
			}
			report.Queries = append(report.Queries, reportQuery)
			continue
		}
		queryPlan, err := clients.AnalyzePlan(ctx, stmt, dml)
		if err != nil && reportQuery.SeekComparison != nil {
			if rpc, ok := status.FromError(err); ok {
				reportQuery.SeekComparison.ErrorCode = rpc.Code().String()
			}
		}
		if err == nil && len(queryPlan.GetPlanNodes()) == 0 {
			err = fmt.Errorf("AnalyzeQuery returned no plan nodes")
		}
		if err != nil {
			reportQuery.Status = "error"
			reportQuery.Error = err.Error()
			report.TargetSummary.Errors++
			report.Queries = append(report.Queries, reportQuery)
			continue
		}
		normalizedOperators := planReportOperators(queryPlan)
		operatorEdges := planReportOperatorEdges(queryPlan)
		accessPaths := planReportAccessPaths(queryPlan, scanTargetsBySource[catalog])
		annotateScanRelationships(sql, queryPlan, accessPaths, scanTargetsBySource[catalog])
		report.Warnings = append(report.Warnings, foreignKeyJoinWarnings(reportQuery.TargetID, sql, accessPaths, schemaCatalogsBySource[catalog])...)
		var rendered string
		if !opts.Summary {
			rendered, err = renderPlanReportTree(queryPlan, accessPaths, opts)
			if err != nil {
				reportQuery.Status = "error"
				reportQuery.Error = err.Error()
				report.TargetSummary.Errors++
				report.Queries = append(report.Queries, reportQuery)
				continue
			}
			reportQuery.ReferenceOrigins, reportQuery.ComputedFields = planReportReferenceDetails(queryPlan, accessPaths)
		}

		reportQuery.NormalizedOperators = normalizedOperators
		reportQuery.OperatorEdges = operatorEdges
		reportQuery.AccessPaths = accessPaths
		reportQuery.OperatorFamilies = planReportOperatorFamilies(reportQuery.NormalizedOperators)
		reportQuery.OperatorCounts = countOperators(queryPlan)
		reportQuery.OperatorFamilyCounts = planReportOperatorFamilyCounts(reportQuery.NormalizedOperators)
		reportQuery.OperatorTreeSHA256 = planReportOperatorTreeDigest(queryPlan)
		reportQuery.ClassificationNotes = planReportClassificationWarnings(reportQuery.NormalizedOperators)
		reportQuery.RawPlan = queryPlan
		reportQuery.Status = "ok"
		reportQuery.Plan = strings.TrimRight(rendered, "\n")
		report.TargetSummary.Planned++
		report.Queries = append(report.Queries, reportQuery)
	}
	if targets == 0 {
		report.Status = planReportStatusNoTargets
		report.Warnings = append(report.Warnings, planReportDiagnostic{
			ID:      "plan-report-no-targets",
			Message: "no Spanner query targets were available for plan-report",
		})
	}
	// A skipped/error target may precede the first live target for its catalog.
	// Apply the catalog's final metadata result to all unmeasured writes so a
	// rejected snapshot cannot survive on a count-only target or CEL input.
	for i := range report.Queries {
		query := &report.Queries[i]
		if query.Scope != "write" || measurementAttempted[query.Name] || !countModelLoaded[query.Catalog] {
			continue
		}
		// Failures are stored on the target; retain the partial report here.
		_ = applyPlanReportMutationModel(query, writesByName[query.Name], countModels[query.Catalog], countModelErrors[query.Catalog], opts.MutationInputs)
	}
	if opts.MeasureMutationCounts {
		recordUnattemptedPlanReportMeasurements(&report, opts.MutationInputs, measurementAttempted)
	}
	return report, nil
}

func defaultPlanReportNormalization() planReportNormalization {
	return planReportNormalization{
		// Unlike the mutable report/config channel name, these identifiers are
		// concrete compatibility markers. Bump them whenever digest inputs or
		// operator-family semantics change so stored reports are not compared
		// across different normalization algorithms.
		AccessPathsVersion:           plancontract.AccessPathNormalizationVersion,
		OperatorTreeVersion:          planReportOperatorTreeVersion,
		OperatorFamilyMappingVersion: planReportFamilyMappingVersion,
		CELInputDefaults: planReportCELInputDefaults{
			OptionalString:  "",
			OptionalBoolean: false,
			AppliesTo:       []string{"operators[]", "operator_edges[]"},
		},
	}
}

func openPlanReportClients(
	ctx context.Context,
	runtime spanemuboost.RuntimeHandle,
	schema querygen.QueryCodegenSchema,
	baseDir string,
	descriptors *spanalyzer.ProtoDescriptorSet,
	optimizer planReportOptimizer,
	dropCreatedDatabases bool,
) (*spanemuboost.Clients, error) {
	ddls, err := planReportDDLs(schema, baseDir)
	if err != nil {
		return nil, err
	}
	options := []spanemuboost.Option{
		spanemuboost.EnableDatabaseAutoConfigOnly(),
		spanemuboost.WithRandomDatabaseID(),
		spanemuboost.WithSetupDDLs(ddls),
	}
	// Retention is intentional: random names avoid collisions and attached
	// endpoints can amortize database-operation costs. The opt-in policy is
	// limited by spanemuboost to resources created by this OpenClients call.
	if dropCreatedDatabases {
		options = append(options, spanemuboost.ForceSchemaTeardown())
	} else {
		options = append(options, spanemuboost.SkipSchemaTeardown())
	}
	if descriptors != nil {
		options = append(options, spanemuboost.WithSetupFileDescriptorSet(descriptors.FileDescriptorSet()))
	}
	if optimizer.Requested.Version != "not_pinned" || optimizer.Requested.StatisticsPackage != "not_pinned" {
		options = append(options, spanemuboost.WithClientConfig(spanner.ClientConfig{
			QueryOptions: spanner.QueryOptions{Options: &spannerpb.ExecuteSqlRequest_QueryOptions{
				OptimizerVersion:           planReportPinnedOptimizerValue(optimizer.Requested.Version),
				OptimizerStatisticsPackage: planReportPinnedOptimizerValue(optimizer.Requested.StatisticsPackage),
			}},
		}))
	}
	return spanemuboost.OpenClients(ctx, runtime, options...)
}

func planReportProtoDescriptorDigest(descriptors *spanalyzer.ProtoDescriptorSet) (string, error) {
	if descriptors == nil {
		return "", nil
	}
	data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(descriptors.FileDescriptorSet())
	if err != nil {
		return "", fmt.Errorf("marshal canonical plan-report proto descriptors: %w", err)
	}
	return planReportDigest(string(data)), nil
}

func planReportProtoDescriptorSet(schema querygen.QueryCodegenSchema, baseDir string) (*spanalyzer.ProtoDescriptorSet, error) {
	if len(schema.ProtoDescriptorFiles) == 0 {
		return nil, nil
	}
	paths := make([]string, 0, len(schema.ProtoDescriptorFiles))
	for _, descriptorPath := range schema.ProtoDescriptorFiles {
		paths = append(paths, resolveOutputPath(baseDir, descriptorPath))
	}
	descriptors, err := spanalyzer.LoadProtoDescriptorSetFiles(paths)
	if err != nil {
		return nil, fmt.Errorf("load plan-report proto descriptors: %w", err)
	}
	return descriptors, nil
}

func planReportResolvedOptimizer(optimizer planReportOptimizerEnvironment) planReportOptimizer {
	return planReportOptimizer{
		Requested: planReportOptimizerEnvironment{
			Version:           planReportOptimizerValueOrNotPinned(optimizer.Version),
			StatisticsPackage: planReportOptimizerValueOrNotPinned(optimizer.StatisticsPackage),
		},
		Effective: planReportOptimizerEffective{
			Version:           "not_recorded",
			StatisticsPackage: "not_recorded",
		},
	}
}

func planReportBackendIdentityFromFlags(backend, version, imageDigest string) (planReportBackendIdentity, error) {
	version = strings.TrimSpace(version)
	imageDigest = strings.TrimSpace(imageDigest)
	if version == "" && imageDigest == "" {
		return planReportBackendIdentity{
			Kind:        backend,
			Version:     "not_recorded",
			ImageDigest: "not_recorded",
		}, nil
	}
	if imageDigest != "" {
		if err := validatePlanReportImageDigest(imageDigest); err != nil {
			return planReportBackendIdentity{}, err
		}
	}
	return planReportBackendIdentity{
		Kind:        backend,
		Version:     planReportValueOrNotRecorded(version),
		ImageDigest: planReportValueOrNotRecorded(imageDigest),
		Source:      planReportIdentitySourceManual,
	}, nil
}

func validatePlanReportImageDigest(value string) error {
	const prefix = "sha256:"
	if !strings.HasPrefix(value, prefix) {
		return fmt.Errorf("--backend-image-digest must use sha256:<64 lowercase hex chars> format")
	}
	digest := strings.TrimPrefix(value, prefix)
	if len(digest) != 64 {
		return fmt.Errorf("--backend-image-digest must contain 64 lowercase hex characters after %s", prefix)
	}
	decoded, err := hex.DecodeString(digest)
	if err != nil || hex.EncodeToString(decoded) != digest {
		return fmt.Errorf("--backend-image-digest must contain 64 lowercase hex characters after %s", prefix)
	}
	return nil
}

func planReportValueOrNotRecorded(value string) string {
	if value == "" {
		return "not_recorded"
	}
	return value
}

func planReportOptimizerValueOrNotPinned(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "not_pinned"
	}
	return value
}

func planReportPinnedOptimizerValue(value string) string {
	if value == "not_pinned" {
		return ""
	}
	return value
}

func planReportOptimizerEnvironmentPinned(optimizer planReportOptimizerEnvironment) bool {
	return plancontract.OptimizerEnvironmentPinned(optimizer)
}

func planReportDDLs(schema querygen.QueryCodegenSchema, baseDir string) ([]string, error) {
	if strings.TrimSpace(schema.DDL) == "" {
		return nil, nil
	}
	path := resolveOutputPath(baseDir, schema.DDL)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return schemaStatements(path, string(data))
}

func planReportDDLDigest(schema querygen.QueryCodegenSchema, baseDir string) (string, error) {
	if strings.TrimSpace(schema.DDL) == "" {
		return planReportDigest(""), nil
	}
	path := resolveOutputPath(baseDir, schema.DDL)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return planReportDigest(string(data)), nil
}

func queryCodegenSchemasByName(schemas []querygen.QueryCodegenSchema) map[string]querygen.QueryCodegenSchema {
	out := make(map[string]querygen.QueryCodegenSchema, len(schemas))
	for _, schema := range schemas {
		out[schema.Name] = schema
	}
	return out
}

func initialReportQuery(query querygen.QueryCodegenPlanQuery, configQuery querygen.QueryCodegenQuery) (planReportQuery, []querygen.QueryCodegenParam) {
	catalog := query.Catalog
	sql := query.SQL
	params := query.Params
	scope := "query"
	if query.ReportScope != "" {
		scope = query.ReportScope
	}
	if !planReportFederatedQueryIsZero(configQuery.Federated) {
		catalog = configQuery.Federated.SpannerSource
		sql = configQuery.Federated.InnerSQL
		params = planReportScopedParams(params, "inner")
		scope = "external_query.inner"
	}
	reportQuery := planReportQuery{
		Variant:   query.ReportVariant,
		TargetID:  planReportVariantTargetID(query.Name, scope, query.ReportVariant, query.ReportVariantCanonical),
		Name:      query.Name,
		Catalog:   catalog,
		Scope:     scope,
		Kind:      query.Kind,
		Status:    "pending",
		SQL:       sql,
		SQLSHA256: planReportDigest(sql),
	}
	return reportQuery, params
}

func planReportTargetID(queryName, scope string) string {
	return workload.TargetID(queryName, planContractScope(scope), nil, false)
}

func planReportQueryTargetID(query planReportQuery) string {
	if strings.TrimSpace(query.TargetID) != "" {
		return query.TargetID
	}
	return planReportTargetID(query.Name, query.Scope)
}

func planReportOperatorFamilyCounts(operators []planReportOperator) map[string]int {
	return plancontract.OperatorFamilyCounts(operators)
}

func planReportOperatorFamilyCountsOrEmpty(counts map[string]int) map[string]int {
	return plancontract.OperatorFamilyCountsOrEmpty(counts)
}

func planReportKnownOperatorFamilies() []string {
	return plancontract.KnownOperatorFamilies()
}

func planReportConcreteOperatorFamilies() []string {
	return plancontract.ConcreteOperatorFamilies()
}

func planReportKnownOperatorFamily(family string) bool {
	return plancontract.KnownOperatorFamily(family)
}

func planContractPredefinedNames() []string {
	return plancontract.PredefinedNames()
}

// planReportConfigQuery returns the configured query that owns a report
// target. Queries and writes have separate namespaces, so a write target never
// takes a same-name query's federated catalog, SQL, parameters or scope.
func planReportConfigQuery(queries map[string]querygen.QueryCodegenQuery, query querygen.QueryCodegenPlanQuery) querygen.QueryCodegenQuery {
	if query.ReportScope == "write" {
		return querygen.QueryCodegenQuery{}
	}
	return queries[query.Name]
}

func queryCodegenQueriesByName(queries []querygen.QueryCodegenQuery) map[string]querygen.QueryCodegenQuery {
	out := make(map[string]querygen.QueryCodegenQuery, len(queries))
	for _, query := range queries {
		out[query.Name] = query
	}
	return out
}

func planReportScopedParams(params []querygen.QueryCodegenParam, scope string) []querygen.QueryCodegenParam {
	var out []querygen.QueryCodegenParam
	for _, param := range params {
		paramScope := strings.ToLower(strings.TrimSpace(param.Scope))
		if paramScope == "" || paramScope == scope {
			out = append(out, param)
		}
	}
	return out
}

func planReportParamValues(enums planReportEnumValues, params []querygen.QueryCodegenParam) (map[string]interface{}, error) {
	if len(params) == 0 {
		return nil, nil
	}
	values := make(map[string]interface{}, len(params))
	for _, param := range params {
		// Choice selectors are resolved into SQL fragments during generation
		// and never become Spanner bind parameters.
		switch strings.ToLower(strings.TrimSpace(param.Optional)) {
		case "orderby_choice", "sql_choice":
			continue
		}
		spec, err := spanalyzer.ParseTypeSpec("param", param.Type)
		if err != nil {
			return nil, fmt.Errorf("param %s: %w", param.Name, err)
		}
		value, err := planReportParamValue(enums, spec)
		if err != nil {
			return nil, fmt.Errorf("param %s type %s: %w", param.Name, param.Type, err)
		}
		values[param.Name] = value
	}
	if len(values) == 0 {
		return nil, nil
	}
	return values, nil
}

func planReportParamValue(enums planReportEnumValues, spec *spanalyzer.TypeSpec) (interface{}, error) {
	if spec == nil {
		return nil, fmt.Errorf("nil type")
	}
	switch spec.Code {
	case spannerpb.TypeCode_BOOL:
		return true, nil
	case spannerpb.TypeCode_INT64:
		return int64(1), nil
	case spannerpb.TypeCode_FLOAT32:
		return float32(math.Pi), nil
	case spannerpb.TypeCode_FLOAT64:
		return math.Pi, nil
	case spannerpb.TypeCode_NUMERIC:
		return big.NewRat(1, 1), nil
	case spannerpb.TypeCode_STRING:
		return "value", nil
	case spannerpb.TypeCode_BYTES:
		return []byte("value"), nil
	case spannerpb.TypeCode_DATE:
		return civil.Date{Year: 2026, Month: time.May, Day: 6}, nil
	case spannerpb.TypeCode_TIMESTAMP:
		return time.Unix(0, 0).UTC(), nil
	case spannerpb.TypeCode_JSON:
		return spanner.NullJSON{Value: map[string]interface{}{"value": 1}, Valid: true}, nil
	case spannerpb.TypeCode_STRUCT, spannerpb.TypeCode_PROTO, spannerpb.TypeCode_ENUM:
		return planReportGenericParamValue(enums, spec)
	case spannerpb.TypeCode_ARRAY:
		return planReportArrayParamValue(enums, spec.ArrayElement)
	default:
		return nil, fmt.Errorf("unsupported plan-report parameter type %s", spec.Code)
	}
}

func planReportArrayParamValue(enums planReportEnumValues, element *spanalyzer.TypeSpec) (interface{}, error) {
	if element == nil {
		return nil, fmt.Errorf("nil array element type")
	}
	switch element.Code {
	case spannerpb.TypeCode_STRUCT, spannerpb.TypeCode_NUMERIC, spannerpb.TypeCode_JSON, spannerpb.TypeCode_PROTO, spannerpb.TypeCode_ENUM:
		return planReportGenericParamValue(enums, &spanalyzer.TypeSpec{Code: spannerpb.TypeCode_ARRAY, ArrayElement: element})
	case spannerpb.TypeCode_BOOL:
		return []bool{true}, nil
	case spannerpb.TypeCode_INT64:
		return []int64{1}, nil
	case spannerpb.TypeCode_FLOAT32:
		return []float32{float32(math.Pi)}, nil
	case spannerpb.TypeCode_FLOAT64:
		return []float64{math.Pi}, nil
	case spannerpb.TypeCode_STRING:
		return []string{"value"}, nil
	case spannerpb.TypeCode_BYTES:
		return [][]byte{[]byte("value")}, nil
	case spannerpb.TypeCode_DATE:
		return []civil.Date{{Year: 2026, Month: time.May, Day: 6}}, nil
	case spannerpb.TypeCode_TIMESTAMP:
		return []time.Time{time.Unix(0, 0).UTC()}, nil
	default:
		return nil, fmt.Errorf("unsupported array element type %s", element.Code)
	}
}

func planReportDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func planReportFileDigest(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return planReportDigest(string(data)), nil
}

func planReportStableInputPath(baseDir, resolvedPath, requestedPath string, stable bool) string {
	if stable {
		return ""
	}
	requestedPath = strings.TrimSpace(requestedPath)
	if requestedPath == "" {
		return ""
	}
	if !filepath.IsAbs(requestedPath) {
		return filepath.ToSlash(requestedPath)
	}
	relative, err := filepath.Rel(baseDir, resolvedPath)
	if err != nil {
		return ""
	}
	if relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(relative)
}

type planContractsFile = plancontract.File
type planContract = plancontract.Contract
type planContractPredicate = plancontract.Predicate
type planContractEvaluationSummary = plancontract.EvaluationSummary
type planContractEvaluation = plancontract.Evaluation
type planContractRuleResult = plancontract.RuleResult

func readPlanContracts(path string) (planContractsFile, error) {
	return plancontract.ReadFile(path)
}

func applyPlanContracts(report *planReport, contracts planContractsFile) error {
	if report == nil {
		return fmt.Errorf("nil plan report")
	}
	result, err := plancontract.Evaluate(planContractReport(*report), contracts)
	if err != nil {
		return err
	}
	report.ContractFileVersion = result.FileVersion
	report.ContractEvaluator = result.EvaluatorVersion
	if report.ContractEvalMode == "" || report.ContractEvalMode == planContractEvaluationModeNone {
		report.ContractEvalMode = planContractEvaluationModeReportOnly
	}
	report.ContractEvaluations = result.Evaluations
	report.ContractSummary = &result.Summary
	return nil
}

func planContractReport(report planReport) plancontract.Report {
	queries := make([]plancontract.Query, 0, len(report.Queries))
	for _, query := range report.Queries {
		var accessPaths []plancontract.AccessPath
		for _, path := range query.AccessPaths {
			accessPaths = append(accessPaths, path.AccessPath)
		}
		queries = append(queries, plancontract.Query{
			TargetID:              planReportQueryTargetID(query),
			Name:                  query.Name,
			Catalog:               query.Catalog,
			Scope:                 query.Scope,
			Kind:                  query.Kind,
			Status:                query.Status,
			SQLSHA256:             query.SQLSHA256,
			DDLSHA256:             query.DDLSHA256,
			ProtoDescriptorSHA256: query.ProtoDescriptorSHA256,
			OperatorTreeSHA256:    query.OperatorTreeSHA256,
			OperatorFamilies:      query.OperatorFamilies,
			OperatorFamilyCounts:  query.OperatorFamilyCounts,
			NormalizedOperators:   query.NormalizedOperators,
			OperatorEdges:         query.OperatorEdges,
			AccessPaths:           accessPaths,
			Error:                 query.Error,
			OptimizerNotPinned:    query.OptimizerNotPinned,
			PlanEnvironmentNotes:  query.PlanEnvironmentNotes,
			ClassificationNotes:   query.ClassificationNotes,
			MutationCounts:        planContractMutationCounts(query.MutationCounts),
			RawPlan:               query.RawPlan,
		})
	}
	return plancontract.Report{
		Backend: report.Backend,
		BackendIdentity: plancontract.BackendIdentity{
			Kind:        report.BackendIdentity.Kind,
			Version:     report.BackendIdentity.Version,
			ImageDigest: report.BackendIdentity.ImageDigest,
			Source:      report.BackendIdentity.Source,
		},
		Optimizer: report.Optimizer,
		Queries:   queries,
	}
}

func planContractScope(scope string) string {
	return plancontract.Scope(scope)
}

func addPlanReportContractCheckWarnings(report *planReport) {
	if report == nil || report.ContractSummary == nil {
		return
	}
	plancontract.AddCheckWarnings(report.ContractSummary, report.ContractEvaluations)
}

func planReportOptimizerPinningWarnings(report planReport) []string {
	return plancontract.OptimizerPinningWarnings(planContractReport(report))
}

func planReportContractViolationCount(report planReport) int {
	return plancontract.ViolationCount(report.ContractEvaluations)
}

func planReportContractCheckFailureCount(report planReport) int {
	return plancontract.CheckFailureCount(report.ContractEvaluations)
}

func writePlanReport(stdout io.Writer, output string, report planReport) error {
	if err := validatePlanReportInvariants(report); err != nil {
		return err
	}
	var artifact interface{} = report
	if report.Summary {
		if output != "json" && output != "yaml" {
			return fmt.Errorf("--summary requires --output json or yaml")
		}
		artifact = summarizePlanReport(report)
	}
	switch output {
	case "markdown", "md":
		return writePlanReportMarkdown(stdout, report)
	case "yaml":
		data, err := marshalYAMLViaJSON(artifact)
		if err != nil {
			return err
		}
		_, err = stdout.Write(data)
		return err
	case "json":
		data, err := marshalIndentedJSON(artifact)
		if err != nil {
			return err
		}
		_, err = stdout.Write(data)
		return err
	default:
		return fmt.Errorf("unsupported --output %q", output)
	}
}

func validatePlanReportInvariants(report planReport) error {
	if got, want := report.TargetSummary.Planned+report.TargetSummary.Errors+report.TargetSummary.Skipped, report.TargetSummary.IncludedCount; got != want {
		return fmt.Errorf("plan-report invariant violation: target_summary.planned + target_summary.errors + target_summary.skipped = %d, want target_summary.included_count %d", got, want)
	}
	if err := validatePlanReportBackendIdentity(report.BackendIdentity); err != nil {
		return err
	}
	switch report.ContractEvalMode {
	case planContractEvaluationModeNone:
		if len(report.ContractEvaluations) > 0 || report.ContractSummary != nil {
			return fmt.Errorf("plan-report invariant violation: contract_evaluation_mode none must not include contract evaluation fields")
		}
	case planContractEvaluationModeReportOnly, planContractEvaluationModeCheck:
		if len(report.ContractEvaluations) == 0 {
			return fmt.Errorf("plan-report invariant violation: contract_evaluation_mode %s requires at least one contract_evaluations entry", report.ContractEvalMode)
		}
	default:
		return fmt.Errorf("plan-report invariant violation: unsupported contract_evaluation_mode %q", report.ContractEvalMode)
	}
	for _, query := range report.Queries {
		if query.Status != "ok" {
			continue
		}
		if err := validatePlanReportQueryTopology(query); err != nil {
			return err
		}
	}
	if len(report.ContractEvaluations) > 0 && report.ContractSummary == nil {
		return fmt.Errorf("plan-report invariant violation: contract_evaluations present but contract_summary is absent")
	}
	if report.ContractSummary == nil {
		return nil
	}
	summary := report.ContractSummary
	if got, want := summary.Contracts, len(report.ContractEvaluations); got != want {
		return fmt.Errorf("plan-report invariant violation: contract_summary.contracts = %d, want len(contract_evaluations) %d", got, want)
	}
	var passed, failed, notEvaluated int
	for _, evaluation := range report.ContractEvaluations {
		switch evaluation.Status {
		case planContractStatusPass:
			passed++
		case planContractStatusFail:
			failed++
		case planContractStatusNotEvaluated:
			notEvaluated++
		}
		if err := validatePlanReportContractResultIndexes(report, evaluation); err != nil {
			return err
		}
	}
	if summary.Passed != passed {
		return fmt.Errorf("plan-report invariant violation: contract_summary.passed = %d, want %d", summary.Passed, passed)
	}
	if summary.Failed != failed {
		return fmt.Errorf("plan-report invariant violation: contract_summary.failed = %d, want %d", summary.Failed, failed)
	}
	if summary.NotEvaluated != notEvaluated {
		return fmt.Errorf("plan-report invariant violation: contract_summary.not_evaluated = %d, want %d", summary.NotEvaluated, notEvaluated)
	}
	wantStatus := planContractStatusPass
	if failed > 0 || notEvaluated > 0 {
		wantStatus = planContractStatusFail
	}
	if summary.Status != wantStatus {
		return fmt.Errorf("plan-report invariant violation: contract_summary.status = %q, want %q", summary.Status, wantStatus)
	}
	return nil
}

func validatePlanReportBackendIdentity(identity planReportBackendIdentity) error {
	if identity.Kind != "omni" {
		return fmt.Errorf("plan-report invariant violation: unsupported backend_identity.kind %q", identity.Kind)
	}
	if err := validatePlanReportIdentityVersion(identity.Version); err != nil {
		return err
	}
	if err := validatePlanReportIdentityDigest(identity.ImageDigest); err != nil {
		return err
	}
	versionNotRecorded := strings.EqualFold(identity.Version, "not_recorded")
	digestNotRecorded := strings.EqualFold(identity.ImageDigest, "not_recorded")
	switch identity.Source {
	case planReportIdentitySourceRuntimeTargets:
		if versionNotRecorded || digestNotRecorded {
			return fmt.Errorf("plan-report invariant violation: backend_identity.source runtime_targets requires version and image_digest to be recorded")
		}
	case planReportIdentitySourceManual:
		if versionNotRecorded && digestNotRecorded {
			return fmt.Errorf("plan-report invariant violation: backend_identity.source manual requires version or image_digest to be recorded")
		}
	case planReportIdentitySourceExternalUnverified:
		if !versionNotRecorded || !digestNotRecorded {
			return fmt.Errorf("plan-report invariant violation: backend_identity.source external_unverified requires version and image_digest to be not_recorded")
		}
	default:
		return fmt.Errorf("plan-report invariant violation: unsupported backend_identity.source %q", identity.Source)
	}
	return nil
}

var planReportIdentityVersionPattern = regexp.MustCompile(`^[0-9A-Za-z._:+/-]+$`)

func validatePlanReportIdentityVersion(version string) error {
	if strings.EqualFold(version, "not_recorded") {
		return nil
	}
	if version == "" || !planReportIdentityVersionPattern.MatchString(version) {
		return fmt.Errorf("plan-report invariant violation: backend_identity.version %q is invalid", version)
	}
	return nil
}

func validatePlanReportIdentityDigest(digest string) error {
	if strings.EqualFold(digest, "not_recorded") {
		return nil
	}
	if digest == "" {
		return fmt.Errorf("plan-report invariant violation: backend_identity.image_digest is empty")
	}
	if err := validatePlanReportImageDigest(digest); err != nil {
		return fmt.Errorf("plan-report invariant violation: backend_identity.image_digest: %w", err)
	}
	return nil
}

func validatePlanReportContractResultIndexes(report planReport, evaluation planContractEvaluation) error {
	query, ok := planReportFindQueryByTargetID(report.Queries, evaluation.TargetID)
	if !ok || query.Status != "ok" {
		return nil
	}
	operatorsByIndex := make(map[int32]bool, len(query.NormalizedOperators))
	for _, operator := range query.NormalizedOperators {
		operatorsByIndex[operator.Index] = true
	}
	for _, result := range evaluation.Results {
		if result.MatchedOperatorIndexes == nil {
			continue
		}
		for _, index := range *result.MatchedOperatorIndexes {
			if !operatorsByIndex[index] {
				return fmt.Errorf("plan-report invariant violation: contract %s matched_operator_indexes contains missing index %d for target %s", evaluation.Name, index, evaluation.TargetID)
			}
		}
	}
	return nil
}

func planReportFindQueryByTargetID(queries []planReportQuery, targetID string) (planReportQuery, bool) {
	for _, query := range queries {
		if planReportQueryTargetID(query) == targetID {
			return query, true
		}
	}
	return planReportQuery{}, false
}

func validatePlanReportQueryTopology(query planReportQuery) error {
	queryID := planReportQueryTargetID(query)
	operatorsByIndex := make(map[int32]planReportOperator, len(query.NormalizedOperators))
	for _, operator := range query.NormalizedOperators {
		if _, ok := operatorsByIndex[operator.Index]; ok {
			return fmt.Errorf("plan-report invariant violation: query %s normalized_operators index %d is duplicated", queryID, operator.Index)
		}
		operatorsByIndex[operator.Index] = operator
	}
	for _, edge := range query.OperatorEdges {
		if _, ok := operatorsByIndex[edge.ParentIndex]; !ok {
			return fmt.Errorf("plan-report invariant violation: query %s operator_edges parent_index %d is not in normalized_operators", queryID, edge.ParentIndex)
		}
		if _, ok := operatorsByIndex[edge.ChildIndex]; !ok {
			return fmt.Errorf("plan-report invariant violation: query %s operator_edges child_index %d is not in normalized_operators", queryID, edge.ChildIndex)
		}
	}
	for _, operator := range query.NormalizedOperators {
		for _, index := range operator.ChildIndexes {
			if _, ok := operatorsByIndex[index]; !ok {
				return fmt.Errorf("plan-report invariant violation: query %s operator %d child_indexes contains missing index %d", queryID, operator.Index, index)
			}
		}
		for _, index := range operator.DescendantIndexes {
			if _, ok := operatorsByIndex[index]; !ok {
				return fmt.Errorf("plan-report invariant violation: query %s operator %d descendant_indexes contains missing index %d", queryID, operator.Index, index)
			}
		}
		want := planReportExpectedSubtreeFamilyCounts(operator, operatorsByIndex)
		got := planReportOperatorFamilyCountsOrEmpty(operator.SubtreeFamilyCounts)
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("plan-report invariant violation: query %s operator %d subtree_family_counts = %v, want %v", queryID, operator.Index, got, want)
		}
	}
	gotCounts := planReportOperatorFamilyCountsOrEmpty(query.OperatorFamilyCounts)
	wantCounts := planReportOperatorFamilyCounts(query.NormalizedOperators)
	if !reflect.DeepEqual(gotCounts, wantCounts) {
		return fmt.Errorf("plan-report invariant violation: query %s operator_family_counts = %v, want %v", queryID, gotCounts, wantCounts)
	}
	return nil
}

func planReportExpectedSubtreeFamilyCounts(operator planReportOperator, operatorsByIndex map[int32]planReportOperator) map[string]int {
	subtree := []planReportOperator{operator}
	for _, index := range operator.DescendantIndexes {
		if subtreeOperator, ok := operatorsByIndex[index]; ok {
			subtree = append(subtree, subtreeOperator)
		}
	}
	// Recompute concrete and metadata-aware umbrella families together. In
	// particular, scalar stream aggregates are blocking while grouped stream
	// aggregates are not, so a family-only derivation would reject a valid
	// normalized report.
	return planReportOperatorFamilyCounts(subtree)
}

func writePlanReportMarkdown(w io.Writer, report planReport) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# Spanner Query Plan Report\n\n")
	fmt.Fprintf(&b, "- Report version: `%s`\n", report.ReportVersion)
	fmt.Fprintf(&b, "- Status: `%s`\n", report.Status)
	fmt.Fprintf(&b, "- Backend: `%s`\n", report.Backend)
	if report.CreatedDatabaseCleanup != "" {
		fmt.Fprintf(&b, "- Created database cleanup policy: `%s`\n", report.CreatedDatabaseCleanup)
	}
	fmt.Fprintf(&b, "- Backend identity source: `%s`\n", report.BackendIdentity.Source)
	fmt.Fprintf(&b, "- Backend version: `%s`\n", report.BackendIdentity.Version)
	fmt.Fprintf(&b, "- Backend image digest: `%s`\n", report.BackendIdentity.ImageDigest)
	if report.Input.ConfigSHA256 != "" {
		fmt.Fprintf(&b, "- Config SHA-256: `%s`\n", report.Input.ConfigSHA256)
	}
	if report.Input.ContractFileSHA256 != "" {
		fmt.Fprintf(&b, "- Contract file SHA-256: `%s`\n", report.Input.ContractFileSHA256)
	}
	if report.PlanSource.API != "" {
		fmt.Fprintf(&b, "- Plan source: `%s` via `%s`\n", report.PlanSource.API, report.PlanSource.RenderTool)
	}
	fmt.Fprintf(&b, "- Format: `%s`\n", strings.ToLower(report.Format))
	fmt.Fprintf(&b, "- Render mode: `%s`\n", strings.ToLower(report.RenderMode))
	fmt.Fprintf(&b, "- Contract evaluation mode: `%s`\n", report.ContractEvalMode)
	fmt.Fprintf(&b, "- Included targets: `%d`\n\n", report.TargetSummary.IncludedCount)
	var origins map[string]sqlOrigin
	if report.Extraction != nil {
		report.Extraction.markdown(&b)
		origins = make(map[string]sqlOrigin, len(report.Extraction.Origins))
		for _, origin := range report.Extraction.Origins {
			origins[origin.TargetID] = origin
		}
	}
	if len(report.Warnings) > 0 {
		fmt.Fprintf(&b, "## Warnings\n\n")
		for _, warning := range report.Warnings {
			fmt.Fprintf(&b, "- `%s`: %s\n", warning.ID, warning.Message)
		}
		b.WriteByte('\n')
	}
	if len(report.TargetSummary.Excluded) > 0 {
		fmt.Fprintf(&b, "## Excluded Targets\n\n")
		for _, excluded := range report.TargetSummary.Excluded {
			fmt.Fprintf(&b, "- `%s`: `%s`\n", excluded.Query, excluded.Reason)
		}
		b.WriteByte('\n')
	}
	var excerpts []operatorExcerpt
	for _, q := range report.Queries {
		if q.OperatorCounts != nil {
			excerpts = append(excerpts, operatorExcerpt{target: q.TargetID, status: q.Status, counts: q.OperatorCounts})
		}
	}
	if len(excerpts) > 0 {
		if err := renderOperatorExcerpt(&b, excerpts); err != nil {
			return err
		}
	}
	writeSeekComparisonMarkdown(&b, report.Queries)
	if report.IndexComparisonTarget != "" {
		writeIndexComparisonMarkdown(&b, report.Queries)
	}
	writeIndexComparisonGroups(&b, report.IndexComparisonTargets, report.Queries)
	indexComparison := report.IndexComparisonTarget != "" || len(report.IndexComparisonTargets) > 0
	ordinals := map[string]int{}
	for _, query := range report.Queries {
		title := query.Name
		if query.Variant != nil {
			if query.SeekComparison != nil || indexComparison {
				title += " (" + query.Variant.Label + ")"
			} else {
				// The omitted shape "(none)" and a parameter called "none"
				// otherwise yield the same Markdown anchor.
				ordinals[query.Name]++
				title += fmt.Sprintf(" [variant %d] %s", ordinals[query.Name], query.Variant.Label)
			}
		}
		fmt.Fprintf(&b, "## %s\n\n", title)
		id := planReportQueryTargetID(query)
		fmt.Fprintf(&b, "- Target ID: `%s`\n", id)
		if origin, ok := origins[id]; ok {
			fmt.Fprintf(&b, "- SQL source: %s\n", origin.markdownSource())
		} else if family, ok := origins[planReportTargetID(query.Name, query.Scope)]; ok && family.TemplateSHA256 != "" {
			fmt.Fprintf(&b, "- SQL template source: %s\n", family.markdownSource())
		}
		fmt.Fprintf(&b, "- Catalog: `%s`\n", query.Catalog)
		if query.Scope != "" {
			fmt.Fprintf(&b, "- Scope: `%s`\n", query.Scope)
		}
		fmt.Fprintf(&b, "- Kind: `%s`\n", query.Kind)
		fmt.Fprintf(&b, "- Status: `%s`\n", query.Status)
		fmt.Fprintf(&b, "- SQL SHA-256: `%s`\n", query.SQLSHA256)
		if query.DDLSHA256 != "" {
			fmt.Fprintf(&b, "- DDL SHA-256: `%s`\n", query.DDLSHA256)
		}
		if query.ProtoDescriptorSHA256 != "" {
			fmt.Fprintf(&b, "- Proto descriptor SHA-256: `%s`\n", query.ProtoDescriptorSHA256)
		}
		if query.OperatorTreeSHA256 != "" {
			fmt.Fprintf(&b, "- Operator tree SHA-256: `%s`\n", query.OperatorTreeSHA256)
		}
		if len(query.OperatorFamilies) > 0 {
			fmt.Fprintf(&b, "- Operator families: `%s`\n", strings.Join(query.OperatorFamilies, "`, `"))
		}
		if counts := planReportFormatOperatorFamilyCounts(query.OperatorFamilyCounts); counts != "" {
			fmt.Fprintf(&b, "- Operator family counts: `%s`\n", counts)
		}
		if len(query.ClassificationNotes) > 0 {
			for _, warning := range query.ClassificationNotes {
				fmt.Fprintf(&b, "- Classification warning `%s`: %s\n", warning.ID, warning.Message)
			}
		}
		b.WriteByte('\n')
		writePlanReportMutationCountsMarkdown(&b, query)
		fmt.Fprintf(&b, "```sql\n%s\n```\n\n", strings.TrimSpace(query.SQL))
		if query.Error != "" {
			fmt.Fprintf(&b, "```text\n%s\n```\n\n", query.Error)
			continue
		}
		fmt.Fprintf(&b, "```text\n%s\n```\n\n", query.Plan)
		writeReferenceOriginsMarkdown(&b, query.ReferenceOrigins)
		writeComputedFieldsMarkdown(&b, query.ComputedFields)
	}
	if len(report.ContractEvaluations) > 0 {
		fmt.Fprintf(&b, "## Contract Evaluations\n\n")
		fmt.Fprintf(&b, "- Status: `%s`\n", report.ContractSummary.Status)
		fmt.Fprintf(&b, "- Passed: `%d`\n", report.ContractSummary.Passed)
		fmt.Fprintf(&b, "- Failed: `%d`\n", report.ContractSummary.Failed)
		if report.ContractSummary.NotEvaluated > 0 {
			fmt.Fprintf(&b, "- Not evaluated: `%d`\n", report.ContractSummary.NotEvaluated)
		}
		if len(report.ContractSummary.EnvironmentWarnings) > 0 {
			fmt.Fprintf(&b, "- Environment warnings: `%s`\n", strings.Join(report.ContractSummary.EnvironmentWarnings, "`, `"))
		}
		b.WriteByte('\n')
		for _, evaluation := range report.ContractEvaluations {
			fmt.Fprintf(&b, "### %s\n\n", evaluation.Name)
			if evaluation.Query != "" {
				fmt.Fprintf(&b, "- Query: `%s`\n", evaluation.Query)
			}
			fmt.Fprintf(&b, "- Target ID: `%s`\n", evaluation.TargetID)
			if evaluation.Scope != "" {
				fmt.Fprintf(&b, "- Scope: `%s`\n", evaluation.Scope)
			}
			fmt.Fprintf(&b, "- Status: `%s`\n", evaluation.Status)
			if evaluation.Reason != "" {
				fmt.Fprintf(&b, "- Reason: `%s`\n", evaluation.Reason)
			}
			if evaluation.Error != "" {
				fmt.Fprintf(&b, "- Error: `%s`\n", evaluation.Error)
			}
			fmt.Fprintf(&b, "- Stability: `%s` check_recommended=%t replayable_from_report=%t\n", evaluation.Stability.Tier, evaluation.Stability.CheckRecommended, evaluation.Stability.ReplayableFromReport)
			for _, result := range evaluation.Results {
				label := result.OperatorFamily
				if label == "" {
					label = result.Rule
				}
				fmt.Fprintf(&b, "- `%s`: `%s` observed=%d max=%d", label, result.Status, result.ObservedCount, result.MaxCount)
				if result.FailureKind != "" {
					fmt.Fprintf(&b, " failure_kind=`%s`", result.FailureKind)
				}
				if result.DiagnosticID != "" {
					fmt.Fprintf(&b, " diagnostic_id=`%s`", result.DiagnosticID)
				}
				if result.MatchedOperatorIndexes != nil {
					fmt.Fprintf(&b, " matched_operator_indexes=`%s`", planReportFormatInt32List(*result.MatchedOperatorIndexes))
				}
				b.WriteByte('\n')
				for _, remediation := range result.Remediation {
					fmt.Fprintf(&b, "  - remediation `%s` (%s, confidence=%s, auto_fix=%t): %s\n", remediation.Kind, remediation.AppliesTo, remediation.Confidence, remediation.AutoFix, remediation.Message)
				}
			}
			b.WriteByte('\n')
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// planReportFormatOperatorFamilyCounts renders observed (non-zero) operator
// family counts for the human-readable Markdown report. Machine-readable
// YAML/JSON output keeps the complete zero-filled map for CEL replay.
func planReportFormatOperatorFamilyCounts(counts map[string]int) string {
	families := make([]string, 0, len(counts))
	for family := range counts {
		if counts[family] > 0 {
			families = append(families, family)
		}
	}
	sort.Strings(families)
	parts := make([]string, 0, len(families))
	for _, family := range families {
		parts = append(parts, fmt.Sprintf("%s=%d", family, counts[family]))
	}
	return strings.Join(parts, "`, `")
}

func planReportFormatInt32List(values []int32) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, fmt.Sprint(value))
	}
	return strings.Join(parts, ",")
}

func planReportFederatedQueryIsZero(q querygen.QueryCodegenFederatedQuery) bool {
	return q.Connection == "" && q.SpannerSource == "" && q.InnerSQL == "" && q.OuterSQL == ""
}

// The normalization of raw QueryPlans into contract-evaluator inputs lives
// in the lightweight plancontract package so it can be reused against plans
// obtained outside this command. These aliases keep the historical
// planReport* names used throughout this package and its tests.

func planReportOperators(plan *spannerpb.QueryPlan) []planReportOperator {
	return plancontract.NormalizeOperators(plan)
}

func planReportOperatorEdges(plan *spannerpb.QueryPlan) []planReportOperatorEdge {
	return plancontract.NormalizeOperatorEdges(plan)
}

func planReportOperatorTreeDigest(plan *spannerpb.QueryPlan) string {
	return plancontract.OperatorTreeDigest(plan)
}

func planReportClassificationWarnings(operators []planReportOperator) []planReportDiagnostic {
	return plancontract.ClassificationWarnings(operators)
}

func planReportOperatorFamilies(operators []planReportOperator) []string {
	return plancontract.ObservedOperatorFamilies(operators)
}

func planReportOperatorFamily(node *spannerpb.PlanNode) string {
	return plancontract.OperatorFamily(node)
}

func planReportOperatorMetadataString(node *spannerpb.PlanNode, key string) string {
	return plancontract.OperatorMetadataString(node, key)
}

func planReportVariantTargetID(name, scope string, variant *querygen.QueryCodegenPlanQueryVariant, canonical bool) string {
	return workload.TargetID(name, planContractScope(scope), variant, canonical)
}
