package querycli

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"cloud.google.com/go/spanner"
	spannerapi "cloud.google.com/go/spanner/apiv1"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/internal/sqlinspect"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/apstndb/spanemuboost"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"github.com/googleapis/gax-go/v2"
	"google.golang.org/api/iterator"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

// profileSeedFixture is the --fixture input: the schema and the committed rows
// every seeded capture starts from.
type profileSeedFixture struct {
	Version string   `json:"version"`
	DDL     []string `json:"ddl"`
	// Seed statements run in one read-write transaction after the DDL.
	Seed []string `json:"seed"`
	// SeedCommits is the alternative to Seed. Each nonempty DML group
	// commits before the next group starts.
	SeedCommits [][]string `json:"seed_commits,omitempty"`
	// SeedCheck is an optional read-only query run before and after the
	// workload; its rows must not change.
	SeedCheck *profileSeedCheck `json:"seed_check,omitempty"`
	// Analyze opts in to one ANALYZE on each fixture database created for
	// PROFILE captures. Its captures then request the new
	// analyze_* package by name. Commit and scenario probe databases are not
	// analyzed.
	Analyze bool `json:"analyze,omitempty"`
	// AnalyzeAfterSeedCommit counts committed seed groups before ANALYZE.
	// Zero runs after DDL and before seeding. Omission selects the end.
	AnalyzeAfterSeedCommit *int `json:"analyze_after_seed_commit,omitempty"`
}

type profileSeedCheck struct {
	SQL string `json:"sql"`
	// ExpectedRows, when present, is the row multiset the check must return
	// before the workload, each row a JSON array in the Spanner REST value
	// encoding (for example INT64 as a string).
	ExpectedRows *[]json.RawMessage `json:"expected_rows,omitempty"`
}

// profileFixtureReceipt records the fixture a seeded report ran against.
type profileFixtureReceipt struct {
	// SeedInputSHA256 covers the inline DDL and ordered DML batches.
	// External schemas have their own DDL digests. Matching input hashes
	// alone cannot prove identical rows, e.g. with generated timestamps.
	SeedInputSHA256 string `json:"seed_input_sha256"`
	SHA256          string `json:"sha256"`
	DDLStatements   int    `json:"ddl_statements"`
	SeedStatements  int    `json:"seed_statements"`
	SeedCommitCount int    `json:"seed_commit_count"`
	// Only successful ANALYZE runs report a boundary, including zero.
	AnalyzeAfterSeedCommit *int                     `json:"analyze_after_seed_commit,omitempty"`
	AnalyzeSkipped         string                   `json:"analyze_skipped,omitempty"`
	SeedCheck              *profileSeedCheckReceipt `json:"seed_check"`
	// IndexObservation reports the fixture database's index snapshot used
	// for the scan readings.
	IndexObservation *profileIndexObservation `json:"index_observation,omitempty"`
	// StatisticsPackage is set under fixture analyze: the package the
	// fixture database generated and every capture requested.
	StatisticsPackage string `json:"statistics_package,omitempty"`
}

type profileSeedCheckReceipt struct {
	SQLSHA256 string `json:"sql_sha256"`
	Rows      int    `json:"rows"`
	// RowsSHA256 digests the sorted row multiset in its protobuf encoding.
	RowsSHA256 string `json:"rows_sha256"`
	// ExpectedRowsMatched is set when the fixture supplied expected_rows.
	ExpectedRowsMatched *bool `json:"expected_rows_matched,omitempty"`
	// UnchangedAfterWorkload is true in every report: a changed seed fails
	// the command.
	UnchangedAfterWorkload bool `json:"unchanged_after_workload"`
	// EqualAcrossSchemas is true in every schema-pair report: both databases
	// returned the same rows before the workload, or the command failed.
	EqualAcrossSchemas *bool `json:"equal_across_schemas,omitempty"`
}

type preparedProfileFixture struct {
	preflight profilePreflight
	profileSeedFixture
	digest          string
	seedInputDigest string
	expected        []string
	commits         [][]spanner.Statement
	seedStatements  int
}

