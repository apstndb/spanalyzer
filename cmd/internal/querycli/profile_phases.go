package querycli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/apstndb/spanalyzer/internal/catalogmodel"
	"github.com/cloudspannerecosystem/memefish/ast"
	"google.golang.org/grpc/status"
)

// A phase is cumulative. An analysis-only phase lets callers repeat ANALYZE
// without treating a no-op DDL statement as an index change.
type profilePhaseFlags struct {
	compareAnalyze bool
	compareAxes    bool
	paths          []string
	wait           time.Duration
}

func (f *profilePhaseFlags) bind(fs *flag.FlagSet) {
	fs.BoolVar(&f.compareAxes, "compare-axes", false, "with one additive --phase-ddl, compare both SQL statements on each schema against the original baseline")
	fs.BoolVar(&f.compareAnalyze, "compare-analyze", false, "compare identical read-only pairs on one seeded fixture before manual ANALYZE and with its frozen package")
	fs.Func("phase-ddl", "cumulative additive DDL file or :analyze (no DDL) after the baseline on one seeded --fixture with analyze and seed_check, repeatable, read-only --capture, --rewrites or live --batch", f.addPath)
	fs.DurationVar(&f.wait, "phase-wait", 3*time.Minute, "with --phase-ddl or --compare-analyze, wait after freezing each new statistics package")
}

func (f *profilePhaseFlags) addPath(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("phase DDL path is empty")
	}
	f.paths = append(f.paths, value)
	return nil
}

type profilePhasePlan struct {
	compareAnalyze bool
	compareAxes    bool
	batch          bool
	wait           time.Duration
	steps          []profileSchemaDDL
}

func (f profilePhaseFlags) prepare(fs *flag.FlagSet, fixtures int, capture, purpose string) (*profilePhasePlan, error) {
	var conflict string
	var waitSet bool
	var workloads int
	fs.Visit(func(item *flag.Flag) {
		switch item.Name {
		case "capture", "batch", "rewrites":
			workloads++
			capture = item.Value.String()
			if f.compareAnalyze && item.Name != "capture" && conflict == "" {
				conflict = item.Name
			}
		case "phase-wait":
			waitSet = true
		case "warmup", "repeat":
			if f.compareAnalyze && conflict == "" {
				conflict = item.Name
			}
		case "optimizer-versions":
			if !f.compareAxes && conflict == "" {
				conflict = item.Name
			}
		case "output", "equivalence-mode", "unordered-array-column", "compare-axes", "compare-analyze", "phase-ddl", "fixture", "optimizer-version", "include-rendered-tree", "measurement-purpose", "measurement-out", "fixture-timeout", "omni-tag", "runtime-targets", "extraction-manifest":
		default:
			if conflict == "" {
				conflict = item.Name
			}
		}
	})
	if f.compareAxes && (len(f.paths) != 1 || f.paths[0] == ":analyze" || f.compareAnalyze) {
		return nil, errors.New("--compare-axes requires exactly one additive --phase-ddl and cannot use --compare-analyze or :analyze")
	}
	if len(f.paths) == 0 && !f.compareAnalyze {
		if waitSet {
			return nil, errors.New("--phase-wait requires --phase-ddl or --compare-analyze")
		}
		return nil, nil
	}
	mode := "--phase-ddl"
	if f.compareAnalyze {
		mode = "--compare-analyze"
		if len(f.paths) > 0 {
			return nil, errors.New("--compare-analyze cannot be combined with --phase-ddl")
		}
	}
	if conflict != "" {
		return nil, fmt.Errorf("%s cannot be combined with --%s", mode, conflict)
	}
	if workloads > 1 {
		return nil, errors.New("--phase-ddl requires exactly one of --capture, --rewrites or --batch")
	}
	if fixtures != 1 || strings.TrimSpace(capture) == "" {
		if f.compareAnalyze {
			return nil, errors.New("--compare-analyze requires --capture and exactly one --fixture")
		}
		return nil, errors.New("--phase-ddl requires --capture, --rewrites or --batch and exactly one --fixture")
	}
	if f.wait < 0 {
		return nil, errors.New("--phase-wait must be nonnegative")
	}
	if purpose != "work" && purpose != "correctness" {
		return nil, fmt.Errorf("%s requires measurement purpose work or correctness", mode)
	}
	if f.compareAnalyze {
		return &profilePhasePlan{wait: f.wait, compareAnalyze: true, steps: make([]profileSchemaDDL, 2)}, nil
	}
	return f.readPlan()
}

