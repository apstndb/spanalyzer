package querycli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"
)

const profileSchemaMatrixMode = "schema_matrix"

// profileSchemaMatrixTimingBoundary explains how timing compares in a matrix:
// only a candidate that captured its own baseline interleaved the two sides.
const profileSchemaMatrixTimingBoundary = "A candidate with baseline_capture.mode live_interleaved alternated its rounds with a live baseline. " +
	"A candidate with mode reused compared its rounds with the baseline captures of source_candidate, taken earlier; " +
	"its timing and timing_overlap are not paired samples, and its rounds report no first side."

// Baseline capture modes of a schema-matrix candidate.
const (
	profileBaselineLiveInterleaved = "live_interleaved"
	profileBaselineReused          = "reused"
)

type profileSchemaMatrixReport struct {
	Version string `json:"version"`
	Mode    string `json:"mode"`
	// TimingBoundary states which candidates have paired timing.
	TimingBoundary string `json:"timing_boundary"`
	// Work counts what the matrix executed on its one owned runtime.
	Work profileMatrixWork `json:"work"`
	// Candidates keep their command-line order. A candidate whose prepared
	// baseline equals an earlier one reuses that candidate's baseline
	// captures, seed check and baseline probes.
	Candidates []profileBatchComparison `json:"candidates"`
}

// profileMatrixCandidateReceipt identifies a schema-matrix candidate by its
// one-based position in --candidate-ddl order and its DDL digest, never by
// its file path.
type profileMatrixCandidateReceipt struct {
	Ordinal   int    `json:"ordinal"`
	DDLSHA256 string `json:"ddl_sha256"`
}

// profileBaselineCaptureReceipt says where a matrix candidate's baseline
// captures came from. SourceCandidate is 1-based.
type profileBaselineCaptureReceipt struct {
	Mode            string `json:"mode"`
	SourceCandidate int    `json:"source_candidate"`
}

// profileMatrixWork counts what a matrix executed. Runtimes is 1 when the
// matrix started its runtime and 0 inside a fixture matrix, which counts the
// shared runtime once in runtime_starts. BaselineDatabases and
// CandidateDatabases count the seeded databases the PROFILE workload ran
// against; each commit or scenario probe creates and drops its own database
// and is counted only as a probe. A replayed baseline adds no baseline work.
type profileMatrixWork struct {
	Runtimes                   int `json:"runtimes"`
	BaselineDatabases          int `json:"baseline_databases"`
	CandidateDatabases         int `json:"candidate_databases"`
	BaselineProfileExecutions  int `json:"baseline_profile_executions"`
	CandidateProfileExecutions int `json:"candidate_profile_executions"`
	BaselineCommitProbes       int `json:"baseline_commit_probes"`
	CandidateCommitProbes      int `json:"candidate_commit_probes"`
	BaselineScenarioProbes     int `json:"baseline_scenario_probes"`
	CandidateScenarioProbes    int `json:"candidate_scenario_probes"`
}

func (w *profileMatrixWork) addDatabase(side int) {
	if side == 0 {
		w.BaselineDatabases++
	} else {
		w.CandidateDatabases++
	}
}

func (w *profileMatrixWork) addCommitProbe(side int) {
	if side == 0 {
		w.BaselineCommitProbes++
	} else {
		w.CandidateCommitProbes++
	}
}

func (w *profileMatrixWork) addScenarioProbe(side int) {
	if side == 0 {
		w.BaselineScenarioProbes++
	} else {
		w.CandidateScenarioProbes++
	}
}

// addProfiles counts one PROFILE execution per side, pair and round,
// warmups included.
func (w *profileMatrixWork) addProfiles(replay bool, pairs []preparedProfilePair, schedule *profileSchedule) {
	n := len(pairs) * profileScheduleRounds(schedule)
	if !replay {
		w.BaselineProfileExecutions += n
	}
	w.CandidateProfileExecutions += n
}

func profileScheduleRounds(schedule *profileSchedule) int {
	if schedule == nil {
		return 1
	}
	return schedule.Warmup + schedule.Repeat
}

// profileSharedBaseline is one baseline that several matrix candidates
// compare with: its recorded captures, its seed check and index observation,
// and the counts of its commit and scenario probes.
type profileSharedBaseline struct {
	recording        *profileBaselineRecording
	seed             *profileSeedCheckReceipt
	indexObservation *profileIndexObservation
	commitCounts     map[string]*int64
	scenarioCounts   map[string]*int64
	// statisticsPackage is the baseline database's ANALYZE package under
	// fixture analyze.
	statisticsPackage string
}