// With externalDDL the fixture supplies only the seed. Each caller checks
// it against its own DDL and enforces any runtime-specific requirements.
func readProfileFixture(path string, externalDDL bool) (preparedProfileFixture, error) {
	var out preparedProfileFixture
	data, err := os.ReadFile(path)
	if err != nil {
		return out, err
	}
	fields, err := profilecheck.ObjectFields(data)
	if err != nil {
		return out, fmt.Errorf("invalid PROFILE fixture: %w", err)
	}
	if raw, ok := fields["seed_check"]; ok && string(raw) != "null" {
		if _, err := profilecheck.ObjectFields(raw); err != nil {
			return out, fmt.Errorf("invalid PROFILE fixture seed_check: %w", err)
		}
	}
	if err := decodeProfilePairManifest(data, &out.profileSeedFixture); err != nil {
		return out, fmt.Errorf("invalid PROFILE fixture: %w", err)
	}
	switch {
	case out.Version != "v1alpha1":
		return out, errors.New("PROFILE fixture requires version v1alpha1")
	case externalDDL && len(out.DDL) != 0:
		return out, &profilePreflightError{
			message: "fixture ddl is ambiguous with --ddl. Omit it or leave it empty",
			cause:   errors.New("PROFILE fixture ddl is ambiguous with --baseline-ddl and --candidate-ddl; omit it or leave it empty"),
		}
	case !externalDDL && len(out.DDL) == 0:
		return out, errors.New("PROFILE fixture requires version v1alpha1 and at least one ddl statement")
	}
	for i, ddl := range out.DDL {
		if _, err := memefish.ParseDDL("", ddl); err != nil {
			return out, fmt.Errorf("PROFILE fixture ddl %d: %w (expected only DDL here. If this is seed DML, put it in fixture seed or seed_commits)", i+1, err)
		}
	}
	_, hasSeed := fields["seed"]
	_, hasCommits := fields["seed_commits"]
	if err := out.prepareSeed(hasSeed, hasCommits); err != nil {
		return out, fmt.Errorf("PROFILE fixture %w", err)
	}
	if _, ok := fields["analyze_after_seed_commit"]; ok {
		switch n := out.AnalyzeAfterSeedCommit; {
		case !out.Analyze || !hasCommits:
			return out, errors.New("PROFILE fixture analyze_after_seed_commit requires analyze: true and seed_commits")
		case n == nil || *n < 0 || *n > len(out.commits):
			return out, fmt.Errorf("PROFILE fixture analyze_after_seed_commit must be an integer from 0 to %d", len(out.commits))
		}
	}
	if check := out.SeedCheck; check != nil {
		stmt, _, err := sqlinspect.ParseWithIntervalOperands("", check.SQL, memefish.ParseStatement)
		if err != nil {
			return out, fmt.Errorf("PROFILE fixture seed_check: %w", err)
		}
		if _, ok := stmt.(*ast.QueryStatement); !ok {
			return out, errors.New("PROFILE fixture seed_check must be a query")
		}
		if err := profilecheck.CheckSQLBindings(check.SQL, nil); err != nil {
			return out, fmt.Errorf("PROFILE fixture seed_check: %w", err)
		}
		if check.ExpectedRows != nil {
			rows := make([]*structpb.ListValue, 0, len(*check.ExpectedRows))
			for i, raw := range *check.ExpectedRows {
				row := new(structpb.ListValue)
				if err := protojson.Unmarshal(raw, row); err != nil {
					return out, fmt.Errorf("PROFILE fixture seed_check expected row %d must be a JSON array: %w", i+1, err)
				}
				rows = append(rows, row)
			}
			if out.expected, err = profilecheck.RowKeys(rows); err != nil {
				return out, err
			}
			slices.Sort(out.expected)
		}
	}
	if !externalDDL {
		if out.preflight, err = checkProfileSchema(out.DDL, out.commits); err != nil {
			return out, err
		}
	}
	out.digest = planReportDigest(string(data))
	return out, nil
}

