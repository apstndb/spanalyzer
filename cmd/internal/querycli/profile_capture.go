package querycli

import (
	"context"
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
	"github.com/apstndb/spanalyzer/cmd/internal/pipequery"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/internal/sqlinspect"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

type profileWorkload struct {
	Version string                `json:"version"`
	Pairs   []profileWorkloadPair `json:"pairs"`
}

type profileWorkloadPair struct {
	CaseID    string `json:"case_id"`
	Baseline  string `json:"baseline_sql"`
	Candidate string `json:"candidate_sql"`
	// The optional execution texts are sent to Spanner in place of the
	// identifying SQL, for example with added hints. Spanner's query_text
	// must attest each one.
	BaselineExecution  string          `json:"baseline_execution_sql,omitempty"`
	CandidateExecution string          `json:"candidate_execution_sql,omitempty"`
	Bindings           profileBindings `json:"bindings"`
}

// profileSchedule repeats each pair's capture. Warmup rounds are compared
// but not reported. Measured round k runs the baseline first when k is odd
// and the candidate first when k is even.
type profileSchedule struct {
	Warmup int    `json:"warmup"`
	Repeat int    `json:"repeat"`
	Order  string `json:"order"`
}

const profileAlternatingOrder = "alternating_baseline_first"

// profileSample is one measured round of a pair, in execution order.
// OrderedEqual is omitted for DML without THEN RETURN, which returns no rows.
type profileSample struct {
	Round int `json:"round"`
	// First is the side that ran first in an interleaved round. It is empty
	// when the baseline was replayed from an earlier candidate, because then
	// only the candidate ran and the round has no order.
	First        string         `json:"first,omitempty"`
	OrderedEqual *bool          `json:"ordered_equal,omitempty"`
	Baseline     profileMetrics `json:"baseline"`
	Candidate    profileMetrics `json:"candidate"`
}

type boundParameters struct {
	params map[string]any
	// values and types hold the same bindings for the low-level write path.
	values map[string]*structpb.Value
	types  map[string]*spannerpb.Type
}

type preparedProfilePair struct {
	variant   string
	rowPolicy *profileRowPolicy
	profileWorkloadPair
	boundParameters
	// dml is INSERT, UPDATE or DELETE for a write pair and empty for a read
	// pair.
	dml string
}

// profileDatabaseOptions configures --capture --database.
type profileDatabaseOptions struct {
	RowPolicy              *profileRowPolicy
	Rewrites               *profileRewrites
	Versions               optimizerVersions
	IncludeTree            bool
	Extraction             *extractionEvidence
	Database, WorkloadPath string
	Schedule               *profileSchedule
	Optimizer              profileOptimizerRequest
	// RollbackDML admits INSERT, UPDATE and DELETE pairs; every write side
	// runs in its own transaction that is rolled back.
	RollbackDML bool
	// ScanDDLPath, when set, is a local DDL file describing the database. It
	// supplies declared keys for the scan readings only; nothing checks that
	// it matches the attached database, and no DDL is read from Spanner.
	ScanDDLPath string
}

// profileDatabaseDeps lets tests replace the clients of an attached database.
// NewWriter returns the rolled-back DML writer and its cleanup.
type profileDatabaseDeps struct {
	NewClient func(ctx context.Context, database string) (*spanner.Client, error)
	NewWriter func(ctx context.Context, database string) (*profileWriter, func() error, error)
	// ObserveIndexes reads the attached database's index snapshot when
	// --scan-ddl is set; nil keeps the --scan-ddl targets unrefined.
	ObserveIndexes profileIndexObserver
}

func defaultProfileDatabaseDeps() profileDatabaseDeps {
	return profileDatabaseDeps{
		NewClient: func(ctx context.Context, database string) (*spanner.Client, error) {
			return spanner.NewClient(ctx, database)
		},
		NewWriter:      newProfileDatabaseWriter,
		ObserveIndexes: observeSpannerIndexes,
	}
}

// newProfileDatabaseWriter opens the low-level client for rolled-back DML
// PROFILE captures. Unlike spanner.NewClient, the generated apiv1 client does
// not read SPANNER_EMULATOR_HOST, so the same redirection is applied here to
// keep both clients on one endpoint.
func newProfileDatabaseWriter(ctx context.Context, database string) (*profileWriter, func() error, error) {
	var opts []option.ClientOption
	if host := os.Getenv("SPANNER_EMULATOR_HOST"); host != "" {
		host = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(host, "http://"), "https://"), "passthrough:///")
		opts = append(opts, option.WithEndpoint("passthrough:///"+host),
			option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
			option.WithoutAuthentication())
	}
	api, err := spannerapi.NewClient(ctx, opts...)
	if err != nil {
		return nil, nil, err
	}
	// Spanner Omni accepts only multiplexed sessions, which also need no
	// cleanup on the attached database.
	session, err := api.CreateSession(ctx, &spannerpb.CreateSessionRequest{Database: database, Session: &spannerpb.Session{Multiplexed: true}})
	if err != nil {
		return nil, nil, errors.Join(fmt.Errorf("create session: %w", err), api.Close())
	}
	return &profileWriter{api: api, session: session.GetName()}, api.Close, nil
}

