package querycli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/apstndb/spanalyzer/profile"
	"google.golang.org/protobuf/types/known/structpb"
)

type profileBindings = profilecheck.Bindings

type profileScanMetrics struct {
	profile.Scan
	// Access is the structural PLAN reading of this scan node, joined by its
	// plan node index. It is omitted when the access-path classifier does not
	// recognize the node.
	Access *profileScanAccess `json:"access,omitempty"`
}

// profileScanAccess is derived from the captured PLAN metadata by the same
// classifier plan-report uses; it is not a measured counter. FullScan reads
// the node's "Full scan" metadata, which Spanner omits on non-full scans.
// LeadingEqualityPrefix needs declared key columns, which only schema-pair
// captures supply; it is omitted whenever it is unknown. The relationship
// fields are omitted unless the classifier proves them.
type profileScanAccess struct {
	FullScan                bool   `json:"full_scan"`
	LeadingEqualityPrefix   *int64 `json:"leading_equality_prefix,omitempty"`
	RelationshipHint        string `json:"relationship_hint,omitempty"`
	SourceIndexScan         *int32 `json:"source_index_scan,omitempty"`
	PhysicalSourceIndexScan *int32 `json:"physical_source_index_scan,omitempty"`
}

type profileMetrics struct {
	ServerStatisticsPartial bool            `json:"server_statistics_partial,omitempty"`
	OperatorCounts          *operatorCounts `json:"operator_counts,omitempty"`
	RenderedTree            string          `json:"rendered_tree,omitempty"`
	PlanNodesSHA256         string          `json:"plan_nodes_sha256,omitempty"`
	SQLSHA256               string          `json:"sql_sha256"`
	ExecutionSQLSHA256      string          `json:"execution_sql_sha256,omitempty"`
	RowsScanned             *structpb.Value `json:"rows_scanned"`
	QueryPlanCached         *structpb.Value `json:"query_plan_cached"`
	// DeletedRowsScanned is query_stats.deleted_rows_scanned, null when
	// absent; an explicit 0 stays.
	DeletedRowsScanned *structpb.Value `json:"deleted_rows_scanned"`
	CPUTime            *structpb.Value `json:"cpu_time"`
	ElapsedTime        *structpb.Value `json:"elapsed_time"`
	// OptimizerVersion and OptimizerStatisticsPackage are what this capture
	// reported in query_stats, recorded or live; null when absent or, for
	// the package, empty.
	OptimizerVersion           *structpb.Value `json:"optimizer_version"`
	OptimizerStatisticsPackage *structpb.Value `json:"optimizer_statistics_package"`
	profile.QueryMetrics
	ClientFirstRowTime *structpb.Value      `json:"client_first_row_time,omitempty"`
	ClientDrainTime    *structpb.Value      `json:"client_drain_time,omitempty"`
	BatchCounts        []profile.BatchCount `json:"batch_counts,omitempty"`
	// RowsReturnedReceipt is set for returning DML: "consistent" when
	// queryStats.rows_returned equals the returned rows, "reported_zero" when
	// it is 0 although rows were returned, and "absent" without the field.
	RowsReturnedReceipt string               `json:"rows_returned_receipt,omitempty"`
	Scans               []profileScanMetrics `json:"scans"`
	HashJoins           []profile.HashJoin   `json:"hash_joins,omitempty"`
}
type profileComparison struct {
	RowPolicy *profileRowPolicy `json:"row_policy,omitempty"`
	Axis      string            `json:"axis,omitempty"`
	InputPair int               `json:"input_pair,omitempty"`
	Variant   string            `json:"variant,omitempty"`
	CaseID    string            `json:"case_id"`
	// StatementKind is "query" or "dml". Equivalence names what matched:
	// "result_rows" for queries, "affected_row_count_only" for DML and
	// "returned_rows_and_affected_row_count" for DML with THEN RETURN.
	StatementKind string `json:"statement_kind"`
	Equivalence   string `json:"equivalence"`
	ResultRows    int    `json:"result_rows"`
	DistinctRows  int    `json:"distinct_rows"`
	// The row and column comparisons are omitted for DML without THEN RETURN.
	ResultMultisetEqual *bool          `json:"result_multiset_equal,omitempty"`
	OrderedEqual        *bool          `json:"ordered_equal,omitempty"`
	ColumnNamesEqual    *bool          `json:"column_names_equal,omitempty"`
	AffectedRows        *int64         `json:"affected_rows,omitempty"`
	DMLStatement        string         `json:"dml_statement,omitempty"`
	FixtureComparison   string         `json:"fixture_comparison"`
	Warnings            []string       `json:"warnings,omitempty"`
	Baseline            profileMetrics `json:"baseline"`
	Candidate           profileMetrics `json:"candidate"`
	// Samples lists the measured rounds of a scheduled capture in execution
	// order; Baseline and Candidate repeat its first round.
	Samples []profileSample `json:"samples,omitempty"`
	// SampleSummary condenses Samples; it is present exactly when they are.
	SampleSummary *profileSampleSummary `json:"sample_summary,omitempty"`
	// CommitStats is set by --measure-commit-stats for DML comparisons.
	CommitStats *profileCommitStats `json:"commit_stats,omitempty"`
	// CommitStatsSkipReason is set when --commit-stats-policy=eligible did
	// not probe this DML pair; commit_stats is then encoded as null.
	CommitStatsSkipReason string `json:"commit_stats_skip_reason,omitempty"`
}