// prepareSeed validates the whole seed before a runtime starts. Keep the
// transaction boundaries for every database, including isolated write probes.
func (f *preparedProfileFixture) prepareSeed(hasSeed, hasCommits bool) error {
	groups := f.SeedCommits
	switch {
	case hasSeed && hasCommits:
		return errors.New("specify only one of seed and seed_commits")
	case hasCommits && len(groups) == 0:
		return errors.New("seed_commits requires at least one nonempty DML group")
	case hasCommits:
		// Use the supplied groups in file order.
	case !hasSeed || f.Seed == nil:
		return errors.New("requires an explicit seed list (it may be empty) or seed_commits")
	case len(f.Seed) != 0:
		groups = [][]string{f.Seed}
	}
	for i, group := range groups {
		if len(group) == 0 {
			return fmt.Errorf("seed_commits group %d is empty", i+1)
		}
		label := "seed"
		if hasCommits {
			label = fmt.Sprintf("seed_commits group %d statement", i+1)
		}
		batch := make([]spanner.Statement, len(group))
		for j, dml := range group {
			if _, _, err := sqlinspect.ParseWithIntervalOperands("", dml, memefish.ParseDML); err != nil {
				return fmt.Errorf("%s %d: %w", label, j+1, err)
			}
			if err := profilecheck.CheckSQLBindings(dml, nil); err != nil {
				return fmt.Errorf("%s %d: %w", label, j+1, err)
			}
			batch[j] = spanner.Statement{SQL: dml}
		}
		f.commits = append(f.commits, batch)
		f.seedStatements += len(batch)
	}
	// Hash the decoded input separately so changing only the statistics
	// boundary or the check query leaves the seed identity intact.
	data, err := json.Marshal(struct {
		DDL    []string   `json:"ddl,omitempty"`
		Groups [][]string `json:"seed_commits,omitempty"`
	}{f.DDL, groups})
	if err != nil {
		return err
	}
	f.seedInputDigest = planReportDigest(string(data))
	return nil
}

// captureSetup records one boundary for all SQL capture databases. A
// mutation-only workload still seeds and checks each schema, but has no
// PROFILE queries that can use an optimizer statistics package.
func (f preparedProfileFixture) captureSetup(hasSQL bool) *profileFixtureReceipt {
	r := &profileFixtureReceipt{
		SHA256: f.digest, SeedInputSHA256: f.seedInputDigest, DDLStatements: len(f.DDL),
		SeedStatements: f.seedStatements, SeedCommitCount: len(f.commits),
	}
	if f.Analyze {
		if !hasSQL {
			r.AnalyzeSkipped = "no_sql_profiles"
		} else {
			n := len(f.commits)
			if f.AnalyzeAfterSeedCommit != nil {
				n = *f.AnalyzeAfterSeedCommit
			}
			r.AnalyzeAfterSeedCommit = &n
		}
	}
	return r
}

// profileSeededDeps lets tests replace the runtime and the fixture database.
type profileSeededDeps struct {
	measurement *profileMeasurement
	trial       *profileFixtureTrial
	OmniTag     string
	Runtime     planReportRuntimeDeps
	Open        func(ctx context.Context, runtime spanemuboost.RuntimeHandle, ddl []string, commits [][]spanner.Statement) (*spanemuboost.Clients, error)
	// ObserveIndexes reads each fixture database's index snapshot for the
	// scan readings; nil keeps the DDL-only scan targets.
	ObserveIndexes profileIndexObserver
	// Analyze runs a fixture's opted-in ANALYZE on a PROFILE database and
	// returns the package to request. It is called only under fixture
	// analyze.
	Analyze func(ctx context.Context, clients *spanemuboost.Clients) (string, error)
}

func defaultProfileSeededDeps() profileSeededDeps {
	deps := profileSeededDeps{Runtime: defaultPlanReportRuntimeDeps(), Open: openProfileFixtureClients, ObserveIndexes: observeSpannerIndexes, Analyze: analyzeProfileFixture}
	// Seeded captures always cold-start the pinned image, even when an
	// attached endpoint is configured.
	deps.Runtime.InspectOmniEndpoint = nil
	deps.Runtime.NewAttachedRuntime = nil
	return deps
}