// profileScanSchemaReceipt identifies the --scan-ddl file. Source is
// "local_ddl_unverified": the file was not compared with the database as a
// whole. IndexObservation reports whether the attached database's index
// snapshot reconciled with the file's declared indexes.
type profileScanSchemaReceipt struct {
	DDLSHA256        string                   `json:"ddl_sha256"`
	Source           string                   `json:"source"`
	IndexObservation *profileIndexObservation `json:"index_observation,omitempty"`
}

// profileWriteIsolation describes how an attached-database report isolated
// its DML PROFILE captures. It is set only when the workload had write pairs.
type profileWriteIsolation struct {
	// Mode is "rollback_only": each write side ran in its own read-write
	// transaction that was rolled back, and nothing was committed.
	Mode string `json:"mode"`
	// Locks is "may_hold_until_rollback": the DML can take locks on the
	// attached database and contend with other work until its rollback. It
	// states the risk; no lock was observed.
	Locks string `json:"locks"`
	// Seed is "unattested": nothing checks that the database held the same
	// rows for every capture, so captures carry no fixture_sha256.
	Seed string `json:"seed"`
	// NontransactionalEffects is "not_attested": the rollback undoes the
	// statements' row writes, but neither it nor this tool shows that the
	// user-supplied SQL had no effect outside the transaction.
	NontransactionalEffects string `json:"nontransactional_effects"`
}

func captureAndCompareProfiles(ctx context.Context, opts profileDatabaseOptions, deps profileDatabaseDeps) (_ profileBatchComparison, err error) {
	if strings.TrimSpace(opts.Database) == "" {
		return profileBatchComparison{}, errors.New("--capture requires --database")
	}
	pairs, err := opts.Rewrites.workload(opts.WorkloadPath, opts.RollbackDML)
	if err != nil {
		return profileBatchComparison{}, err
	}
	if err := opts.RowPolicy.apply(pairs); err != nil {
		return profileBatchComparison{}, err
	}
	if err := opts.Extraction.checkWorkload(pairs); err != nil {
		return profileBatchComparison{}, err
	}
	var scanTargets []plancontract.ScanTarget
	var scanSchema *profileScanSchemaReceipt
	var scanDDL []string
	if opts.ScanDDLPath != "" {
		ddl, err := readProfileSchemaDDL("--scan-ddl", opts.ScanDDLPath)
		if err != nil {
			return profileBatchComparison{}, err
		}
		catalog, err := spanalyzer.BuildSchemaCatalog("profile", strings.Join(ddl.statements, ";\n"))
		if err != nil {
			return profileBatchComparison{}, fmt.Errorf("--scan-ddl: %w", err)
		}
		scanTargets, scanDDL = catalogScanTargets(catalog), ddl.statements
		scanSchema = &profileScanSchemaReceipt{DDLSHA256: ddl.digest, Source: "local_ddl_unverified"}
	}
	if err := opts.Versions.preflight(pairs, opts.Optimizer); err != nil {
		return profileBatchComparison{}, err
	}
	client, err := deps.NewClient(ctx, opts.Database)
	if err != nil {
		return profileBatchComparison{}, err
	}
	defer client.Close()
	if scanSchema != nil && deps.ObserveIndexes != nil {
		// The snapshot comes from the attached database itself, limited to
		// the tables --scan-ddl declares; a failed or contradicting snapshot
		// keeps the --scan-ddl targets.
		scanTargets, scanSchema.IndexObservation = profileScopedObservedScanTargets(ctx, deps.ObserveIndexes, client, scanDDL)
	}
	observer := newProfileOptimizerObserver(opts.Optimizer)
	target := profileCaptureTarget{client: client, queryOptions: opts.Optimizer.queryOptions(), optimizer: observer, scanTargets: scanTargets}
	writes := slices.ContainsFunc(pairs, func(p preparedProfilePair) bool { return p.dml != "" })
	if writes {
		writer, closeWriter, err := deps.NewWriter(ctx, opts.Database)
		if err != nil {
			return profileBatchComparison{}, fmt.Errorf("open rollback DML writer: %w", err)
		}
		defer func() { err = errors.Join(err, closeWriter()) }()
		writer.options = opts.Optimizer.queryOptions()
		target.writer = writer
	}
	report, err := executeSingleProfileTarget(ctx, target, pairs, opts.Schedule, opts.IncludeTree, opts.Versions, opts.Rewrites)
	if err != nil {
		return profileBatchComparison{}, err
	}
	if opts.Versions == nil {
		report.Optimizer = observer.receipt(false)
	}
	report.Extraction = opts.Extraction
	report.ScanSchema = scanSchema
	if writes {
		report.WriteIsolation = &profileWriteIsolation{Mode: "rollback_only", Locks: "may_hold_until_rollback", Seed: "unattested", NontransactionalEffects: "not_attested"}
	}
	return report, nil
}

