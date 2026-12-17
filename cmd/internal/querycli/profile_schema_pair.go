package querycli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"cloud.google.com/go/spanner"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/apstndb/spanemuboost"
	"github.com/cloudspannerecosystem/memefish"
	"google.golang.org/api/iterator"
)

// profileSchemaPairMode labels reports from --baseline-ddl/--candidate-ddl.
const profileSchemaPairMode = "schema_pair"

// profileSchemaReceipt identifies one side's schema in a schema-pair report.
type profileSchemaReceipt struct {
	DDLSHA256     string `json:"ddl_sha256"`
	DDLStatements int    `json:"ddl_statements"`
	// FixtureSHA256 identifies this side's effective fixture, the shared seed
	// fixture combined with this DDL; it is the fixture_sha256 recorded on this
	// side's captures, so comparisons report fixture_comparison "different".
	FixtureSHA256 string `json:"fixture_sha256"`
	// IndexObservation reports this side's index snapshot used for the
	// scan readings; each side observes only its own database.
	IndexObservation *profileIndexObservation `json:"index_observation,omitempty"`
	// StatisticsPackage is set under fixture analyze: the package this
	// side's PROFILE database generated and every capture of this side
	// requested. A reused matrix baseline keeps its source's package.
	StatisticsPackage string `json:"statistics_package,omitempty"`
}

type profileSchemaPairReceipt struct {
	Baseline  profileSchemaReceipt `json:"baseline"`
	Candidate profileSchemaReceipt `json:"candidate"`
}

// profileCommitStats reports one committed execution of a DML case per
// schema, each in a freshly seeded database. MutationCount is the
// transaction's CommitStats.mutation_count: base-table and secondary-index
// mutation units together, not time or bytes. It is null when the commit
// returned no CommitStats, and then the difference is null too.
type profileCommitStats struct {
	ExecutedSQLSHA256      string             `json:"executed_sql_sha256"`
	AffectedRows           int64              `json:"affected_rows"`
	Baseline               profileCommitProbe `json:"baseline"`
	Candidate              profileCommitProbe `json:"candidate"`
	CandidateMinusBaseline *int64             `json:"candidate_minus_baseline"`
}

type profileCommitProbe struct {
	MutationCount *int64 `json:"mutation_count"`
}

type profileSchemaPairOptions struct {
	Extraction                *extractionEvidence
	FixturePath, WorkloadPath string
	BaselineDDL, CandidateDDL string
	Schedule                  *profileSchedule
	MeasureCommitStats        bool
	// CommitStatsPolicy is profileCommitStatsStrict (the default when empty)
	// or profileCommitStatsEligible.
	CommitStatsPolicy string
	Optimizer         profileOptimizerRequest
	RuntimeTargets    string
	// Config, when set, replaces WorkloadPath with registered targets and
	// explicit case values.
	Config *profileConfigInput
	// MutationScenariosPath, when set, adds typed Mutation API scenarios.
	// WorkloadPath may then be empty, which runs no PROFILE pairs.
	MutationScenariosPath string
}

// Commit-stats policies. strict requires every INSERT, UPDATE or DELETE pair to
// execute the same DML on both sides. eligible probes only those pairs and
// reports the others with a null commit_stats and a skip reason; their
// rolled-back PROFILE captures still run.
const (
	profileCommitStatsStrict   = "strict"
	profileCommitStatsEligible = "eligible"
)

// profileCommitStatsSkipExecutedDMLDiffers marks a DML pair whose sides
// execute different statements, so one commit per schema would not measure
// the same write.
const profileCommitStatsSkipExecutedDMLDiffers = "executed_dml_differs"

type profileSchemaDDL struct {
	statements []string
	digest     string
}

// readProfileSchemaDDL reads a DDL file the way plan-compare does: relative
// paths resolve against the working directory.
func readProfileSchemaDDL(flag, path string) (profileSchemaDDL, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return profileSchemaDDL{}, fmt.Errorf("%s: %w", flag, err)
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return profileSchemaDDL{}, fmt.Errorf("%s: %w", flag, err)
	}
	ddls, err := memefish.ParseDDLs(abs, string(data))
	if err != nil {
		return profileSchemaDDL{}, fmt.Errorf("%s: %w", flag, err)
	}
	if len(ddls) == 0 {
		return profileSchemaDDL{}, fmt.Errorf("%s: no DDL statements", flag)
	}
	out := profileSchemaDDL{digest: planReportDigest(string(data))}
	for _, ddl := range ddls {
		out.statements = append(out.statements, ddl.SQL())
	}
	return out, nil
}