// openProfileFixtureClients applies the same BatchUpdate transaction as
// spanemuboost.WithSetupDMLs, once per group. A later failure must also drop
// earlier committed data, so the database is owned until all groups succeed.
func openProfileFixtureClients(ctx context.Context, runtime spanemuboost.RuntimeHandle, ddl []string, commits [][]spanner.Statement) (*spanemuboost.Clients, error) {
	clients, err := spanemuboost.OpenClients(ctx, runtime,
		spanemuboost.EnableDatabaseAutoConfigOnly(),
		spanemuboost.WithRandomDatabaseID(),
		spanemuboost.WithSetupDDLs(ddl),
		spanemuboost.ForceSchemaTeardown(),
	)
	if err != nil {
		return nil, err
	}
	if err := applyProfileSeedCommits(ctx, clients.Client, commits, 0); err != nil {
		return nil, errors.Join(err, clients.Close())
	}
	return clients, nil
}

func applyProfileSeedCommits(ctx context.Context, client *spanner.Client, commits [][]spanner.Statement, offset int) error {
	for i, batch := range commits {
		_, err := client.ReadWriteTransaction(ctx, func(ctx context.Context, tx *spanner.ReadWriteTransaction) error {
			_, err := tx.BatchUpdate(ctx, batch)
			return err
		})
		if err != nil {
			return fmt.Errorf("seed commit %d: %w", offset+i+1, err)
		}
	}
	return nil
}

// profileSeededDB is one owned fixture database with the clients for read
// and write captures.
type profileSeededDB struct {
	trial             *profileDatabaseTrial
	clients           *spanemuboost.Clients
	api               *spannerapi.Client
	writer            *profileWriter
	statisticsPackage string
}

// openProfileSeededDB creates a fixture database and its PROFILE clients. On
// error it releases whatever it already created.
func openProfileSeededDB(ctx context.Context, deps profileSeededDeps, runtime spanemuboost.RuntimeHandle, ddl []string, commits [][]spanner.Statement, analyzeAfter *int) (_ *profileSeededDB, err error) {
	// A commit or Mutation API probe goes directly through deps.Open with the
	// full seed. Only a capture database splits its seed around ANALYZE.
	prefix := commits
	if analyzeAfter != nil {
		prefix = commits[:*analyzeAfter]
	}
	trial := deps.trial.database("capture")
	started := time.Now()
	clients, err := deps.Open(ctx, runtime, ddl, prefix)
	trial.opened(started, err)
	if err != nil {
		return nil, fmt.Errorf("create fixture database: %w", err)
	}
	db := &profileSeededDB{clients: clients, trial: trial}
	defer func() {
		if err != nil {
			err = errors.Join(err, db.close())
		}
	}()
	if analyzeAfter != nil {
		if db.statisticsPackage, err = deps.Analyze(ctx, clients); err != nil {
			return nil, err
		}
		if err = applyProfileSeedCommits(ctx, clients.Client, commits[len(prefix):], len(prefix)); err != nil {
			return nil, err
		}
	}
	if db.api, err = spannerapi.NewClient(ctx, clients.ClientOptions()...); err != nil {
		return nil, err
	}
	// Omni accepts only multiplexed sessions.
	session, err := db.api.CreateSession(ctx, &spannerpb.CreateSessionRequest{Database: clients.DatabasePath(), Session: &spannerpb.Session{Multiplexed: true}})
	if err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}
	db.writer = &profileWriter{api: db.api, session: session.GetName()}
	return db, nil
}

// close closes the RPC client and then drops the database. It is safe to
// call more than once.
func (db *profileSeededDB) close() error {
	var errs []error
	if db.api != nil {
		if err := db.api.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close PROFILE RPC client: %w", err))
		}
		db.api = nil
	}
	if db.clients != nil {
		if err := db.trial.close(db.clients); err != nil {
			errs = append(errs, fmt.Errorf("drop fixture database: %w", err))
		}
		db.clients = nil
	}
	return errors.Join(errs...)
}