// Each side has its own identifying SQL. Execution overrides are attested
// by the server separately and never participate in source matching.
func (m *extractionEvidence) checkWorkload(pairs []preparedProfilePair) error {
	if m == nil {
		return nil
	}
	targets := make(map[string]string, 2*len(pairs))
	for _, p := range pairs {
		id := "baseline/" + p.CaseID
		if _, ok := targets[id]; ok {
			return fmt.Errorf("duplicate case_id %q in extraction workload", p.CaseID)
		}
		targets[id] = planReportDigest(p.Baseline)
		targets["candidate/"+p.CaseID] = planReportDigest(p.Candidate)
	}
	return m.checkDigests(targets, nil)
}

// readProfileWorkload accepts INSERT, UPDATE and DELETE pairs only when
// writes is set: the seeded --fixture modes, and --database with
// --rollback-dml.
func readProfileWorkload(data []byte, writes bool) ([]preparedProfilePair, error) {
	var workload profileWorkload
	if err := decodeProfilePairManifest(data, &workload); err != nil {
		return nil, fmt.Errorf("invalid PROFILE workload: %w", err)
	}
	if workload.Version != "v1alpha1" || len(workload.Pairs) == 0 {
		return nil, errors.New("PROFILE workload requires version v1alpha1 and at least one pair")
	}
	pairs := make([]preparedProfilePair, 0, len(workload.Pairs))
	for i, pair := range workload.Pairs {
		prepared, err := prepareProfilePair(pair, writes)
		if err != nil {
			return nil, fmt.Errorf("PROFILE workload pair %d: %w", i+1, err)
		}
		pairs = append(pairs, prepared)
	}
	return pairs, nil
}

func (out *boundParameters) prepare(input profileBindings) (map[string]profilecheck.Bind, error) {
	out.params = map[string]any{}
	out.values = map[string]*structpb.Value{}
	out.types = map[string]*spannerpb.Type{}
	binds := map[string]profilecheck.Bind{}
	for name, binding := range input {
		key := strings.ToLower(name)
		if _, dup := binds[key]; dup {
			return nil, errors.New("duplicate binding name")
		}
		typ := new(spannerpb.Type)
		value := new(structpb.Value)
		if protojson.Unmarshal(binding.Type, typ) != nil || !profilecheck.ValidType(typ) ||
			protojson.Unmarshal(binding.Value, value) != nil || !profilecheck.ValidValue(value, typ) {
			return nil, fmt.Errorf("invalid typed binding %q", name)
		}
		binds[key] = profilecheck.Bind{Type: typ}
		out.params[name] = spanner.GenericColumnValue{Type: typ, Value: value}
		out.values[name], out.types[name] = value, typ
	}
	return binds, nil
}