// Both offline preflight and capture use the same ordered additive steps.
// Index zero is the initial schema. Read all files before opening Omni.
func (f profilePhaseFlags) readPlan() (*profilePhasePlan, error) {
	plan := &profilePhasePlan{wait: f.wait, compareAxes: f.compareAxes, steps: make([]profileSchemaDDL, 1+len(f.paths))}
	for i, path := range f.paths {
		if path == ":analyze" {
			continue
		}
		ddl, err := readProfileSchemaDDL("--phase-ddl", path)
		if err != nil {
			return nil, phaseInputError(fmt.Sprintf("phase %d", i+1), err, "cannot read or parse input as DDL")
		}
		for j, sql := range ddl.statements {
			if !additiveProfileDDL(sql) {
				return nil, preflightError("--phase-ddl phase %d statement %d requires CREATE INDEX, ALTER TABLE ADD COLUMN or ALTER INDEX ADD STORED COLUMN without existence guards", i+1, j+1)
			}
		}
		plan.steps[i+1] = ddl
	}
	return plan, nil
}

func additiveProfileDDL(sql string) bool {
	nodes, err := catalogmodel.ParseScript("phase-ddl", sql)
	if err != nil || len(nodes) != 1 {
		return false
	}
	switch stmt := nodes[0].(type) {
	case *ast.CreateIndex:
		return !stmt.IfNotExists
	case *ast.AlterIndex:
		_, ok := stmt.IndexAlteration.(*ast.AddStoredColumn)
		return ok
	case *ast.AlterTable:
		add, ok := stmt.TableAlteration.(*ast.AddColumn)
		return ok && !stmt.IfExists && !add.IfNotExists && !add.Column.PrimaryKey
	default:
		return false
	}
}

func (plan *profilePhasePlan) validate(f preparedProfileFixture, pairs []preparedProfilePair) error {
	if plan == nil {
		return nil
	}
	mode := "--phase-ddl"
	if plan.compareAnalyze {
		mode = "--compare-analyze"
	}
	if f.SeedCheck == nil || !f.Analyze {
		return fmt.Errorf("%s requires fixture analyze and seed_check", mode)
	}
	if n := f.AnalyzeAfterSeedCommit; n != nil && *n != len(f.commits) {
		return fmt.Errorf("%s requires ANALYZE after the last seed commit", mode)
	}
	for i, p := range pairs {
		if p.dml != "" {
			return fmt.Errorf("%s accepts only read-only PROFILE pairs", mode)
		}
		if plan.compareAnalyze && (p.Baseline != p.Candidate || profileExecutedSQL(p.Baseline, p.BaselineExecution) != profileExecutedSQL(p.Candidate, p.CandidateExecution)) {
			return fmt.Errorf("--compare-analyze pair %d requires identical SQL and executed SQL for both sides", i+1)
		}
	}
	_, err := plan.checkDDL(f)
	return err
}

// The seed is applied only to the initial schema, before any phase DDL.
// Keep its counts and warnings even as later steps change the schema.
func (plan *profilePhasePlan) checkDDL(f preparedProfileFixture) (profilePreflight, error) {
	out := f.preflight
	ddl := slices.Clone(f.DDL)
	for i, step := range plan.steps {
		for j, statement := range step.statements {
			ddl = append(ddl, statement)
			next, err := checkProfileSchema(ddl, nil)
			if err != nil {
				return out, phaseInputError(fmt.Sprintf("phase %d statement %d", i, j+1), err, "cannot check cumulative DDL")
			}
			if out.SchemaAvailable && !next.SchemaAvailable {
				return out, preflightError("phase %d statement %d: cannot resolve cumulative schema; check the base table, index and column names", i, j+1)
			}
			out.DDL = next.DDL
		}
	}
	return out, nil
}

type profilePhaseReport struct {
	Complete bool           `json:"complete"`
	Wait     string         `json:"wait_after_freeze"`
	Phases   []profilePhase `json:"phases"`
}

type profilePhase struct {
	Schedule         *profileSchedule         `json:"schedule,omitempty"`
	OptimizerMatrix  *optimizerMatrix         `json:"optimizer_matrix,omitempty"`
	FailedVersion    string                   `json:"failed_version,omitempty"`
	FailedAxis       string                   `json:"failed_axis,omitempty"`
	Number           int                      `json:"number"`
	Kind             string                   `json:"kind"`
	Status           string                   `json:"status"`
	ErrorCode        string                   `json:"error_code,omitempty"`
	FailedPair       int                      `json:"failed_pair,omitempty"`
	ComparisonReason string                   `json:"comparison_reason,omitempty"`
	DDLSHA256        string                   `json:"ddl_sha256,omitempty"`
	Statements       int                      `json:"ddl_statements"`
	Confirmed        int                      `json:"confirmed_statements"`
	Package          string                   `json:"statistics_package,omitempty"`
	FrozenAt         *time.Time               `json:"frozen_at,omitempty"`
	CaptureAfterUS   *int64                   `json:"capture_after_freeze_us,omitempty"`
	SeedCheck        *profileSeedCheckReceipt `json:"seed_check,omitempty"`
	IndexObservation *profileIndexObservation `json:"index_observation,omitempty"`
	Optimizer        *profileOptimizerReceipt `json:"optimizer,omitempty"`
	ReadTimestamp    *time.Time               `json:"read_timestamp,omitempty"`
	ReadTimestamps   *profileSideTimestamps   `json:"read_timestamps,omitempty"`
	Comparisons      []profileComparison      `json:"comparisons,omitempty"`
}