// startOwnedProfileRuntime applies the guard shared by the seeded modes and
// always cold-starts the pinned Omni runtime. An empty runtimeTargets uses the
// pins bundled with this binary.
func startOwnedProfileRuntime(deps profileSeededDeps, runtimeTargets string) (planReportRuntimeSelection, error) {
	if err := checkNoEmulatorHost(); err != nil {
		return planReportRuntimeSelection{}, err
	}
	return selectPlanReportRuntime(planReportOptions{Backend: "omni", RuntimeTargets: runtimeTargets, OmniTag: deps.OmniTag}, "", deps.Runtime)
}

// profileSeededOptions configures a single-fixture seeded capture.
type profileSeededOptions struct {
	RowPolicy                 *profileRowPolicy
	Phases                    *profilePhasePlan
	Rewrites                  *profileRewrites
	Versions                  optimizerVersions
	IncludeTree               bool
	Extraction                *extractionEvidence
	FixturePath, WorkloadPath string
	Schedule                  *profileSchedule
	Optimizer                 profileOptimizerRequest
	RuntimeTargets            string
}

// checkNoEmulatorHost rejects SPANNER_EMULATOR_HOST: the Spanner client
// libraries redirect to that host when it is set, which could send the
// captures somewhere other than the owned runtime.
func checkNoEmulatorHost() error {
	if host := os.Getenv("SPANNER_EMULATOR_HOST"); host != "" {
		return fmt.Errorf("--fixture cold-starts its own Omni runtime; unset SPANNER_EMULATOR_HOST (%q)", host)
	}
	return nil
}

// verifyProfileSeedAfter reruns the seed check on a fresh bounded context:
// the run context may be cancelled, and a failed rollback may leave locks
// that would block it. Callers clean up whatever it returns.
func verifyProfileSeedAfter(ctx context.Context, client *spanner.Client, fixture preparedProfileFixture, before *profileSeedCheckReceipt) error {
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), profileRollbackTimeout)
	defer cancel()
	after, err := runProfileSeedCheck(checkCtx, client, fixture)
	switch {
	case err != nil:
		return fmt.Errorf("seed check after the workload: %w", err)
	case before != nil && (after.Rows != before.Rows || after.RowsSHA256 != before.RowsSHA256):
		return fmt.Errorf("seed check rows changed during the workload (%d rows, now %d)", before.Rows, after.Rows)
	}
	return nil
}

// preparedSeededProfiles is a single-fixture seeded capture whose local
// inputs have been read and checked.
type preparedSeededProfiles struct {
	options profileSeededOptions
	fixture preparedProfileFixture
	pairs   []preparedProfilePair
}

// prepareSeededProfiles reads and checks the fixture and workload without
// touching a runtime.
func prepareSeededProfiles(opts profileSeededOptions) (preparedSeededProfiles, error) {
	fixture, err := readProfileFixture(opts.FixturePath, false)
	if err != nil {
		return preparedSeededProfiles{}, err
	}
	var pairs []preparedProfilePair
	if opts.Phases != nil && opts.Phases.batch {
		pairs, err = readPhaseBatch(opts.WorkloadPath)
	} else {
		pairs, err = opts.Rewrites.workload(opts.WorkloadPath, true)
	}
	if err != nil {
		return preparedSeededProfiles{}, err
	}
	if err := opts.RowPolicy.apply(pairs); err != nil {
		return preparedSeededProfiles{}, err
	}
	if err := opts.Phases.validate(fixture, pairs); err != nil {
		return preparedSeededProfiles{}, err
	}
	if err := opts.Extraction.checkWorkload(pairs); err != nil {
		return preparedSeededProfiles{}, err
	}
	if opts.Optimizer, err = opts.Optimizer.withFixtureAnalyze(fixture.Analyze); err != nil {
		return preparedSeededProfiles{}, err
	}
	if err := opts.Versions.preflight(pairs, opts.Optimizer); err != nil {
		return preparedSeededProfiles{}, err
	}
	return preparedSeededProfiles{options: opts, fixture: fixture, pairs: pairs}, nil
}