func prepareProfilePair(pair profileWorkloadPair, writes bool) (preparedProfilePair, error) {
	out := preparedProfilePair{profileWorkloadPair: pair}
	if strings.TrimSpace(pair.CaseID) == "" || pair.Bindings == nil {
		return out, errors.New("expected case_id and explicit bindings")
	}
	binds, err := out.prepare(pair.Bindings)
	if err != nil {
		return out, err
	}
	texts := []string{pair.Baseline, pair.Candidate}
	for _, execution := range []struct{ name, sql string }{
		{"baseline_execution_sql", pair.BaselineExecution}, {"candidate_execution_sql", pair.CandidateExecution},
	} {
		if execution.sql == "" {
			continue
		}
		if strings.TrimSpace(execution.sql) == "" {
			return out, fmt.Errorf("empty %s", execution.name)
		}
		texts = append(texts, execution.sql)
	}
	for i, sql := range texts {
		verb, query, err := captureStatement(sql)
		if err != nil {
			return out, err
		}
		switch {
		case verb == "" && !query:
			if writes {
				return out, errors.New("seeded profile capture accepts queries, INSERT, UPDATE and DELETE")
			}
			return out, errors.New("profile capture accepts read-only queries")
		case verb != "" && !writes:
			return out, errors.New("profile capture accepts read-only queries; INSERT, UPDATE and DELETE require --fixture, or --database with --rollback-dml")
		case i == 0:
			out.dml = verb
		case verb != out.dml:
			return out, fmt.Errorf("pair mixes %s and %s statements", profilecheck.StatementLabel(out.dml), profilecheck.StatementLabel(verb))
		}
		if err := profilecheck.CheckSQLBindings(sql, binds); err != nil {
			return out, err
		}
	}
	return out, nil
}

func isProfileQuery(stmt ast.Statement) bool {
	_, ok := stmt.(*ast.QueryStatement)
	return ok
}

func captureStatement(sql string) (verb string, query bool, err error) {
	statements, _, err := sqlinspect.ParseWithIntervalOperands("", sql, memefish.ParseStatements)
	if err != nil {
		if _, ok := pipequery.Parse(sql); ok {
			return "", true, nil
		}
	}
	if err != nil || len(statements) != 1 {
		return "", false, errors.New("each capture requires one parseable GoogleSQL statement")
	}
	switch statements[0].(type) {
	case *ast.QueryStatement:
		return "", true, nil
	case *ast.Update:
		return "UPDATE", false, nil
	case *ast.Delete:
		return "DELETE", false, nil
	case *ast.Insert:
		return "INSERT", false, nil
	default:
		return "", false, nil
	}
}

// profileCaptureTarget is the database one side of every pair runs against.
// writer is nil when the target is read-only. A non-empty fixtureDigest is
// recorded on every capture from the target. queryOptions, when set, is sent
// with every read capture (the writer carries its own copy), and optimizer
// collects each capture's reported optimizer version.
type profileCaptureTarget struct {
	controlled bool // Reject partial statistics and version drift even in warmup.

	client        *spanner.Client
	writer        *profileWriter
	fixtureDigest string
	queryOptions  *spannerpb.ExecuteSqlRequest_QueryOptions
	optimizer     *profileOptimizerObserver
	// baseline, set only on the baseline target of a schema matrix, records
	// the live baseline captures or replays them for a later candidate.
	baseline *profileBaselineRecording
	// scanTargets, when known, are the target schema's tables and indexes;
	// every capture from the target carries them for its scan readings.
	scanTargets []plancontract.ScanTarget
	// statisticsPackage is the ANALYZE package this target's database
	// selected under fixture analyze; captures from it, replayed ones
	// included, must report it. Empty means the request's package.
	statisticsPackage string
}

// Preserve the wrapped error and human diagnostic. A phase report only
// exposes the pair ordinal and a bounded reason, never the error text.
type profilePairFailure struct {
	pair   int
	reason string
	cause  error
}

func (e *profilePairFailure) Error() string { return e.cause.Error() }
func (e *profilePairFailure) Unwrap() error { return e.cause }

func failedProfilePair(number int, optimizerMismatch bool, err error) error {
	reason := "capture_error"
	if errors.Is(err, errPartialAxes) {
		reason = "partial_statistics"
	} else if mismatch, ok := errors.AsType[*profilecheck.Mismatch](err); ok {
		reason = mismatch.Reason
	} else if problem, ok := errors.AsType[*rowPolicyError](err); ok {
		reason = problem.reason
	} else if optimizerMismatch {
		reason = "optimizer_mismatch"
	}
	return &profilePairFailure{pair: number, reason: reason, cause: err}
}

