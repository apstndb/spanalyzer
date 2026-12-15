package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/sqlinspect"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/cloudspannerecosystem/memefish/token"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// Metadata absent from a Spanner ResultSet is supplied by the capture producer.
type profileCapture struct {
	Version string `json:"version"`
	CaseID  string `json:"case_id"`
	SQL     string `json:"sql"`
	// ExecutionSQL is the exact statement text sent to Spanner when it
	// differs from the SQL that identifies the case.
	ExecutionSQL  string          `json:"execution_sql,omitempty"`
	Mode          string          `json:"mode"`
	Complete      bool            `json:"complete"`
	FixtureSHA256 string          `json:"fixture_sha256,omitempty"`
	Bindings      profileBindings `json:"bindings"`
	ResultSet     json.RawMessage `json:"result_set"`
}

type profileBindings map[string]struct {
	Type  json.RawMessage `json:"type"`
	Value json.RawMessage `json:"value"`
}

type profileScanMetrics struct {
	Index       int32           `json:"index"`
	Target      string          `json:"target"`
	ScanType    string          `json:"scan_type,omitempty"`
	ScannedRows *structpb.Value `json:"scanned_rows"`
	SeekCount   *structpb.Value `json:"seek_count"`
	Executions  *structpb.Value `json:"executions"`
	// DeletedRows is the scan's deleted_rows total: deleted rows it read
	// past. Null when the capture did not report it; an explicit 0 stays.
	DeletedRows *structpb.Value `json:"deleted_rows"`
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

// profileHashJoinMetrics keeps totals local to their plan node. Spooling
// and spilling have distinct counter names and are never inferred from disk use.
type profileHashJoinMetrics struct {
	Index            int32           `json:"index"`
	ExtraBuildPasses *structpb.Value `json:"extra_build_passes"`
	DiskUsage        *structpb.Value `json:"disk_usage"`
	RowsSpooled      *structpb.Value `json:"rows_spooled"`
	RowsSpilled      *structpb.Value `json:"rows_spilled"`
}

type profileMetrics struct {
	SQLSHA256          string          `json:"sql_sha256"`
	ExecutionSQLSHA256 string          `json:"execution_sql_sha256,omitempty"`
	RowsScanned        *structpb.Value `json:"rows_scanned"`
	QueryPlanCached    *structpb.Value `json:"query_plan_cached"`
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
	// RowsReturnedReceipt is set for returning DML: "consistent" when
	// queryStats.rows_returned equals the returned rows, "reported_zero" when
	// it is 0 although rows were returned, and "absent" without the field.
	RowsReturnedReceipt string                   `json:"rows_returned_receipt,omitempty"`
	Scans               []profileScanMetrics     `json:"scans"`
	HashJoins           []profileHashJoinMetrics `json:"hash_joins,omitempty"`
}
type profileComparison struct {
	CaseID string `json:"case_id"`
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

const profileDMLWarning = "DML profiles match only on the exact affected-row count under the same bindings; " +
	"which rows changed, the written values and the statements' effects are not compared. " +
	"Each PROFILE executed the DML; the capture producer must isolate or roll back its writes."

const profileReturningWarning = "Returning DML profiles match on the exact affected-row count and the THEN RETURN rows " +
	"under the same bindings; written values outside the returned columns are not compared. " +
	"Each PROFILE executed the DML; the capture producer must isolate or roll back its writes."

const profileRowsReturnedWarning = "queryStats.rows_returned is 0 although the returning DML returned rows " +
	"(observed on Spanner Omni 2026.r4-lts.3); the returned rows were checked against the exact affected-row count instead."

type loadedProfile struct {
	capture profileCapture
	result  spannerpb.ResultSet
	binds   map[string]profileBind
	// dml is the verb (INSERT, UPDATE or DELETE) of a DML capture with an
	// exact row count; it is empty for a query.
	dml      string
	affected int64
	// returning marks DML with THEN RETURN; its rows are compared like a
	// query's and their count equals affected.
	returning bool
	// rowsReturned is the queryStats.rows_returned receipt for returning DML.
	rowsReturned string
	// scanTargets holds the capturing schema's tables and indexes when known;
	// it lets the scan access readings use declared key columns.
	scanTargets []plancontract.ScanTarget
}
type profileBind struct {
	typ  *spannerpb.Type
	wire string
}

func runProfileCompare(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("spanner-query-gen profile-compare", flag.ContinueOnError)
	fs.SetOutput(flagOutput(args, stdout, stderr))
	baseline := fs.String("baseline", "", "baseline PROFILE capture JSON")
	candidate := fs.String("candidate", "", "candidate PROFILE capture JSON")
	batch := fs.String("batch", "", "JSON manifest of PROFILE capture pairs")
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
	optimizerVersion := fs.String("optimizer-version", "", "with --fixture or --database, optimizer version sent with every PROFILE capture and commit probe; defaults to SPANNER_OPTIMIZER_VERSION, then the runtime default")
	optimizerStatisticsPackage := fs.String("optimizer-statistics-package", "", "with --fixture or --database, optimizer statistics package sent with every PROFILE capture and commit probe; defaults to SPANNER_OPTIMIZER_STATISTICS_PACKAGE, then none; conflicts with a fixture that sets analyze")
	extractionPath := fs.String("extraction-manifest", "", "caller-declared SQL origins and gaps for --capture or --cases (config-relative with --cases)")
	omniTag := fs.String("omni-tag", "", "cold-start Omni tag from the selected registry (omit to use its default)")
	runtimeTargets := fs.String("runtime-targets", "", "with --fixture, runtime target registry file for the cold-started Omni; default uses pins bundled with this binary")
	warmup := fs.Int("warmup", 0, "unreported warmup rounds per --capture pair")
	repeat := fs.Int("repeat", 1, "measured rounds per --capture pair; even rounds run the candidate first")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	// The flag checks below only need whether a fixture was given.
	fixture := ""
	if len(fixtures) != 0 {
		fixture = fixtures[0]
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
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
		var report profileBatchComparison
		var err error
		var optimizer profileOptimizerRequest
		if fixture != "" || strings.TrimSpace(*database) != "" {
			if optimizer, err = resolveProfileOptimizer(*optimizerVersion, os.Getenv); err != nil {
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
		pairOptions := profileSchemaPairOptions{
			FixturePath: fixture, WorkloadPath: *capture, Extraction: extraction, BaselineDDL: *baselineDDL, MutationScenariosPath: *mutationScenarios,
			Schedule: schedule, MeasureCommitStats: *measureCommitStats, CommitStatsPolicy: *commitStatsPolicy,
			Optimizer: optimizer, RuntimeTargets: *runtimeTargets, Config: profileConfigOptions(*configPath, *catalog, *cases),
		}
		seededOptions := profileSeededOptions{
			FixturePath: fixture, WorkloadPath: *capture, Extraction: extraction, Schedule: schedule, Optimizer: optimizer, RuntimeTargets: *runtimeTargets,
		}
		deps := defaultProfileSeededDeps()
		deps.OmniTag = *omniTag
		if len(fixtures) > 1 {
			prepare := prepareSeededFixtureRun(seededOptions, deps)
			if *baselineDDL != "" {
				prepare = prepareSchemaFixtureRun(pairOptions, candidateDDLs, deps)
			}
			matrix, err := captureProfileFixtureMatrix(context.Background(), deps, *runtimeTargets, fixtures, prepare)
			if err != nil {
				return err
			}
			return enc.Encode(matrix)
		}
		switch {
		case *baselineDDL != "":
			pairReport, err := captureSchemaProfileComparisons(context.Background(), pairOptions, candidateDDLs, deps)
			if err != nil {
				return err
			}
			return enc.Encode(pairReport)
		case fixture != "":
			report, err = captureSeededProfiles(context.Background(), seededOptions, deps)
		default:
			report, err = captureAndCompareProfiles(context.Background(), profileDatabaseOptions{
				Database: *database, WorkloadPath: *capture, Extraction: extraction, Schedule: schedule, Optimizer: optimizer, RollbackDML: *rollbackDML, ScanDDLPath: *scanDDL,
			}, defaultProfileDatabaseDeps())
		}
		if err != nil {
			return err
		}
		return enc.Encode(report)
	}
	if *database != "" {
		return errors.New("--database requires --capture")
	}
	if *batch != "" {
		if *baseline != "" || *candidate != "" {
			return errors.New("--batch cannot be combined with --baseline or --candidate")
		}
		report, err := compareProfileBatch(*batch)
		if err != nil {
			return err
		}
		return enc.Encode(report)
	}
	if *baseline == "" || *candidate == "" {
		return fmt.Errorf("--baseline and --candidate are required")
	}
	report, err := compareProfileFiles(*baseline, *candidate)
	if err != nil {
		return err
	}
	return enc.Encode(report)
}

func compareProfileFiles(baseline, candidate string) (profileComparison, error) {
	a, err := loadProfile(baseline)
	if err != nil {
		return profileComparison{}, fmt.Errorf("baseline: %w", err)
	}
	b, err := loadProfile(candidate)
	if err != nil {
		return profileComparison{}, fmt.Errorf("candidate: %w", err)
	}
	return compareProfiles(a, b)
}

// encoding/json accepts duplicate fields. Keep the case-folding rules of
// the capture and manifest envelopes so they cannot hide conflicting inputs.
func profileObjectFields(data []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok != json.Delim('{') {
		return nil, errors.New("expected PROFILE JSON object")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		// encoding/json also folds the long s to ASCII s. ToLower alone
		// misses that alias, allowing a second seed_commits to overwrite
		// the validated value or a commit group to be silently skipped.
		name := strings.ReplaceAll(strings.ToLower(tok.(string)), "\u017f", "s")
		if _, exists := fields[name]; exists {
			return nil, fmt.Errorf("duplicate field or binding %q", name)
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		fields[name] = raw
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("expected one PROFILE JSON document")
	}
	return fields, nil
}

func validateCaptureKeys(data []byte) error {
	fields, err := profileObjectFields(data)
	if err != nil {
		return err
	}
	if raw, ok := fields["bindings"]; ok {
		bindings, err := profileObjectFields(raw)
		if err != nil {
			return err
		}
		for _, binding := range bindings {
			if _, err := profileObjectFields(binding); err != nil {
				return err
			}
		}
	}
	return nil
}

// Statistics are open-ended protobuf Structs. Only scalar metric values
// establish that a measurement exists; nulls and containers carry no total.
func profileMetric(v *structpb.Value) *structpb.Value {
	switch x := v.GetKind().(type) {
	case *structpb.Value_NumberValue:
		return v
	case *structpb.Value_StringValue:
		if strings.TrimSpace(x.StringValue) != "" {
			return v
		}
	}
	return nil
}

func loadProfile(path string) (*loadedProfile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return decodeProfile(data)
}

func decodeProfile(data []byte) (*loadedProfile, error) {
	if err := validateCaptureKeys(data); err != nil {
		return nil, err
	}
	p := new(loadedProfile)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p.capture); err != nil {
		return nil, fmt.Errorf("invalid capture envelope: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("expected one capture document")
	}
	if err := protojson.Unmarshal(p.capture.ResultSet, &p.result); err != nil {
		return nil, errors.New("invalid Spanner ResultSet JSON")
	}
	return validateProfile(p)
}

func validateProfile(p *loadedProfile) (*loadedProfile, error) {
	c := p.capture
	if c.Version != "v1alpha1" || strings.TrimSpace(c.CaseID) == "" || strings.TrimSpace(c.SQL) == "" || c.Mode != "PROFILE" || !c.Complete || c.Bindings == nil {
		return nil, errors.New("expected v1alpha1, case_id, SQL, explicit bindings and a complete PROFILE capture")
	}
	if c.FixtureSHA256 != "" && !isProfileDigest(c.FixtureSHA256) {
		return nil, errors.New("invalid fixture_sha256")
	}
	executed := c.SQL
	if c.ExecutionSQL != "" {
		if strings.TrimSpace(c.ExecutionSQL) == "" {
			return nil, errors.New("empty execution_sql")
		}
		executed = c.ExecutionSQL
	}
	verb, err := profileDMLVerb(executed)
	if err != nil {
		return nil, err
	}
	switch count := p.result.GetStats().GetRowCount().(type) {
	case *spannerpb.ResultSetStats_RowCountExact:
		if verb == "" {
			return nil, errors.New("exact row count on a query capture")
		}
		if count.RowCountExact < 0 {
			return nil, errors.New("negative affected row count")
		}
		p.dml, p.affected = verb, count.RowCountExact
	case *spannerpb.ResultSetStats_RowCountLowerBound:
		return nil, errors.New("lower-bound row count cannot establish equal DML effects")
	default:
		if verb != "" {
			return nil, errors.New("DML capture is missing its exact affected row count")
		}
	}
	rowType := p.result.GetMetadata().GetRowType()
	if p.dml != "" {
		returning, err := profileThenReturn(executed)
		if err != nil {
			return nil, err
		}
		if returning != (len(rowType.GetFields()) != 0) {
			return nil, errors.New("THEN RETURN and the captured result row type disagree")
		}
		p.returning = returning
		if !returning {
			if len(p.result.Rows) != 0 {
				return nil, errors.New("DML without THEN RETURN captured result rows")
			}
			rowType = &spannerpb.StructType{}
		} else if int64(len(p.result.Rows)) != p.affected {
			// Each affected row returns one row.
			return nil, fmt.Errorf("returned rows (%d) disagree with the exact affected row count (%d)", len(p.result.Rows), p.affected)
		}
	} else if rowType == nil || len(rowType.Fields) == 0 {
		return nil, errors.New("missing result row type")
	}
	for _, f := range rowType.Fields {
		if !validProfileType(f.GetType()) {
			return nil, errors.New("incomplete result column type")
		}
	}
	stats := p.result.GetStats()
	nodes := stats.GetQueryPlan().GetPlanNodes()
	if len(nodes) == 0 {
		return nil, errors.New("missing PROFILE query plan")
	}
	queryStats := stats.GetQueryStats().GetFields()
	// PLAN artifacts may carry query text and optimizer metadata alone.
	hasStats := false
	for _, key := range []string{"elapsed_time", "cpu_time", "rows_returned", "rows_scanned"} {
		hasStats = hasStats || profileMetric(queryStats[key]) != nil
	}
	for _, n := range nodes {
		fields := n.GetExecutionStats().GetFields()
		for _, stat := range fields {
			hasStats = hasStats || profileMetric(stat) != nil || profileMetric(stat.GetStructValue().GetFields()["total"]) != nil
		}
		hasStats = hasStats || profileMetric(fields["execution_summary"].GetStructValue().GetFields()["num_executions"]) != nil
	}
	if !hasStats {
		return nil, errors.New("missing PROFILE execution statistics")
	}
	text, hasText := queryStats["query_text"]
	if hasText && text.GetStringValue() != executed {
		return nil, errors.New("captured query_text disagrees with envelope SQL")
	}
	// Only the captured query_text attests what Spanner executed. Without it,
	// a separate execution_sql would be an unverified claim.
	if c.ExecutionSQL != "" && !hasText {
		return nil, errors.New("execution_sql requires the captured query_text")
	}
	if p.returning {
		p.rowsReturned = "absent"
	}
	if count := queryStats["rows_returned"]; count != nil {
		raw := count.GetStringValue()
		if _, ok := count.Kind.(*structpb.Value_NumberValue); ok {
			raw = strconv.FormatFloat(count.GetNumberValue(), 'f', -1, 64)
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		switch {
		case err == nil && n == int64(len(p.result.Rows)):
			if p.returning {
				p.rowsReturned = "consistent"
			}
		// Omni reports 0 for THEN RETURN rows. The rows still agree with
		// the exact affected-row count checked above.
		case err == nil && n == 0 && p.returning:
			p.rowsReturned = "reported_zero"
		default:
			return nil, errors.New("rows_returned disagrees with captured rows")
		}
	}
	for _, row := range p.result.Rows {
		if !validProfileRow(row, rowType) {
			return nil, errors.New("row does not match its declared wire type")
		}
	}
	p.binds = map[string]profileBind{}
	for name, b := range c.Bindings {
		key := strings.ToLower(name)
		if _, dup := p.binds[key]; dup {
			return nil, errors.New("duplicate binding name")
		}
		typ := new(spannerpb.Type)
		v := new(structpb.Value)
		if protojson.Unmarshal(b.Type, typ) != nil || !validProfileType(typ) || protojson.Unmarshal(b.Value, v) != nil || !validProfileValue(v, typ) {
			return nil, fmt.Errorf("invalid typed binding %q", name)
		}
		wire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(v)
		if err != nil {
			return nil, err
		}
		p.binds[key] = profileBind{typ, string(wire)}
	}
	if err := checkProfileSQLBindings(executed, p.binds); err != nil {
		return nil, err
	}
	// The bindings must also be the ones the identifying SQL describes, and
	// both texts must name the same operation (a query or the same DML verb).
	if c.ExecutionSQL != "" {
		if err := checkProfileSQLBindings(c.SQL, p.binds); err != nil {
			return nil, fmt.Errorf("sql and execution_sql: %w", err)
		}
		identity, err := profileDMLVerb(c.SQL)
		if err != nil {
			return nil, err
		}
		if identity != verb {
			return nil, fmt.Errorf("sql and execution_sql are different statements (%s, %s)", profileStatementLabel(identity), profileStatementLabel(verb))
		}
		if verb != "" {
			returning, err := profileThenReturn(c.SQL)
			if err != nil {
				return nil, err
			}
			if returning != p.returning {
				return nil, errors.New("sql and execution_sql disagree on THEN RETURN")
			}
		}
	}
	return p, nil
}

// profileDMLVerb returns INSERT, UPDATE or DELETE when that is the first
// keyword after an optional statement hint, and "" otherwise. It cross-checks
// the ResultSet's row count without parsing the whole statement.
func profileDMLVerb(sql string) (string, error) {
	lex := memefish.Lexer{File: &token.File{Buffer: sql}}
	next := func() error {
		if err := lex.NextToken(); err != nil {
			return errors.New("cannot tokenize capture SQL")
		}
		return nil
	}
	if err := next(); err != nil {
		return "", err
	}
	if lex.Token.Kind == "@" {
		if err := next(); err != nil {
			return "", err
		}
		if lex.Token.Kind != "{" {
			return "", nil
		}
		for depth := 1; depth > 0; {
			if err := next(); err != nil {
				return "", err
			}
			switch lex.Token.Kind {
			case "{":
				depth++
			case "}":
				depth--
			case token.TokenEOF:
				return "", errors.New("unterminated statement hint in capture SQL")
			}
		}
		if err := next(); err != nil {
			return "", err
		}
	}
	for _, keyword := range []string{"INSERT", "UPDATE", "DELETE"} {
		if lex.Token.IsKeywordLike(keyword) {
			return keyword, nil
		}
	}
	return "", nil
}

// profileThenReturn reports whether a DML statement has a THEN RETURN clause.
func profileThenReturn(sql string) (bool, error) {
	stmt, _, err := sqlinspect.ParseWithIntervalOperands("", sql, memefish.ParseStatement)
	if err != nil {
		return false, errors.New("cannot parse capture DML to check THEN RETURN")
	}
	switch s := stmt.(type) {
	case *ast.Insert:
		return s.ThenReturn != nil, nil
	case *ast.Update:
		return s.ThenReturn != nil, nil
	case *ast.Delete:
		return s.ThenReturn != nil, nil
	}
	return false, errors.New("capture DML is not an INSERT, UPDATE or DELETE statement")
}

func profileStatementLabel(verb string) string {
	if verb == "" {
		return "query"
	}
	return verb
}

func isProfileDigest(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}

func checkProfileSQLBindings(sql string, binds map[string]profileBind) error {
	lex := memefish.Lexer{File: &token.File{Buffer: sql}}
	used := map[string]bool{}
	for {
		if err := lex.NextToken(); err != nil {
			return errors.New("cannot tokenize capture SQL")
		}
		if lex.Token.Kind == token.TokenEOF {
			break
		}
		if lex.Token.Kind == token.TokenParam {
			used[strings.ToLower(lex.Token.AsString)] = true
		}
	}
	if len(used) != len(binds) {
		return errors.New("SQL parameters and supplied bindings differ")
	}
	for key := range used {
		if _, ok := binds[key]; !ok {
			return errors.New("SQL parameter has no supplied binding")
		}
	}
	return nil
}

func validProfileType(t *spannerpb.Type) bool {
	if t.GetCode() == spannerpb.TypeCode_TYPE_CODE_UNSPECIFIED {
		return false
	}
	if _, ok := spannerpb.TypeCode_name[int32(t.Code)]; !ok {
		return false
	}
	switch t.Code {
	case spannerpb.TypeCode_ARRAY:
		return validProfileType(t.ArrayElementType)
	case spannerpb.TypeCode_STRUCT:
		if t.StructType == nil {
			return false
		}
		for _, f := range t.StructType.Fields {
			if !validProfileType(f.GetType()) {
				return false
			}
		}
	case spannerpb.TypeCode_PROTO, spannerpb.TypeCode_ENUM:
		return t.ProtoTypeFqn != ""
	}
	return true
}

func validProfileRow(row *structpb.ListValue, t *spannerpb.StructType) bool {
	if row == nil || len(row.Values) != len(t.Fields) {
		return false
	}
	for i, v := range row.Values {
		if !validProfileValue(v, t.Fields[i].Type) {
			return false
		}
	}
	return true
}

func validProfileValue(v *structpb.Value, t *spannerpb.Type) bool {
	switch x := v.GetKind().(type) {
	case *structpb.Value_NullValue:
		return true
	case *structpb.Value_ListValue:
		if t.Code == spannerpb.TypeCode_STRUCT {
			return validProfileRow(x.ListValue, t.StructType)
		}
		if t.Code != spannerpb.TypeCode_ARRAY {
			return false
		}
		for _, item := range x.ListValue.Values {
			if !validProfileValue(item, t.ArrayElementType) {
				return false
			}
		}
		return true
	case *structpb.Value_BoolValue:
		return t.Code == spannerpb.TypeCode_BOOL
	case *structpb.Value_NumberValue:
		return t.Code == spannerpb.TypeCode_FLOAT64 || t.Code == spannerpb.TypeCode_FLOAT32
	case *structpb.Value_StringValue:
		switch t.Code {
		case spannerpb.TypeCode_FLOAT32, spannerpb.TypeCode_FLOAT64:
			return x.StringValue == "NaN" || x.StringValue == "Infinity" || x.StringValue == "-Infinity"
		case spannerpb.TypeCode_BOOL, spannerpb.TypeCode_ARRAY, spannerpb.TypeCode_STRUCT:
			return false
		case spannerpb.TypeCode_ENUM:
			_, err := strconv.ParseInt(x.StringValue, 10, 32)
			return err == nil
		case spannerpb.TypeCode_INT64:
			_, err := strconv.ParseInt(x.StringValue, 10, 64)
			return err == nil
		default:
			return true
		}
	}
	return false
}

// Compare rows after checking the common type. Encoding preserves nested
// positions, NULL and wire spellings. Sorting a copy preserves multiplicity
// without retaining another map keyed by every row of the candidate.
func profileRowKeys(rows []*structpb.ListValue) ([]string, error) {
	keys := make([]string, len(rows))
	for i, row := range rows {
		data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(row)
		if err != nil {
			return nil, err
		}
		keys[i] = string(data)
	}
	return keys, nil
}

func compareProfiles(a, b *loadedProfile) (profileComparison, error) {
	var report profileComparison
	if a.capture.CaseID != b.capture.CaseID {
		return report, errors.New("different case_id")
	}
	if !maps.EqualFunc(a.binds, b.binds, func(x, y profileBind) bool { return proto.Equal(x.typ, y.typ) && x.wire == y.wire }) {
		return report, errors.New("different typed bindings")
	}
	if (a.dml == "") != (b.dml == "") {
		return report, errors.New("mixed read and write profiles")
	}
	if a.dml != b.dml {
		return report, fmt.Errorf("different DML statements (baseline %s, candidate %s)", a.dml, b.dml)
	}
	if a.returning != b.returning {
		return report, errors.New("mixed returning (THEN RETURN) and non-returning DML profiles")
	}
	fixture := "unattested"
	if a.capture.FixtureSHA256 != "" && b.capture.FixtureSHA256 != "" {
		fixture = "different"
		if a.capture.FixtureSHA256 == b.capture.FixtureSHA256 {
			fixture = "same_digest"
		}
	}
	var affected *int64
	if a.dml != "" {
		if a.affected != b.affected {
			return report, fmt.Errorf("different affected row counts (baseline %d, candidate %d)", a.affected, b.affected)
		}
		affected = &a.affected
	}
	if a.dml != "" && !a.returning {
		return profileComparison{
			CaseID: a.capture.CaseID, StatementKind: "dml", Equivalence: "affected_row_count_only",
			AffectedRows: affected, DMLStatement: a.dml, FixtureComparison: fixture, Warnings: []string{profileDMLWarning},
			Baseline: a.metrics(), Candidate: b.metrics(),
		}, nil
	}
	// Column names may differ (for example aliases); types and order may not.
	leftFields, rightFields := a.result.Metadata.RowType.Fields, b.result.Metadata.RowType.Fields
	if len(leftFields) != len(rightFields) {
		return report, errors.New("different result row types")
	}
	namesEqual := true
	for i := range leftFields {
		if !proto.Equal(leftFields[i].GetType(), rightFields[i].GetType()) {
			return report, errors.New("different result row types")
		}
		namesEqual = namesEqual && leftFields[i].GetName() == rightFields[i].GetName()
	}
	left, err := profileRowKeys(a.result.Rows)
	if err != nil {
		return report, err
	}
	right, err := profileRowKeys(b.result.Rows)
	if err != nil {
		return report, err
	}
	ordered := slices.Equal(left, right)
	slices.Sort(left)
	slices.Sort(right)
	if !slices.Equal(left, right) {
		return report, fmt.Errorf("different result row multisets (baseline %d rows, candidate %d rows; duplicate counts included)", len(left), len(right))
	}
	distinct := len(slices.Compact(left))
	multiset := true
	report = profileComparison{
		CaseID: a.capture.CaseID, StatementKind: "query", Equivalence: "result_rows",
		ResultRows: len(a.result.Rows), DistinctRows: distinct,
		ResultMultisetEqual: &multiset, OrderedEqual: &ordered, ColumnNamesEqual: &namesEqual,
		FixtureComparison: fixture, Baseline: a.metrics(), Candidate: b.metrics(),
	}
	if a.returning {
		report.StatementKind, report.Equivalence = "dml", "returned_rows_and_affected_row_count"
		report.AffectedRows, report.DMLStatement = affected, a.dml
		report.Warnings = []string{profileReturningWarning}
		if a.rowsReturned == "reported_zero" || b.rowsReturned == "reported_zero" {
			report.Warnings = append(report.Warnings, profileRowsReturnedWarning)
		}
	}
	return report, nil
}

func (p *loadedProfile) metrics() profileMetrics {
	stats := p.result.Stats.QueryStats.GetFields()
	m := profileMetrics{SQLSHA256: planReportDigest(p.capture.SQL), RowsScanned: profileMetric(stats["rows_scanned"]),
		DeletedRowsScanned: profileMetric(stats["deleted_rows_scanned"]), CPUTime: profileMetric(stats["cpu_time"]), ElapsedTime: profileMetric(stats["elapsed_time"]),
		OptimizerVersion: profileMetric(stats["optimizer_version"]), OptimizerStatisticsPackage: profileMetric(stats["optimizer_statistics_package"]),
		RowsReturnedReceipt: p.rowsReturned, Scans: []profileScanMetrics{}}
	// Cache status is metadata. Accept both wire spellings without
	// treating a boolean as execution evidence in decodeProfile.
	cached := stats["query_plan_cached"]
	if _, ok := cached.GetKind().(*structpb.Value_BoolValue); ok || cached.GetStringValue() == "true" || cached.GetStringValue() == "false" {
		m.QueryPlanCached = cached
	}
	if p.capture.ExecutionSQL != "" {
		m.ExecutionSQLSHA256 = planReportDigest(p.capture.ExecutionSQL)
	}
	access := profileScanAccessByIndex(profileExecutedSQL(p.capture.SQL, p.capture.ExecutionSQL), p.result.GetStats().GetQueryPlan(), p.scanTargets)
	for _, n := range p.result.Stats.QueryPlan.PlanNodes {
		if n.GetKind() != spannerpb.PlanNode_RELATIONAL {
			continue
		}
		values := n.GetExecutionStats().GetFields()
		total := func(k string) *structpb.Value { return profileMetric(values[k].GetStructValue().GetFields()["total"]) }
		if n.GetDisplayName() == "Hash Join" {
			m.HashJoins = append(m.HashJoins, profileHashJoinMetrics{
				Index: n.Index, ExtraBuildPasses: total("HashJoin Extra Build Passes"),
				DiskUsage: total("Disk Usage (KBytes)"), RowsSpooled: total("Rows Spooled"), RowsSpilled: total("Rows Spilled"),
			})
		}
		meta := n.GetMetadata().GetFields()
		if meta["scan_target"].GetStringValue() == "" {
			continue
		}
		m.Scans = append(m.Scans, profileScanMetrics{
			Index: n.Index, Target: meta["scan_target"].GetStringValue(), ScanType: meta["scan_type"].GetStringValue(),
			ScannedRows: total("scanned_rows"), SeekCount: total("Seek Count"), DeletedRows: total("deleted_rows"),
			Executions: profileMetric(values["execution_summary"].GetStructValue().GetFields()["num_executions"]),
			Access:     access[n.Index],
		})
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