// runSeededProfiles runs a prepared capture on its own fixture database on an
// already selected runtime, and drops the database before it returns.
func runSeededProfiles(ctx context.Context, prepared preparedSeededProfiles, deps profileSeededDeps, selected planReportRuntimeSelection) (report profileBatchComparison, err error) {
	opts, fixture, pairs := prepared.options, prepared.fixture, prepared.pairs
	defer func() {
		if err != nil {
			report = profileBatchComparison{}
		}
	}()
	receipt := fixture.captureSetup(len(pairs) > 0)
	after := receipt.AnalyzeAfterSeedCommit
	if opts.Phases != nil {
		// The phase runner owns every ANALYZE including the initial one.
		after = nil
	}
	db, err := openProfileSeededDB(ctx, deps, selected.Runtime, fixture.DDL, fixture.commits, after)
	if err != nil {
		return report, err
	}
	defer func() { err = errors.Join(err, db.close()) }()
	if opts.Phases != nil {
		return runProfilePhases(ctx, prepared, deps, selected, db)
	}
	statisticsPackage := db.statisticsPackage
	before, err := runProfileSeedCheck(ctx, db.clients.Client, fixture)
	if err != nil {
		return report, fmt.Errorf("seed check before the workload: %w", err)
	}
	observer := newProfileOptimizerObserver(opts.Optimizer)
	db.writer.options = opts.Optimizer.queryOptionsFor(cmp.Or(statisticsPackage, opts.Optimizer.StatisticsPackage))
	scanTargets, indexObservation := profileObservedScanTargets(ctx, deps.ObserveIndexes, db.clients.Client, fixture.DDL)
	target := profileCaptureTarget{
		client: db.clients.Client, writer: db.writer, fixtureDigest: fixture.digest,
		queryOptions: db.writer.options, optimizer: observer,
		scanTargets: scanTargets, statisticsPackage: statisticsPackage,
	}
	report, err = executeSingleProfileTarget(ctx, target, pairs, opts.Schedule, opts.IncludeTree, opts.Versions, opts.Rewrites)
	// The seed is verified after a failed workload too.
	if checkErr := verifyProfileSeedAfter(ctx, db.clients.Client, fixture, before); checkErr != nil {
		err = errors.Join(err, checkErr)
	}
	if err != nil {
		return report, err
	}
	if before != nil {
		before.UnchangedAfterWorkload = true
	}
	identity := selected.Identity
	report.Extraction = opts.Extraction
	report.Runtime = &identity
	if opts.Versions == nil {
		report.Optimizer = observer.receipt(false)
	}
	receipt.SeedCheck = before
	receipt.IndexObservation = indexObservation
	receipt.StatisticsPackage = statisticsPackage
	report.Fixture = receipt
	return report, nil
}

// profileDDLScanTargets lists the tables and indexes the DDL declares. DDL
// the analyzer catalog cannot model yields no targets; the scan readings then
// omit the facts that need declared keys instead of failing the capture.
func profileDDLScanTargets(ddl []string) []plancontract.ScanTarget {
	catalog, err := spanalyzer.BuildSchemaCatalog("profile", strings.Join(ddl, ";\n"))
	if err != nil {
		return nil
	}
	return catalogScanTargets(catalog)
}

// runProfileSeedCheck returns nil without a seed_check.
func runProfileSeedCheck(ctx context.Context, client *spanner.Client, fixture preparedProfileFixture) (*profileSeedCheckReceipt, error) {
	if fixture.SeedCheck == nil {
		return nil, nil
	}
	iter := client.Single().Query(ctx, spanner.Statement{SQL: fixture.SeedCheck.SQL})
	defer iter.Stop()
	var rows []*structpb.ListValue
	for {
		row, err := iter.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, err
		}
		values := make([]*structpb.Value, row.Size())
		for i := range values {
			values[i] = row.ColumnValue(i)
		}
		rows = append(rows, &structpb.ListValue{Values: values})
	}
	keys, err := profilecheck.RowKeys(rows)
	if err != nil {
		return nil, err
	}
	slices.Sort(keys)
	h := sha256.New()
	for _, key := range keys {
		_ = binary.Write(h, binary.BigEndian, uint64(len(key))) // hash.Hash writes never fail
		h.Write([]byte(key))
	}
	receipt := &profileSeedCheckReceipt{SQLSHA256: planReportDigest(fixture.SeedCheck.SQL), Rows: len(keys), RowsSHA256: hex.EncodeToString(h.Sum(nil))}
	if fixture.SeedCheck.ExpectedRows != nil {
		matched := slices.Equal(keys, fixture.expected)
		if !matched {
			return nil, fmt.Errorf("seed_check returned %d rows that differ from expected_rows (%d rows)", len(keys), len(fixture.expected))
		}
		receipt.ExpectedRowsMatched = &matched
	}
	return receipt, nil
}