// A phase observer covers all pairs, which can legitimately hint different
// optimizer versions. Check version stability locally for the two live
// sides of one pair, including warmups. labelAxes checks the replayed
// phase-zero baseline against each new pair after measurement.
type axisPairVersion struct {
	expected string
}

func (v *axisPairVersion) observe(p *loadedProfile) error {
	if p.PartialStats() {
		return errPartialAxes
	}
	version := matrixText(profilecheck.Metric(p.Result.GetStats().GetQueryStats().GetFields()["optimizer_version"]))
	if version == nil || v.expected != "" && v.expected != *version {
		return errors.New("controlled comparison requires one observed optimizer version per pair")
	}
	v.expected = *version
	return nil
}

// executeProfileWorkload captures baselines on targets[0] and candidates on
// targets[1]. Read pairs use one read-only snapshot per database, shared when
// both sides use the same client. Write pairs run each side of each round in
// its own rolled-back transaction.
func executeProfileWorkload(ctx context.Context, targets [2]profileCaptureTarget, pairs []preparedProfilePair, schedule *profileSchedule, includeTree bool) (profileBatchComparison, error) {
	recording := targets[0].baseline
	replay := recording != nil && recording.replaying
	if recording != nil {
		if err := recording.start(len(pairs)); err != nil {
			return profileBatchComparison{}, err
		}
	}
	var txs [2]*spanner.ReadOnlyTransaction
	shared := !replay && targets[0].client == targets[1].client
	if !replay {
		txs[0] = targets[0].client.ReadOnlyTransaction()
		defer txs[0].Close()
	}
	if shared {
		txs[1] = txs[0]
	} else {
		txs[1] = targets[1].client.ReadOnlyTransaction()
		defer txs[1].Close()
	}
	report := profileBatchComparison{
		Version: "v1alpha1", Schedule: schedule, Comparisons: make([]profileComparison, 0, len(pairs)),
	}
	reads := false
	for i, pair := range pairs {
		var optimizerMismatch bool
		var pairVersion axisPairVersion
		capture := func(side int, sql, execution string) (*loadedProfile, error) {
			target := targets[side]
			if side == 0 && replay {
				profile, err := recording.next(i)
				if err != nil {
					return nil, err
				}
				// The recorded optimizer version joins this candidate's
				// receipt, so a mismatch with the candidate still fails.
				if err := target.optimizer.observeOn(profile, target.statisticsPackage); err != nil {
					optimizerMismatch = true
					return nil, err
				}
				return profile, nil
			}
			var profile *loadedProfile
			var err error
			if pair.dml != "" {
				if target.writer == nil {
					return nil, errors.New("write capture requires --fixture")
				}
				profile, err = target.writer.capture(ctx, pair, sql, execution, target.fixtureDigest)
			} else {
				profile, err = captureReadProfile(ctx, txs[side], pair, sql, execution, target.queryOptions)
				if err == nil {
					profile.Capture.FixtureSHA256 = target.fixtureDigest
				}
			}
			if err != nil {
				return nil, err
			}
			profile.scanTargets = target.scanTargets
			if err := target.optimizer.observeOn(profile, target.statisticsPackage); err != nil {
				optimizerMismatch = true
				return nil, err
			}
			if target.controlled {
				if err := pairVersion.observe(profile); err != nil {
					optimizerMismatch = true
					return nil, err
				}
			}
			if side == 0 && recording != nil {
				recording.record(i, profile)
			}
			return profile, nil
		}
		reads = reads || pair.dml == ""
		comparison, err := captureProfilePair(capture, fmt.Sprintf("PROFILE workload pair %d", i+1), pair, schedule, includeTree)
		if err != nil {
			return profileBatchComparison{}, failedProfilePair(i+1, optimizerMismatch, err)
		}
		if replay {
			if err := recording.finish(i); err != nil {
				return profileBatchComparison{}, err
			}
			for n := range comparison.Samples {
				comparison.Samples[n].First = ""
			}
			// Both timing distributions stay, but they come from separate
			// runs, so their ranges are not compared.
			if comparison.SampleSummary != nil {
				comparison.SampleSummary.TimingOverlap = profileTimingOverlap{}
				comparison.SampleSummary.TimingOverlapOmitted = "reused_baseline"
			}
		}
		comparison.Variant = pair.variant
		report.Comparisons = append(report.Comparisons, comparison)
	}
	if !reads {
		return report, nil
	}
	var timestamps [2]*time.Time
	for side, tx := range txs {
		if tx == nil {
			continue
		}
		if timestamp, err := tx.Timestamp(); err == nil {
			timestamps[side] = &timestamp
		}
	}
	if recording != nil {
		if replay {
			timestamps[0] = recording.readTimestamp
		} else {
			recording.readTimestamp = timestamps[0]
		}
	}
	if shared {
		report.ReadTimestamp = timestamps[0]
	} else {
		report.ReadTimestamps = &profileSideTimestamps{Baseline: timestamps[0], Candidate: timestamps[1]}
	}
	return report, nil
}