// profileExecutedSQL is the text a side sends to Spanner.
func profileExecutedSQL(sql, execution string) string {
	if execution != "" {
		return execution
	}
	return sql
}

type preparedProfileSchemaPair struct {
	options       profileSchemaPairOptions
	fixture       preparedProfileFixture
	ddls          [2]profileSchemaDDL
	pairs         []preparedProfilePair
	configReceipt *profileConfigReceipt
	skips         []string
	eligible      int
	scenarios     []preparedProfileMutationScenario
}

// prepareProfileSchemaPair validates local inputs before opening a runtime.
func prepareProfileSchemaPair(opts profileSchemaPairOptions) (preparedProfileSchemaPair, error) {
	if err := checkNoEmulatorHost(); err != nil {
		return preparedProfileSchemaPair{}, err
	}
	fixture, err := readProfileFixture(opts.FixturePath, true)
	if err != nil {
		return preparedProfileSchemaPair{}, err
	}
	var ddls [2]profileSchemaDDL
	for side, input := range []struct{ flag, path string }{{"--baseline-ddl", opts.BaselineDDL}, {"--candidate-ddl", opts.CandidateDDL}} {
		if ddls[side], err = readProfileSchemaDDL(input.flag, input.path); err != nil {
			return preparedProfileSchemaPair{}, err
		}
	}
	var pairs []preparedProfilePair
	var configReceipt *profileConfigReceipt
	if opts.Config != nil {
		input := *opts.Config
		input.Extraction = opts.Extraction
		if pairs, configReceipt, err = profileConfigPairs(input, opts.BaselineDDL, opts.CandidateDDL); err != nil {
			return preparedProfileSchemaPair{}, err
		}
	} else if opts.WorkloadPath != "" {
		data, err := os.ReadFile(opts.WorkloadPath)
		if err != nil {
			return preparedProfileSchemaPair{}, err
		}
		if pairs, err = readProfileWorkload(data, true); err != nil {
			return preparedProfileSchemaPair{}, err
		}
	}
	if opts.Config == nil {
		if err := opts.Extraction.checkWorkload(pairs); err != nil {
			return preparedProfileSchemaPair{}, err
		}
	}
	if len(pairs) == 0 && opts.MutationScenariosPath == "" {
		return preparedProfileSchemaPair{}, errors.New("schema-pair capture requires --capture, --cases or --mutation-scenarios")
	}
	if opts.Optimizer, err = opts.Optimizer.withFixtureAnalyze(fixture.Analyze); err != nil {
		return preparedProfileSchemaPair{}, err
	}
	if err := opts.Optimizer.checkHints(pairs); err != nil {
		return preparedProfileSchemaPair{}, err
	}
	var scenarios []preparedProfileMutationScenario
	if opts.MutationScenariosPath != "" {
		workload, err := readProfileMutationWorkload(opts.MutationScenariosPath)
		if err != nil {
			return preparedProfileSchemaPair{}, err
		}
		if scenarios, err = prepareProfileMutationScenarios(workload, ddls); err != nil {
			return preparedProfileSchemaPair{}, err
		}
	}
	// skips holds the commit-stats skip reason of each pair the eligible
	// policy does not probe.
	skips := make([]string, len(pairs))
	eligible := 0
	if opts.MeasureCommitStats {
		writes := 0
		for i, pair := range pairs {
			if pair.dml == "" {
				continue
			}
			writes++
			if profileExecutedSQL(pair.Baseline, pair.BaselineExecution) != profileExecutedSQL(pair.Candidate, pair.CandidateExecution) {
				if opts.CommitStatsPolicy != profileCommitStatsEligible {
					return preparedProfileSchemaPair{}, fmt.Errorf("PROFILE workload pair %d: --measure-commit-stats requires the same executed DML on both sides; "+
						"use --commit-stats-policy=eligible to skip such pairs", i+1)
				}
				skips[i] = profileCommitStatsSkipExecutedDMLDiffers
				continue
			}
			eligible++
		}
		// A read-only workload has nothing to measure under either policy.
		// Under eligible, a workload whose DML pairs all differ still runs:
		// every DML comparison reports a null commit_stats and its reason.
		if writes == 0 {
			return preparedProfileSchemaPair{}, errors.New("--measure-commit-stats requires at least one INSERT, UPDATE or DELETE pair")
		}
	}
	return preparedProfileSchemaPair{options: opts, fixture: fixture, ddls: ddls, pairs: pairs,
		configReceipt: configReceipt, skips: skips, eligible: eligible, scenarios: scenarios}, nil
}