func (p *profilePhase) fail(reason string, err error) {
	p.Status = reason
	// Never echo a raw error, which can include SQL, DDL or row values.
	if failure, ok := errors.AsType[*profilePairFailure](err); ok {
		p.FailedPair, p.ComparisonReason = failure.pair, failure.reason
	}
	if st, ok := status.FromError(err); ok {
		p.ErrorCode = st.Code().String()
	} else if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		// A DDL operation can time out between RPCs when polling for
		// completion. The server may still finish it.
		p.ErrorCode = status.FromContextError(err).Code().String()
	}
}

// Operations are scoped to the single database that runSeededProfiles owns.
// Each DDL operation waits for completion. A timeout can leave its outcome
// unknown, so only count the confirmed prefix and never retry a partial file.
type profilePhaseOps struct {
	apply   func(string) error
	analyze func() (string, error)
	seed    func() (*profileSeedCheckReceipt, error)
	capture func(*profilePhase, []string) error
	verify  func(*profileSeedCheckReceipt) error
}

func (plan *profilePhasePlan) run(ctx context.Context, initial []string, ops profilePhaseOps) (*profilePhaseReport, error) {
	r := &profilePhaseReport{Wait: plan.wait.String(), Phases: make([]profilePhase, len(plan.steps))}
	for i, step := range plan.steps {
		kind := "additive_ddl"
		if i == 0 {
			kind = "baseline"
			if plan.compareAnalyze {
				kind = "before_analyze"
			}
		} else if step.digest == "" {
			kind = "analyze_only"
		}
		r.Phases[i] = profilePhase{Number: i, Kind: kind, Status: "not_run", Statements: len(step.statements), DDLSHA256: step.digest}
	}
	ddl := slices.Clone(initial)
	seen := make(map[string]bool)
	for i, step := range plan.steps {
		phase := &r.Phases[i]
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, sql := range step.statements {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err := ops.apply(sql); err != nil {
				phase.fail("ddl_failed", err)
				return r, ctx.Err()
			}
			phase.Confirmed++
			ddl = append(ddl, sql)
		}
		var pinned time.Time
		if !plan.compareAnalyze || i > 0 {
			name, err := ops.analyze()
			if err != nil {
				phase.fail("analyze_failed", err)
				return r, ctx.Err()
			}
			if !profileAnalyzePackagePattern.MatchString(name) || seen[strings.ToLower(name)] {
				phase.Status = "invalid_package"
				return r, nil
			}
			seen[strings.ToLower(name)] = true
			pinned = time.Now()
			phase.Package, phase.FrozenAt = name, new(pinned.UTC())
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(plan.wait):
			}
		}
		before, err := ops.seed()
		if err != nil {
			phase.fail("seed_check_failed", err)
			return r, ctx.Err()
		}
		phase.SeedCheck = before
		if ref := r.Phases[0].SeedCheck; before.Rows != ref.Rows || before.RowsSHA256 != ref.RowsSHA256 {
			phase.Status = "seed_changed"
			return r, nil
		}
		if phase.FrozenAt != nil {
			phase.CaptureAfterUS = new(time.Since(pinned).Microseconds())
		}
		captureErr := ops.capture(phase, ddl)
		if err := ops.verify(before); err != nil {
			phase.fail("seed_recheck_failed", err)
			return r, ctx.Err()
		}
		before.UnchangedAfterWorkload = true
		if captureErr != nil {
			phase.fail("comparison_failed", captureErr)
			return r, ctx.Err()
		}
		phase.Status = "ok"
	}
	r.Complete = true
	return r, nil
}

// No candidate query is required to work on the initial schema. Replay
// the measured baseline for each later phase and keep its package, snapshot,
// and scan targets separate from the candidate's.
func phaseWorkload(pairs []preparedProfilePair, initial bool) []preparedProfilePair {
	if !initial {
		return pairs
	}
	control := slices.Clone(pairs)
	for i := range control {
		p := &control[i]
		p.Candidate, p.CandidateExecution = p.Baseline, p.BaselineExecution
	}
	return control
}