// captureProfilePair runs one pair's schedule. Without a schedule it captures
// the baseline and then the candidate once, as before. Every round, warmups
// included, must compare equal within the pair, and every measured round must
// return the same typed row multiset and affected-row count as the first
// measured round.
// capture receives the side, 0 for baseline and 1 for candidate, so that
// identical SQL on both sides still runs against each side's own target.
func captureProfilePair(capture func(side int, sql, execution string) (*loadedProfile, error), label string, pair preparedProfilePair, schedule *profileSchedule, includeTree bool) (profileComparison, error) {
	// round prefixes its errors with name, e.g. "PROFILE workload pair 1 round 2".
	round := func(name string, candidateFirst, render bool) (profileComparison, *loadedProfile, error) {
		sides := []struct {
			index                int
			name, sql, execution string
			out                  **loadedProfile
		}{{0, "baseline", pair.Baseline, pair.BaselineExecution, nil}, {1, "candidate", pair.Candidate, pair.CandidateExecution, nil}}
		var baseline, candidate *loadedProfile
		sides[0].out, sides[1].out = &baseline, &candidate
		if candidateFirst {
			sides[0], sides[1] = sides[1], sides[0]
		}
		for _, side := range sides {
			profile, err := capture(side.index, side.sql, side.execution)
			if err != nil {
				return profileComparison{}, nil, fmt.Errorf("%s %s: %w", name, side.name, err)
			}
			projected, err := pair.rowPolicy.project(profile)
			if err != nil {
				return profileComparison{}, nil, fmt.Errorf("%s %s: %w", name, side.name, err)
			}
			*side.out = projected
		}
		comparison, err := compareProfiles(baseline, candidate, render)
		if err != nil {
			return profileComparison{}, nil, fmt.Errorf("%s: %w", name, err)
		}
		return comparison, baseline, nil
	}
	if schedule == nil {
		comparison, _, err := round(label, false, includeTree)
		return comparison, err
	}
	var warmRestart bool
	for w := range schedule.Warmup {
		warm, _, err := round(fmt.Sprintf("%s warmup %d", label, w+1), false, false)
		if err != nil {
			return profileComparison{}, err
		}
		warmRestart = warmRestart || warm.Baseline.ServerStatisticsPartial || warm.Candidate.ServerStatisticsPartial
	}
	var first profileComparison
	var reference *loadedProfile
	for i := range schedule.Repeat {
		k := i + 1
		candidateFirst := k%2 == 0
		comparison, baseline, err := round(fmt.Sprintf("%s round %d", label, k), candidateFirst, includeTree)
		if err != nil {
			return profileComparison{}, err
		}
		if reference == nil {
			first, reference = comparison, baseline
			first.Samples = make([]profileSample, 0, min(schedule.Repeat, 64))
		} else if err := sameProfileRows(reference, baseline); err != nil {
			return profileComparison{}, fmt.Errorf("%s round %d: %w", label, k, err)
		} else if (first.AffectedRows == nil) != (comparison.AffectedRows == nil) ||
			first.AffectedRows != nil && *first.AffectedRows != *comparison.AffectedRows {
			return profileComparison{}, fmt.Errorf("%s round %d: affected row count %s differs from the first measured round (%s)",
				label, k, profileCountLabel(comparison.AffectedRows), profileCountLabel(first.AffectedRows))
		}
		order := "baseline"
		if candidateFirst {
			order = "candidate"
		}
		for _, warning := range comparison.Warnings {
			if !slices.Contains(first.Warnings, warning) {
				first.Warnings = append(first.Warnings, warning)
			}
		}
		first.Samples = append(first.Samples, profileSample{
			Round: k, First: order, OrderedEqual: comparison.OrderedEqual,
			Baseline: comparison.Baseline, Candidate: comparison.Candidate,
		})
	}
	if warmRestart {
		first.Warnings = append(first.Warnings, "A warmup reported statistics_since_last_restart. Warmups are excluded from measured samples.")
	}
	first.SampleSummary = summarizeProfileSamples(first.Samples)
	return first, nil
}