// captureSchemaPairProfiles compares two freshly seeded schemas.
func captureSchemaPairProfiles(ctx context.Context, opts profileSchemaPairOptions, deps profileSeededDeps) (profileBatchComparison, error) {
	pair, err := prepareProfileSchemaPair(opts)
	if err != nil {
		return profileBatchComparison{}, err
	}
	return executeProfileSchemaPair(ctx, pair, deps)
}

func executeProfileSchemaPair(ctx context.Context, prepared preparedProfileSchemaPair, deps profileSeededDeps) (report profileBatchComparison, err error) {
	selected, err := startOwnedProfileRuntime(deps, prepared.options.RuntimeTargets)
	if err != nil {
		return report, err
	}
	defer func() {
		if closeErr := closePlanReportRuntime(selected.Runtime); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close Omni runtime: %w", closeErr))
		}
		if err != nil {
			report = profileBatchComparison{}
		}
	}()
	return runProfileSchemaPair(ctx, prepared, deps, selected, nil, nil)
}

// runProfileSchemaPair compares two freshly seeded schemas on an already
// selected runtime. A nil shared baseline runs the pair on its own. With
// shared, a recording run keeps its baseline captures, seed check and probe
// counts; a replaying run opens only the candidate database and compares it
// with those. work, when set, counts what the run executed.
func runProfileSchemaPair(ctx context.Context, prepared preparedProfileSchemaPair, deps profileSeededDeps, selected planReportRuntimeSelection, shared *profileSharedBaseline, work *profileMatrixWork) (report profileBatchComparison, err error) {
	opts, fixture, ddls, pairs := prepared.options, prepared.fixture, prepared.ddls, prepared.pairs
	configReceipt, skips, eligible := prepared.configReceipt, prepared.skips, prepared.eligible
	if work == nil {
		work = &profileMatrixWork{}
	}
	replay := shared != nil && shared.recording.replaying
	setup := fixture.captureSetup(len(pairs) > 0)
	var receipts profileSchemaPairReceipt
	sideReceipts := [2]*profileSchemaReceipt{&receipts.Baseline, &receipts.Candidate}
	for side, ddl := range ddls {
		*sideReceipts[side] = profileSchemaReceipt{
			DDLSHA256: ddl.digest, DDLStatements: len(ddl.statements),
			FixtureSHA256: planReportDigest(fixture.digest + "\x00" + ddl.digest),
		}
	}
	defer func() {
		if err != nil {
			report = profileBatchComparison{}
		}
	}()
	var dbs [2]*profileSeededDB
	defer func() {
		for _, db := range dbs {
			if db != nil {
				err = errors.Join(err, db.close())
			}
		}
	}()
	names := [2]string{"baseline", "candidate"}
	var seeds [2]*profileSeedCheckReceipt
	for side := range dbs {
		if side == 0 && replay {
			// The replayed baseline ran on a database that was seeded,
			// checked and dropped by the recording candidate.
			seeds[0] = shared.seed
			sideReceipts[0].StatisticsPackage = shared.statisticsPackage
			continue
		}
		if dbs[side], err = openProfileSeededDB(ctx, deps, selected.Runtime, ddls[side].statements, fixture.commits, setup.AnalyzeAfterSeedCommit); err != nil {
			return report, fmt.Errorf("%s: %w", names[side], err)
		}
		work.addDatabase(side)
		sideReceipts[side].StatisticsPackage = dbs[side].statisticsPackage
		if seeds[side], err = runProfileSeedCheck(ctx, dbs[side].clients.Client, fixture); err != nil {
			return report, fmt.Errorf("%s seed check before the workload: %w", names[side], err)
		}
	}
	if seeds[0].Rows != seeds[1].Rows || seeds[0].RowsSHA256 != seeds[1].RowsSHA256 {
		return report, fmt.Errorf("seed check differs across schemas (baseline %d rows %s, candidate %d rows %s)",
			seeds[0].Rows, seeds[0].RowsSHA256, seeds[1].Rows, seeds[1].RowsSHA256)
	}
	observer := newProfileOptimizerObserver(opts.Optimizer)
	var targets [2]profileCaptureTarget
	for side, db := range dbs {
		statisticsPackage := sideReceipts[side].StatisticsPackage
		if db == nil {
			targets[side] = profileCaptureTarget{optimizer: observer, baseline: shared.recording, statisticsPackage: statisticsPackage}
			sideReceipts[side].IndexObservation = shared.indexObservation
			continue
		}
		db.writer.options = opts.Optimizer.queryOptionsFor(cmp.Or(statisticsPackage, opts.Optimizer.StatisticsPackage))
		var scanTargets []plancontract.ScanTarget
		scanTargets, sideReceipts[side].IndexObservation = profileObservedScanTargets(ctx, deps.ObserveIndexes, db.clients.Client, ddls[side].statements)
		targets[side] = profileCaptureTarget{
			client: db.clients.Client, writer: db.writer, fixtureDigest: sideReceipts[side].FixtureSHA256,
			queryOptions: db.writer.options, optimizer: observer,
			scanTargets: scanTargets, statisticsPackage: statisticsPackage,
		}
		if side == 0 && shared != nil {
			targets[side].baseline = shared.recording
		}
	}
	report, err = executeProfileWorkload(ctx, targets, pairs, opts.Schedule)
	work.addProfiles(replay, pairs, opts.Schedule)
	// Both seeds are verified after a failed workload too.
	for side, db := range dbs {
		if db == nil {
			continue
		}
		if checkErr := verifyProfileSeedAfter(ctx, db.clients.Client, fixture, seeds[side]); checkErr != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", names[side], checkErr))
		}
	}
	if err != nil {
		return report, err
	}
	if shared != nil && !replay {
		shared.seed, shared.indexObservation = seeds[0], sideReceipts[0].IndexObservation
		shared.statisticsPackage = sideReceipts[0].StatisticsPackage
	}
	// Release the PROFILE databases before the commit probes create more.
	for side, db := range dbs {
		if db == nil {
			continue
		}
		closeErr := db.close()
		dbs[side] = nil
		if closeErr != nil {
			return report, fmt.Errorf("%s: %w", names[side], closeErr)
		}
	}
	if opts.MeasureCommitStats {
		for i, pair := range pairs {
			if pair.dml == "" {
				continue
			}
			comparison := &report.Comparisons[i]
			if skips[i] != "" {
				comparison.CommitStatsSkipReason = skips[i]
				continue
			}
			executed := profileExecutedSQL(pair.Baseline, pair.BaselineExecution)
			stats := &profileCommitStats{ExecutedSQLSHA256: planReportDigest(executed), AffectedRows: *comparison.AffectedRows}
			probes := [2]*profileCommitProbe{&stats.Baseline, &stats.Candidate}
			for side := range probes {
				key := profileCommitProbeKey(i, executed, pair)
				if side == 0 && shared != nil {
					if count, ok := shared.commitCounts[key]; ok {
						probes[side].MutationCount = count
						continue
					}
				}
				count, err := runProfileCommitProbe(ctx, deps, selected.Runtime, ddls[side].statements, fixture, pair, executed, stats.AffectedRows, seeds[0], opts.Optimizer)
				if err != nil {
					return report, fmt.Errorf("PROFILE workload pair %d commit probe on %s: %w", i+1, names[side], err)
				}
				work.addCommitProbe(side)
				probes[side].MutationCount = count
				if side == 0 && shared != nil {
					shared.commitCounts[key] = count
				}
			}
			stats.CandidateMinusBaseline = profileCommitDelta(stats.Baseline.MutationCount, stats.Candidate.MutationCount)
			comparison.CommitStats = stats
		}
	}
	for n, scenario := range prepared.scenarios {
		result := profileMutationScenarioResult{CaseID: scenario.caseID, Mutations: scenario.count, TypedMutationsSHA256: scenario.digest}
		probes := [2]*profileCommitProbe{&result.Baseline, &result.Candidate}
		for side := range probes {
			// Every candidate reads the same scenarios file against the same
			// baseline DDL, so position, case and typed signature identify
			// the baseline commit.
			key := fmt.Sprintf("%d\x00%s\x00%s", n, scenario.caseID, scenario.digest)
			if side == 0 && shared != nil {
				if count, ok := shared.scenarioCounts[key]; ok {
					probes[side].MutationCount = count
					continue
				}
			}
			count, err := runProfileMutationScenario(ctx, deps, selected.Runtime, ddls[side].statements, fixture, seeds[0], scenario.mutations[side])
			if err != nil {
				return report, fmt.Errorf("mutation scenario %s on %s: %w", scenario.caseID, names[side], err)
			}
			work.addScenarioProbe(side)
			probes[side].MutationCount = count
			if side == 0 && shared != nil {
				shared.scenarioCounts[key] = count
			}
		}
		result.CandidateMinusBaseline = profileCommitDelta(result.Baseline.MutationCount, result.Candidate.MutationCount)
		report.MutationScenarios = append(report.MutationScenarios, result)
	}
	seed := *seeds[0]
	equal := true
	seed.EqualAcrossSchemas = &equal
	seed.UnchangedAfterWorkload = true
	identity := selected.Identity
	report.Mode = profileSchemaPairMode
	report.Runtime = &identity
	report.Optimizer = observer.schemaReceipt(eligible > 0)
	report.Config = configReceipt
	report.Extraction = opts.Extraction
	report.Schemas = &receipts
	setup.SeedCheck = &seed
	report.Fixture = setup
	return report, nil
}