// profileComparisonFields has profileComparison's fields without its
// MarshalJSON method.
type profileComparisonFields profileComparison

// MarshalJSON encodes a skipped commit probe as an explicit null
// commit_stats; otherwise the field stays omitted when unset.
func (c profileComparison) MarshalJSON() ([]byte, error) {
	if c.CommitStatsSkipReason == "" {
		return json.Marshal(profileComparisonFields(c))
	}
	// The outer field is shallower, so it replaces the embedded omitempty
	// field of the same JSON name.
	return json.Marshal(struct {
		profileComparisonFields
		CommitStats *profileCommitStats `json:"commit_stats"`
	}{profileComparisonFields: profileComparisonFields(c)})
}

type loadedProfile struct {
	rowPolicy      *profileRowPolicy
	arrayPositions []int
	*profilecheck.Decoded
	clientFirst, clientDrain *structpb.Value
	// scanTargets supplies schema facts for access paths on a live capture.
	scanTargets []plancontract.ScanTarget
}

func runProfileCompare(name string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(flagOutput(args, stdout, stderr))
	var rowFlags profileRowPolicy
	rowFlags.bind(fs)
	output := fs.String("output", "json", "output format: json or markdown (operator excerpt)")
	includeTree := fs.Bool("include-rendered-tree", false, "include a projected PROFILE tree in each measured side (retains identifiers)")
	baseline := fs.String("baseline", "", "baseline PROFILE capture JSON")
	candidate := fs.String("candidate", "", "candidate PROFILE capture JSON")
	batch := fs.String("batch", "", "JSON manifest of saved PROFILE pairs, or with --phase-ddl a live v1alpha1 list of workload files")
	rewriteFile := fs.String("rewrites", "", "JSON read-only SQL variants with shared bindings on --database or one --fixture, one pair per variant with --phase-ddl")
	diffValues := fs.Bool("include-diff-values", false, "with --rewrites, include the first differing row values (may expose sensitive data)")
	capture := fs.String("capture", "", "JSON workload of PROFILE statement pairs (DML requires --fixture, or --database with --rollback-dml)")
	configPath := fs.String("config", "", "with --cases, query code generation config whose registered targets of --catalog form the schema-pair workload")
	catalog := fs.String("catalog", "", "with --config and --cases, the Spanner catalog whose DDL --baseline-ddl and --candidate-ddl replace")
	cases := fs.String("cases", "", "JSON cases naming config targets and their explicit typed-parameter values; an alternative to --capture for --baseline-ddl and --candidate-ddl")
	database := fs.String("database", "", "Spanner database resource for --capture")
	scanDDL := fs.String("scan-ddl", "", "with --capture and --database, local DDL file whose tables and indexes supply declared keys for the scans' access readings; when the database's INFORMATION_SCHEMA index snapshot is readable, the indexes on the tables it declares are checked against that snapshot; it does not certify the database's full schema")
	rollbackDML := fs.Bool("rollback-dml", false, "with --capture and --database, allow INSERT, UPDATE and DELETE pairs: each side runs in its own read-write transaction that is always rolled back, so its row writes are not committed, but it can lock rows and contend with other work until the rollback; the seed and any effects outside the transaction are not attested")
	var fixtures []string
	fs.Func("fixture", "JSON fixture (DDL and seed) for --capture on a cold-started pinned Omni; allows INSERT, UPDATE and DELETE pairs, each rolled back; repeat to run the same workload on several seeded data sets on one runtime", func(value string) error {
		if strings.TrimSpace(value) == "" {
			return errors.New("fixture path is empty")
		}
		fixtures = append(fixtures, value)
		return nil
	})
	baselineDDL := fs.String("baseline-ddl", "", "baseline DDL file for --fixture; with --candidate-ddl, runs baselines and candidates on two databases seeded from the same fixture")
	var candidateDDLs []string
	fs.Func("candidate-ddl", "candidate DDL file for --fixture; repeat for multiple schema pairs", func(value string) error {
		if strings.TrimSpace(value) == "" {
			return errors.New("candidate DDL path is empty")
		}
		candidateDDLs = append(candidateDDLs, value)
		return nil
	})
	mutationScenarios := fs.String("mutation-scenarios", "", "with --fixture, --baseline-ddl and --candidate-ddl, JSON Mutation API write and delete scenarios; each commits once per schema in a fresh fixture database and reports CommitStats mutation counts; --capture is then optional")
	measureCommitStats := fs.Bool("measure-commit-stats", false, "with --baseline-ddl and --candidate-ddl, commit each INSERT, UPDATE or DELETE case once per schema in a fresh fixture database and report CommitStats mutation counts")
	commitStatsPolicy := fs.String("commit-stats-policy", "", "with --measure-commit-stats: strict (default) requires every INSERT, UPDATE or DELETE pair to execute the same DML on both sides; eligible skips the commit probe of pairs that do not and reports commit_stats null with a reason")
	var phaseFlags profilePhaseFlags
	phaseFlags.bind(fs)
	var versions optimizerVersions
	versions.bind(fs)
	optimizerVersion := fs.String("optimizer-version", "", "with --fixture or --database, optimizer version sent with every PROFILE capture and commit probe; defaults to SPANNER_OPTIMIZER_VERSION, then the runtime default")
	optimizerStatisticsPackage := fs.String("optimizer-statistics-package", "", "with --fixture or --database, optimizer statistics package sent with every PROFILE capture and commit probe; defaults to SPANNER_OPTIMIZER_STATISTICS_PACKAGE, then none; conflicts with a fixture that sets analyze")
	extractionPath := fs.String("extraction-manifest", "", "caller-declared SQL origins and gaps for --capture or --cases (config-relative with --cases)")
	omniTag := fs.String("omni-tag", "", "cold-start Omni tag from the selected registry (omit to use its default)")
	runtimeTargets := fs.String("runtime-targets", "", "with --fixture, runtime target registry file for the cold-started Omni; default uses pins bundled with this binary")
	warmup := fs.Int("warmup", 0, "unreported warmup rounds per live pair")
	repeat := fs.Int("repeat", 1, "measured rounds per live pair, alternating the first side when both are live")
	var measurement measurementFlags
	measurement.bind(fs)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	if !validOperatorOutput(*output) {
		return fmt.Errorf("unsupported --output %q", *output)
	}
	if *output != "json" && (*includeTree || *diffValues) {
		return errors.New("--include-rendered-tree and --include-diff-values require --output json")
	}
	phases, err := phaseFlags.prepare(fs, len(fixtures), *capture, measurement.purpose)
	if err != nil {
		return err
	}
	rewrites, err := prepareProfileRewrites(fs, *rewriteFile, *diffValues, len(fixtures), *database, phases != nil)
	if err != nil {
		return err
	}
	policy, err := rowFlags.resolve(rewrites, *rollbackDML || *measureCommitStats || *mutationScenarios != "")
	if err != nil {
		return err
	}
	if rewrites != nil {
		*capture = *rewriteFile
		// A phase runs the prepared pairs through the usual SELECT checks,
		// not the separate single-baseline rewrite reporter.
		if phases != nil && policy == nil {
			policy = &profileRowPolicy{Mode: rewrites.order}
		}
	}
	if phases != nil && *batch != "" {
		phases.batch = true
		*capture, *batch = *batch, ""
	}
	matrixFlags := []string{"equivalence-mode", "unordered-array-column", "output", "capture", "database", "fixture", "extraction-manifest", "include-rendered-tree"}
	if phases != nil && phases.compareAxes {
		matrixFlags = append(matrixFlags, "warmup", "repeat", "batch", "rewrites", "phase-ddl", "compare-axes", "phase-wait", "fixture-timeout", "measurement-purpose", "measurement-out")
	}
	if err := versions.checkFlags(fs, matrixFlags...); err != nil {
		return err
	}
	if versions != nil && (*capture == "" || len(fixtures) > 1 || len(fixtures) == 0 && strings.TrimSpace(*database) == "") {
		return errors.New("--optimizer-versions requires --capture with one --fixture or --database")
	}
	if *includeTree && *mutationScenarios != "" && *cases == "" && *capture == "" {
		return errors.New("--include-rendered-tree requires PROFILE comparisons")
	}
	if err := measurement.validate(fs, len(fixtures), len(candidateDDLs), *database != "" && *capture != ""); err != nil {
		return err
	}
	// The flag checks below only need whether a fixture was given.
	fixture := ""
	if len(fixtures) != 0 {
		fixture = fixtures[0]
	}
	encode := func(report any) error {
		if *output != "json" {
			return writeProfileExcerpt(stdout, report)
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	scheduled := false
	fs.Visit(func(f *flag.Flag) { scheduled = scheduled || f.Name == "warmup" || f.Name == "repeat" })
	if err := profileConfigFlagError(*configPath, *catalog, *cases, *capture, *baselineDDL); err != nil {
		return err
	}
	// The cases are the workload; the checks below treat them like --capture.
	workload := *capture
	if *cases != "" {
		workload = *cases
	}
	if *extractionPath != "" && workload == "" {
		return errors.New("--extraction-manifest requires --capture or --cases")
	}
	if scheduled && workload == "" {
		return errors.New("--warmup and --repeat require --capture or --cases")
	}
	if *warmup < 0 || *repeat < 1 {
		return errors.New("--warmup must be at least 0 and --repeat at least 1")
	}
	if *mutationScenarios != "" && (fixture == "" || *baselineDDL == "" || len(candidateDDLs) == 0) {
		return errors.New("--mutation-scenarios requires --fixture, --baseline-ddl and --candidate-ddl")
	}
	// Mutation scenarios alone are a complete schema-pair workload.
	seededWorkload := workload
	if seededWorkload == "" {
		seededWorkload = *mutationScenarios
	}
	if err := profileFixtureFlagError(fixture, *database, seededWorkload); err != nil {
		return err
	}
	if err := profileSchemaPairFlagError(fixture, *baselineDDL, len(candidateDDLs) != 0, *measureCommitStats, *commitStatsPolicy); err != nil {
		return err
	}
	if *omniTag != "" && fixture == "" {
		return errors.New("--omni-tag requires --fixture")
	}
	if *runtimeTargets != "" && fixture == "" {
		return errors.New("--runtime-targets requires --capture and --fixture")
	}
	if *optimizerVersion != "" && fixture == "" && strings.TrimSpace(*database) == "" {
		return errors.New("--optimizer-version requires --capture with --fixture or --database")
	}
	if *optimizerStatisticsPackage != "" && fixture == "" && strings.TrimSpace(*database) == "" {
		return errors.New("--optimizer-statistics-package requires --capture with --fixture or --database")
	}
	if *rollbackDML && (workload == "" || strings.TrimSpace(*database) == "") {
		return errors.New("--rollback-dml requires --capture and --database")
	}
	if *scanDDL != "" && (workload == "" || strings.TrimSpace(*database) == "") {
		return errors.New("--scan-ddl requires --capture and --database")
	}
	if seededWorkload != "" {
		if *baseline != "" || *candidate != "" || *batch != "" {
			return errors.New("--capture cannot be combined with --batch, --baseline, or --candidate")
		}
		var schedule *profileSchedule
		// The defaults keep the unscheduled report.
		if *warmup != 0 || *repeat != 1 {
			schedule = &profileSchedule{Warmup: *warmup, Repeat: *repeat, Order: profileAlternatingOrder}
		}
		var err error
		var optimizer profileOptimizerRequest
		if fixture != "" || strings.TrimSpace(*database) != "" {
			if versions != nil {
				// Each matrix cell supplies its own request-level version.
				optimizer.Source = profileOptimizerSourceFlag
			} else if optimizer, err = resolveProfileOptimizer(*optimizerVersion, os.Getenv); err != nil {
				return err
			}
			if err = optimizer.resolveStatisticsPackage(*optimizerStatisticsPackage, os.Getenv); err != nil {
				return err
			}
		}
		var extraction *extractionEvidence
		if *extractionPath != "" {
			file := *extractionPath
			if *cases != "" {
				file = resolveOutputPath(filepath.Dir(*configPath), file)
			}
			extraction, err = loadExtraction(file)
			if err != nil {
				return err
			}
		}
		pairOptions := profileSchemaPairOptions{RowPolicy: policy,
			FixturePath: fixture, WorkloadPath: *capture, Extraction: extraction, BaselineDDL: *baselineDDL, MutationScenariosPath: *mutationScenarios,
			Schedule: schedule, IncludeTree: *includeTree, MeasureCommitStats: *measureCommitStats, CommitStatsPolicy: *commitStatsPolicy,
			Optimizer: optimizer, RuntimeTargets: *runtimeTargets, Config: profileConfigOptions(*configPath, *catalog, *cases),
		}
		seededOptions := profileSeededOptions{RowPolicy: policy, Phases: phases, Rewrites: rewrites,
			Versions:    versions,
			FixturePath: fixture, WorkloadPath: *capture, Extraction: extraction, Schedule: schedule, IncludeTree: *includeTree, Optimizer: optimizer, RuntimeTargets: *runtimeTargets,
		}
		deps := defaultProfileSeededDeps()
		deps.OmniTag = *omniTag
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		m := newProfileMeasurement(measurement, len(fixtures))
		deps.measurement = m
		report, err := m.capture(measurement.out, func() (any, error) {
			if len(fixtures) > 0 {
				prepare := prepareSeededFixtureRun(seededOptions, deps)
				if *baselineDDL != "" {
					prepare = prepareSchemaFixtureRun(pairOptions, candidateDDLs, deps)
				}
				return captureProfileFixtureMatrix(ctx, deps, *runtimeTargets, fixtures, prepare)
			}
			return captureAndCompareProfiles(ctx, profileDatabaseOptions{RowPolicy: policy, Rewrites: rewrites,
				Versions: versions,
				Database: *database, WorkloadPath: *capture, Extraction: extraction, Schedule: schedule, IncludeTree: *includeTree, Optimizer: optimizer, RollbackDML: *rollbackDML, ScanDDLPath: *scanDDL,
			}, defaultProfileDatabaseDeps())
		})
		if err != nil {
			return err
		}
		if batch, ok := report.(profileBatchComparison); ok && batch.failedPhases() {
			return errors.Join(encode(batch), errors.New("PROFILE DDL phases incomplete, inspect ddl_phases.phases for the first failed step"))
		}
		if batch, ok := report.(profileBatchComparison); ok && batch.failedRewrites() {
			return errors.Join(encode(batch), errors.New("PROFILE rewrites contain a mismatch, an unstable baseline or an incomplete comparison"))
		}
		if batch, ok := report.(profileBatchComparison); ok && batch.OptimizerMatrix != nil && !batch.OptimizerMatrix.Complete {
			batch.Measurement.Status = "failed"
			batch.Measurement.TimingUse = "incomplete"
			// The opt-in matrix can return a partial report after setup,
			// capture and teardown finish without infrastructure errors.
			if len(batch.Measurement.Fixtures) == 1 {
				batch.Measurement.Fixtures[0].Status = "failed"
			}
			return errors.Join(encode(batch), errors.New("PROFILE optimizer matrix contains failed captures or result comparisons"))
		}
		return encode(report)
	}
	if *database != "" {
		return errors.New("--database requires --capture")
	}
	if *batch != "" {
		if *baseline != "" || *candidate != "" {
			return errors.New("--batch cannot be combined with --baseline or --candidate")
		}
		report, err := compareProfileBatch(*batch, *includeTree, policy)
		if err != nil {
			return err
		}
		return encode(report)
	}
	if *baseline == "" || *candidate == "" {
		return fmt.Errorf("--baseline and --candidate are required")
	}
	report, err := compareProfileFiles(*baseline, *candidate, *includeTree, policy)
	if err != nil {
		return err
	}
	return encode(report)
}

func compareProfileFiles(baseline, candidate string, includeTree bool, policy *profileRowPolicy) (profileComparison, error) {
	a, err := loadProfile(baseline)
	if err != nil {
		return profileComparison{}, fmt.Errorf("baseline: %w", err)
	}
	b, err := loadProfile(candidate)
	if err != nil {
		return profileComparison{}, fmt.Errorf("candidate: %w", err)
	}
	a, err = policy.project(a)
	if err != nil {
		return profileComparison{}, fmt.Errorf("baseline: %w", err)
	}
	b, err = policy.project(b)
	if err != nil {
		return profileComparison{}, fmt.Errorf("candidate: %w", err)
	}
	return compareProfiles(a, b, includeTree)
}

func loadProfile(path string) (*loadedProfile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return decodeProfile(data)
}

func decodeProfile(data []byte) (*loadedProfile, error) {
	return loaded(profilecheck.Decode(data))
}

func loaded(p *profilecheck.Decoded, err error) (*loadedProfile, error) {
	if err != nil {
		return nil, err
	}
	return &loadedProfile{Decoded: p}, nil
}

func compareProfiles(a, b *loadedProfile, includeTree bool) (profileComparison, error) {
	if err := compatibleRowPolicy(a, b); err != nil {
		return profileComparison{}, err
	}
	e, err := profilecheck.Compare(a.Decoded, b.Decoded)
	if err != nil {
		return profileComparison{}, err
	}
	if a.rowPolicy.ordered() && !*e.OrderedEqual {
		return profileComparison{}, &rowPolicyError{"result_order"}
	}
	result := profileComparison{
		RowPolicy: a.rowPolicy,
		CaseID:    e.CaseID, StatementKind: e.StatementKind, Equivalence: e.Equivalence,
		ResultRows: e.ResultRows, DistinctRows: e.DistinctRows,
		ResultMultisetEqual: e.ResultMultisetEqual, OrderedEqual: e.OrderedEqual,
		ColumnNamesEqual: e.ColumnNamesEqual, AffectedRows: e.AffectedRows,
		DMLStatement: e.DMLStatement, FixtureComparison: e.FixtureComparison, Warnings: e.Warnings,
		Baseline: a.metrics(), Candidate: b.metrics(),
	}
	if includeTree {
		result.Baseline.RenderedTree, err = renderProfileTree(a.Result.GetStats())
		if err != nil {
			return profileComparison{}, fmt.Errorf("baseline: %w", err)
		}
		result.Candidate.RenderedTree, err = renderProfileTree(b.Result.GetStats())
		if err != nil {
			return profileComparison{}, fmt.Errorf("candidate: %w", err)
		}
	}
	return result, nil
}

func (p *loadedProfile) metrics() profileMetrics {
	summary := profile.Summarize(p.Result.GetStats())
	m := profileMetrics{
		ServerStatisticsPartial:    p.PartialStats(),
		OperatorCounts:             countOperators(p.Result.GetStats().GetQueryPlan()),
		PlanNodesSHA256:            summary.PlanNodesSHA256,
		ClientFirstRowTime:         p.clientFirst,
		ClientDrainTime:            p.clientDrain,
		SQLSHA256:                  planReportDigest(p.Capture.SQL),
		RowsScanned:                summary.RowsScanned,
		QueryPlanCached:            summary.QueryPlanCached,
		DeletedRowsScanned:         summary.DeletedRowsScanned,
		CPUTime:                    summary.CPUTime,
		ElapsedTime:                summary.ElapsedTime,
		OptimizerVersion:           summary.OptimizerVersion,
		OptimizerStatisticsPackage: summary.OptimizerStatisticsPackage,
		QueryMetrics:               summary.QueryMetrics,
		BatchCounts:                summary.BatchCounts,
		RowsReturnedReceipt:        p.RowsReturned,
		Scans:                      make([]profileScanMetrics, len(summary.Scans)),
		HashJoins:                  summary.HashJoins,
	}
	if p.Capture.ExecutionSQL != "" {
		m.ExecutionSQLSHA256 = planReportDigest(p.Capture.ExecutionSQL)
	}
	access := profileScanAccessByIndex(profileExecutedSQL(p.Capture.SQL, p.Capture.ExecutionSQL), p.Result.GetStats().GetQueryPlan(), p.scanTargets)
	for i, scan := range summary.Scans {
		m.Scans[i] = profileScanMetrics{Scan: scan, Access: access[scan.Index]}
	}
	return m
}

// profileScanAccessByIndex classifies the PLAN's access paths and keys them
// by scan node index. sql is the executed text; the relationship hints parse
// it, and an unparseable or opaque statement leaves them absent.
func profileScanAccessByIndex(sql string, plan *spannerpb.QueryPlan, targets []plancontract.ScanTarget) map[int32]*profileScanAccess {
	paths := planReportAccessPaths(plan, targets)
	annotateScanRelationships(sql, plan, paths, targets)
	out := make(map[int32]*profileScanAccess, len(paths))
	for _, path := range paths {
		out[path.ScanIndex] = &profileScanAccess{
			FullScan: path.FullScan, LeadingEqualityPrefix: path.LeadingEqualityPrefix,
			RelationshipHint: path.RelationshipHint, SourceIndexScan: path.SourceIndexScan,
			PhysicalSourceIndexScan: path.PhysicalSourceIndexScan,
		}
	}
	return out
}

func profileConfigOptions(config, catalog, cases string) *profileConfigInput {
	if cases == "" {
		return nil
	}
	return &profileConfigInput{ConfigPath: config, Catalog: catalog, CasesPath: cases}
}