func newProfileSharedBaseline() *profileSharedBaseline {
	return &profileSharedBaseline{recording: &profileBaselineRecording{}, commitCounts: map[string]*int64{}, scenarioCounts: map[string]*int64{}}
}

// profileCommitProbeKey identifies a baseline commit probe by its workload
// pair position, executed DML and typed bindings. A probe measures one
// commit; it is reused only for the same workload pair of a candidate with
// an equal baseline key, and two pairs with the same DML keep separate
// probes, since a write need not commit the same mutations twice.
func profileCommitProbeKey(position int, executed string, pair preparedProfilePair) string {
	return fmt.Sprintf("%d\x00%s\x00%s", position, executed, profileBindingsDigest(pair))
}

// profileBindingsDigest is a deterministic digest of a pair's typed bindings.
func profileBindingsDigest(pair preparedProfilePair) string {
	names := make([]string, 0, len(pair.values))
	for name := range pair.values {
		names = append(names, name)
	}
	slices.Sort(names)
	var b strings.Builder
	options := proto.MarshalOptions{Deterministic: true}
	for _, name := range names {
		var typ, value []byte
		// Marshal of a decoded Type or Value cannot fail; a nil message
		// encodes as empty.
		if t := pair.types[name]; t != nil {
			typ, _ = options.Marshal(t)
		}
		if v := pair.values[name]; v != nil {
			value, _ = options.Marshal(v)
		}
		fmt.Fprintf(&b, "%q:%x:%x;", name, typ, value)
	}
	return planReportDigest(b.String())
}

// profileBaselineKey identifies everything a baseline capture depends on in a
// prepared pair: the baseline DDL and fixture, and for every workload pair
// its case, SQL, executed SQL, statement kind and typed bindings. Config mode
// can change baseline projections or bindings per candidate, so a candidate
// reuses an earlier baseline only when this key is equal. The schedule,
// optimizer and mutation scenarios are command-wide and so equal by
// construction.
func profileBaselineKey(prepared preparedProfileSchemaPair) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\x00%s\x00%d\x00", prepared.fixture.digest, prepared.ddls[0].digest, len(prepared.pairs))
	for _, pair := range prepared.pairs {
		fmt.Fprintf(&b, "%q\x00%q\x00%q\x00%s\x00%s\x01", pair.CaseID, pair.Baseline, pair.BaselineExecution, pair.dml, profileBindingsDigest(pair))
	}
	return planReportDigest(b.String())
}

// profileMatrixPlan assigns each candidate the candidate whose live baseline
// it compares with (0-based) and the work that assignment implies.
type profileMatrixPlan struct {
	sources []int
	work    profileMatrixWork
}

// planProfileSchemaMatrix shares a baseline among candidates with equal
// baseline keys. The first candidate of each key captures it live. runtimes
// is 1 when the matrix starts its own runtime and 0 when it borrows one.
func planProfileSchemaMatrix(prepared []preparedProfileSchemaPair, runtimes int) profileMatrixPlan {
	plan := profileMatrixPlan{sources: make([]int, len(prepared)), work: profileMatrixWork{Runtimes: runtimes}}
	firstByKey := map[string]int{}
	commitsByKey := map[string]map[string]bool{}
	for i, p := range prepared {
		key := profileBaselineKey(p)
		source, seen := firstByKey[key]
		if !seen {
			source = i
			firstByKey[key] = i
			commitsByKey[key] = map[string]bool{}
			plan.work.BaselineDatabases++
			plan.work.BaselineScenarioProbes += len(p.scenarios)
		}
		plan.sources[i] = source
		plan.work.CandidateDatabases++
		plan.work.addProfiles(seen, p.pairs, p.options.Schedule)
		plan.work.CandidateScenarioProbes += len(p.scenarios)
		if !p.options.MeasureCommitStats {
			continue
		}
		for n, pair := range p.pairs {
			if pair.dml == "" || p.skips[n] != "" {
				continue
			}
			plan.work.CandidateCommitProbes++
			probe := profileCommitProbeKey(n, profileExecutedSQL(pair.Baseline, pair.BaselineExecution), pair)
			if !commitsByKey[key][probe] {
				commitsByKey[key][probe] = true
				plan.work.BaselineCommitProbes++
			}
		}
	}
	return plan
}

// captureSchemaProfileComparisons runs one schema pair, or with several
// candidates a schema matrix on one owned runtime. Every candidate is
// prepared before the runtime starts, and each candidate database is opened,
// seeded and dropped in turn.
func captureSchemaProfileComparisons(ctx context.Context, opts profileSchemaPairOptions, candidates []string, deps profileSeededDeps) (result any, err error) {
	if len(candidates) == 1 {
		opts.CandidateDDL = candidates[0]
		return captureSchemaPairProfiles(ctx, opts, deps)
	}
	pairs, err := prepareSchemaProfileComparisons(opts, candidates)
	if err != nil {
		return nil, err
	}
	selected, err := startOwnedProfileRuntime(deps, opts.RuntimeTargets)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := closePlanReportRuntime(selected.Runtime); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close Omni runtime: %w", closeErr))
		}
		// A failed runtime cleanup returns no report.
		if err != nil {
			result = nil
		}
	}()
	return runSchemaProfileComparisons(ctx, pairs, deps, selected, true)
}