// runProfileCommitProbe commits sql once in a fresh database seeded like the
// PROFILE databases and returns its CommitStats.mutation_count, or nil when
// the commit returned none. The DML must affect the same rows count PROFILE
// observed; otherwise the transaction is rolled back and the probe fails. The
// DML is sent with the same requested optimizer version as the captures.
func runProfileCommitProbe(ctx context.Context, deps profileSeededDeps, runtime spanemuboost.RuntimeHandle, ddl []string, fixture preparedProfileFixture, pair preparedProfilePair, sql string, affected int64, seed *profileSeedCheckReceipt, optimizer profileOptimizerRequest) (_ *int64, err error) {
	returning, err := profilecheck.ThenReturn(sql)
	if err != nil {
		return nil, err
	}
	clients, err := deps.Open(ctx, runtime, ddl, fixture.commits)
	if err != nil {
		return nil, fmt.Errorf("create probe database: %w", err)
	}
	defer func() {
		if closeErr := clients.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("drop probe database: %w", closeErr))
		}
	}()
	got, err := runProfileSeedCheck(ctx, clients.Client, fixture)
	if err != nil {
		return nil, fmt.Errorf("probe seed check: %w", err)
	}
	if got.Rows != seed.Rows || got.RowsSHA256 != seed.RowsSHA256 {
		return nil, fmt.Errorf("probe seed check differs from the PROFILE seed (%d rows, PROFILE %d)", got.Rows, seed.Rows)
	}
	response, err := clients.Client.ReadWriteTransactionWithOptions(ctx, func(ctx context.Context, txn *spanner.ReadWriteTransaction) error {
		stmt := spanner.Statement{SQL: sql, Params: pair.params}
		options := spanner.QueryOptions{Options: optimizer.queryOptions()}
		var count int64
		if returning {
			iter := txn.QueryWithOptions(ctx, stmt, options)
			defer iter.Stop()
			for {
				_, err := iter.Next()
				if errors.Is(err, iterator.Done) {
					break
				}
				if err != nil {
					return err
				}
			}
			count = iter.RowCount
		} else {
			var err error
			if count, err = txn.UpdateWithOptions(ctx, stmt, options); err != nil {
				return err
			}
		}
		if count != affected {
			return fmt.Errorf("commit probe affected %d rows, but PROFILE affected %d", count, affected)
		}
		return nil
	}, spanner.TransactionOptions{CommitOptions: spanner.CommitOptions{ReturnCommitStats: true}})
	if err != nil {
		return nil, err
	}
	if response.CommitStats == nil {
		return nil, nil
	}
	count := response.CommitStats.GetMutationCount()
	return &count, nil
}