func (p profilePhase) optimizerRequest(request profileOptimizerRequest) profileOptimizerRequest {
	if p.Kind == "before_analyze" {
		// A fresh database can already have automatic statistics. Leave
		// the package unset and record what the runtime actually reports.
		request.StatisticsPackage, request.StatisticsPackageSource = "", profileOptimizerSourceNone
	}
	return request
}

func runProfilePhases(ctx context.Context, prepared preparedSeededProfiles, deps profileSeededDeps, selected planReportRuntimeSelection, db *profileSeededDB) (profileBatchComparison, error) {
	opts, fixture := prepared.options, prepared.fixture
	var original profileCaptureTarget
	var recording profileBaselineRecording
	var axes profileMatrixAxes
	if opts.Versions != nil {
		axes.anchors = make(map[axisAnchor]*loadedProfile)
	}
	ops := profilePhaseOps{
		apply:   func(sql string) error { return applyProfileDDL(ctx, db.clients, sql) },
		analyze: func() (string, error) { return deps.Analyze(ctx, db.clients) },
		seed:    func() (*profileSeedCheckReceipt, error) { return runProfileSeedCheck(ctx, db.clients.Client, fixture) },
		verify: func(s *profileSeedCheckReceipt) error {
			return verifyProfileSeedAfter(ctx, db.clients.Client, fixture, s)
		},
		capture: func(p *profilePhase, ddl []string) error {
			request := p.optimizerRequest(opts.Optimizer)
			observer := newProfileOptimizerObserver(request)
			targets, indexes := profileObservedScanTargets(ctx, deps.ObserveIndexes, db.clients.Client, ddl)
			p.IndexObservation = indexes
			current := profileCaptureTarget{controlled: opts.Phases.compareAxes, client: db.clients.Client, fixtureDigest: fixture.digest,
				optimizer: observer, statisticsPackage: p.Package, scanTargets: targets,
				queryOptions: request.queryOptionsFor(p.Package)}
			if opts.Versions != nil {
				axes.phase = p.Number
				batch, err := captureVersionMatrix(ctx, current, prepared.pairs, opts.Versions, profileMatrixRun{axes: &axes, schedule: opts.Schedule, tree: opts.IncludeTree})
				if err != nil {
					return err
				}
				return p.acceptMatrix(batch)
			}
			recording.replaying = p.Number > 0
			if !recording.replaying {
				original = current
				original.baseline = &recording
			}
			pairs := prepared.pairs
			anchor := original
			if opts.Phases.compareAxes {
				if p.Number > 0 {
					var err error
					pairs, anchor.baseline, err = expandAxesReplay(pairs, &recording)
					if err != nil {
						return err
					}
				}
			} else {
				pairs = phaseWorkload(pairs, p.Number == 0)
			}
			batch, err := executeProfileWorkload(ctx, [2]profileCaptureTarget{anchor, current}, pairs, opts.Schedule, opts.IncludeTree)
			if opts.Phases.compareAxes {
				err = p.labelAxes(batch.Comparisons, err)
			} else if opts.Phases.batch || opts.Rewrites != nil {
				for i := range batch.Comparisons {
					batch.Comparisons[i].InputPair = i + 1
				}
			}
			if err != nil {
				return err
			}
			p.Optimizer = observer.receipt(false)
			if p.Package != "" {
				p.Optimizer.Requested.StatisticsPackage = p.Package
			}
			p.ReadTimestamp, p.ReadTimestamps = batch.ReadTimestamp, batch.ReadTimestamps
			p.Schedule, p.Comparisons = batch.Schedule, batch.Comparisons
			return nil
		},
	}
	phases, err := opts.Phases.run(ctx, fixture.DDL, ops)
	if err != nil {
		return profileBatchComparison{}, err
	}
	receipt := fixture.captureSetup(true)
	first := phases.Phases[0]
	analyzed := first
	if opts.Phases.compareAnalyze {
		analyzed = phases.Phases[1]
	}
	if analyzed.Package == "" {
		receipt.AnalyzeAfterSeedCommit = nil
	}
	receipt.SeedCheck = first.SeedCheck
	return profileBatchComparison{Version: "v1alpha1", Mode: "ddl_phases", DDLPhases: phases, Comparisons: []profileComparison{},
		Fixture: receipt, Runtime: &selected.Identity, Extraction: opts.Extraction}, nil
}

func (r profileBatchComparison) failedPhases() bool {
	return r.DDLPhases != nil && !r.DDLPhases.Complete
}