// prepareSchemaProfileComparisons prepares one schema pair per candidate
// without touching a runtime.
func prepareSchemaProfileComparisons(opts profileSchemaPairOptions, candidates []string) ([]preparedProfileSchemaPair, error) {
	pairs := make([]preparedProfileSchemaPair, len(candidates))
	for i, candidate := range candidates {
		opts.CandidateDDL = candidate
		var err error
		if pairs[i], err = prepareProfileSchemaPair(opts); err != nil {
			if len(candidates) == 1 {
				return nil, err
			}
			return nil, fmt.Errorf("candidate %d: %w", i+1, err)
		}
	}
	return pairs, nil
}

// runSchemaProfileComparisons runs prepared candidates on an already
// selected runtime: one candidate as a schema_pair report, several as a
// schema_matrix. ownsRuntime is false when a fixture matrix started the
// runtime and counts it; the matrix work then reports runtimes 0.
func runSchemaProfileComparisons(ctx context.Context, pairs []preparedProfileSchemaPair, deps profileSeededDeps, selected planReportRuntimeSelection, ownsRuntime bool) (any, error) {
	if len(pairs) == 1 {
		report, err := runProfileSchemaPair(ctx, pairs[0], deps, selected, nil, nil)
		if err != nil {
			return nil, err
		}
		return report, nil
	}
	runtimes := 0
	if ownsRuntime {
		runtimes = 1
	}
	plan := planProfileSchemaMatrix(pairs, runtimes)
	report := profileSchemaMatrixReport{Version: "v1alpha1", Mode: profileSchemaMatrixMode, TimingBoundary: profileSchemaMatrixTimingBoundary,
		Work: profileMatrixWork{Runtimes: runtimes}, Candidates: make([]profileBatchComparison, 0, len(pairs))}
	baselines := newProfileBaselineReuse(plan.sources)
	for i, pair := range pairs {
		baseline, mode := baselines.acquire(i)
		captured, err := runProfileSchemaPair(ctx, pair, deps, selected, baseline, &report.Work)
		if err != nil {
			return nil, fmt.Errorf("candidate %d: %w", i+1, err)
		}
		baselines.release(i)
		captured.MatrixCandidate = &profileMatrixCandidateReceipt{Ordinal: i + 1, DDLSHA256: pair.ddls[1].digest}
		captured.BaselineCapture = &profileBaselineCaptureReceipt{Mode: mode, SourceCandidate: plan.sources[i] + 1}
		report.Candidates = append(report.Candidates, captured)
	}
	if report.Work != plan.work {
		return nil, fmt.Errorf("schema matrix executed %+v, planned %+v", report.Work, plan.work)
	}
	return report, nil
}

// profileBaselineReuse hands each matrix candidate its shared baseline. A
// baseline with one consumer is not recorded: its candidate runs the pair on
// its own, which executes the same work. A recorded baseline, with its raw
// captured rows and plans, is dropped after its last consumer.
type profileBaselineReuse struct {
	sources   []int
	remaining map[int]int
	shared    map[int]*profileSharedBaseline
}

func newProfileBaselineReuse(sources []int) *profileBaselineReuse {
	r := &profileBaselineReuse{sources: sources, remaining: map[int]int{}, shared: map[int]*profileSharedBaseline{}}
	for _, source := range sources {
		r.remaining[source]++
	}
	return r
}

// acquire returns candidate i's shared baseline, nil when nothing reuses it,
// and its baseline capture mode.
func (r *profileBaselineReuse) acquire(i int) (*profileSharedBaseline, string) {
	source := r.sources[i]
	if baseline := r.shared[source]; baseline != nil {
		baseline.recording.replaying = true
		return baseline, profileBaselineReused
	}
	if r.remaining[source] == 1 {
		return nil, profileBaselineLiveInterleaved
	}
	baseline := newProfileSharedBaseline()
	r.shared[source] = baseline
	return baseline, profileBaselineLiveInterleaved
}

// release records that candidate i no longer needs its baseline.
func (r *profileBaselineReuse) release(i int) {
	source := r.sources[i]
	if r.remaining[source]--; r.remaining[source] == 0 {
		delete(r.shared, source)
	}
}