// profileSchemaPairFlagError runs after profileFixtureFlagError, so a set
// --fixture already implies --capture. An empty commitStatsPolicy means the
// flag was not given.
func profileSchemaPairFlagError(fixture, baselineDDL string, hasCandidateDDL, measureCommitStats bool, commitStatsPolicy string) error {
	pair := baselineDDL != "" || hasCandidateDDL
	switch {
	case pair && (baselineDDL == "" || !hasCandidateDDL):
		return errors.New("--baseline-ddl and --candidate-ddl are required together")
	case pair && fixture == "":
		return errors.New("--baseline-ddl and --candidate-ddl require --capture and --fixture")
	case measureCommitStats && !pair:
		return errors.New("--measure-commit-stats requires --baseline-ddl and --candidate-ddl")
	case commitStatsPolicy != "" && commitStatsPolicy != profileCommitStatsStrict && commitStatsPolicy != profileCommitStatsEligible:
		return fmt.Errorf("unsupported --commit-stats-policy %q; use strict or eligible", commitStatsPolicy)
	case commitStatsPolicy != "" && !measureCommitStats:
		return errors.New("--commit-stats-policy requires --measure-commit-stats")
	}
	return nil
}

// profileCommitDelta is nil unless both counts are available: a missing
// CommitStats is unknown, not zero.
func profileCommitDelta(baseline, candidate *int64) *int64 {
	if baseline == nil || candidate == nil {
		return nil
	}
	delta := *candidate - *baseline
	return &delta
}