func profileCountLabel(n *int64) string {
	if n == nil {
		return "absent"
	}
	return fmt.Sprint(*n)
}

// sameProfileRows compares a measured round's typed rows with the first
// measured round. Volatile expressions can differ within one snapshot.
func sameProfileRows(reference, got *loadedProfile) error {
	if err := compatibleRowPolicy(reference, got); err != nil {
		return err
	}
	left, right := reference.Result.GetMetadata().GetRowType().GetFields(), got.Result.GetMetadata().GetRowType().GetFields()
	if len(left) != len(right) {
		return fmt.Errorf("result row type differs from the first measured round: %w", &rowPolicyError{"result_type"})
	}
	for i := range left {
		if !proto.Equal(left[i].GetType(), right[i].GetType()) {
			return fmt.Errorf("result row type differs from the first measured round: %w", &rowPolicyError{"result_type"})
		}
	}
	a, err := profilecheck.RowKeys(reference.Result.Rows)
	if err != nil {
		return err
	}
	b, err := profilecheck.RowKeys(got.Result.Rows)
	if err != nil {
		return err
	}
	orderChanged := reference.rowPolicy.ordered() && !slices.Equal(a, b)
	slices.Sort(a)
	slices.Sort(b)
	if !slices.Equal(a, b) {
		return fmt.Errorf("result row multiset differs from the first measured round (%d rows, now %d): %w", len(a), len(b), &rowPolicyError{"result_multiset"})
	}
	if orderChanged {
		return fmt.Errorf("ordered result differs from the first measured round: %w", &rowPolicyError{"result_order"})
	}
	return nil
}

// captureReadProfile executes execution when set, and sql otherwise. The
// capture keeps sql as its identity; validateProfile then requires Spanner's
// query_text to equal the executed text. Non-nil options are sent with the
// request and take precedence over the client's configured options.
func captureReadProfile(ctx context.Context, tx *spanner.ReadOnlyTransaction, pair preparedProfilePair, sql, execution string, options *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error) {
	executed := sql
	if execution != "" {
		executed = execution
	}
	mode := spannerpb.ExecuteSqlRequest_PROFILE
	start := time.Now()
	var first *structpb.Value
	iter := tx.QueryWithOptions(ctx, spanner.Statement{SQL: executed, Params: pair.params}, spanner.QueryOptions{Mode: &mode, Options: options})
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
		if first == nil {
			first = clientDuration(time.Since(start))
		}
		values := make([]*structpb.Value, row.Size())
		for i := range values {
			values[i] = row.ColumnValue(i)
		}
		rows = append(rows, &structpb.ListValue{Values: values})
	}
	drain := clientDuration(time.Since(start))
	stats, err := structpb.NewStruct(iter.QueryStats)
	if err != nil {
		return nil, fmt.Errorf("encode PROFILE statistics: %w", err)
	}
	p, err := loaded(profilecheck.Validate(&profilecheck.Decoded{
		Capture: profilecheck.Capture{
			Version: "v1alpha1", CaseID: pair.CaseID, SQL: sql, ExecutionSQL: execution, Mode: "PROFILE",
			Complete: true, Bindings: pair.Bindings,
		},
		Result: spannerpb.ResultSet{
			Metadata: &spannerpb.ResultSetMetadata{RowType: iter.Metadata.GetRowType()},
			Rows:     rows,
			Stats:    &spannerpb.ResultSetStats{QueryPlan: iter.QueryPlan, QueryStats: stats},
		},
	}))
	if err == nil {
		p.clientFirst = first
		p.clientDrain = drain
	}
	return p, err
}