// profileWriteAPI is the subset of the Spanner apiv1 client used for DML
// PROFILE captures.
type profileWriteAPI interface {
	BeginTransaction(context.Context, *spannerpb.BeginTransactionRequest, ...gax.CallOption) (*spannerpb.Transaction, error)
	ExecuteSql(context.Context, *spannerpb.ExecuteSqlRequest, ...gax.CallOption) (*spannerpb.ResultSet, error)
	Rollback(context.Context, *spannerpb.RollbackRequest, ...gax.CallOption) error
}

type profileWriter struct {
	api     profileWriteAPI
	session string
	// options, when set, is sent with every ExecuteSql request.
	options *spannerpb.ExecuteSqlRequest_QueryOptions
}

// profileRollbackTimeout bounds a rollback and the after-workload seed
// check, which run on fresh contexts so that they also run after the
// capture context is cancelled.
const profileRollbackTimeout = 30 * time.Second

// capture runs one DML side in its own read-write transaction and rolls it
// back, so every side starts from the committed seed. The unary ExecuteSql
// call returns the whole result in one response, so a returning DML whose
// rows exceed the runtime's response size limit fails with that error.
func (w *profileWriter) capture(ctx context.Context, pair preparedProfilePair, sql, execution, fixtureDigest string) (_ *loadedProfile, err error) {
	tx, err := w.api.BeginTransaction(ctx, &spannerpb.BeginTransactionRequest{Session: w.session, Options: &spannerpb.TransactionOptions{
		Mode: &spannerpb.TransactionOptions_ReadWrite_{ReadWrite: &spannerpb.TransactionOptions_ReadWrite{}}}})
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), profileRollbackTimeout)
		defer cancel()
		if rollbackErr := w.api.Rollback(rollbackCtx, &spannerpb.RollbackRequest{Session: w.session, TransactionId: tx.GetId()}); rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("rollback: %w", rollbackErr))
		}
	}()
	executed := sql
	if execution != "" {
		executed = execution
	}
	req := &spannerpb.ExecuteSqlRequest{
		Session: w.session, Sql: executed, QueryMode: spannerpb.ExecuteSqlRequest_PROFILE, Seqno: 1,
		Transaction:  &spannerpb.TransactionSelector{Selector: &spannerpb.TransactionSelector_Id{Id: tx.GetId()}},
		Params:       &structpb.Struct{Fields: pair.values},
		ParamTypes:   pair.types,
		QueryOptions: w.options,
	}
	started := time.Now()
	result, err := w.api.ExecuteSql(ctx, req)
	drain := clientDuration(time.Since(started))
	if err != nil {
		return nil, err
	}
	p, err := loaded(profilecheck.Validate(&profilecheck.Decoded{
		Capture: profilecheck.Capture{
			Version: "v1alpha1", CaseID: pair.CaseID, SQL: sql, ExecutionSQL: execution, Mode: "PROFILE",
			Complete: true, FixtureSHA256: fixtureDigest, Bindings: pair.Bindings,
		},
		Result: spannerpb.ResultSet{
			Metadata: &spannerpb.ResultSetMetadata{RowType: result.GetMetadata().GetRowType()},
			Rows:     result.GetRows(),
			Stats:    result.GetStats(),
		},
	}))
	if err == nil {
		p.clientDrain = drain
	}
	return p, err
}

func profileFixtureFlagError(fixture, database, capture string) error {
	switch {
	case fixture != "" && capture == "":
		return errors.New("--fixture requires --capture")
	case fixture != "" && strings.TrimSpace(database) != "":
		return errors.New("--fixture and --database are mutually exclusive")
	}
	return nil
}
