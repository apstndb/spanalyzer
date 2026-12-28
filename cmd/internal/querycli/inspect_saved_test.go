package querycli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/protobuf/types/known/structpb"
)

func savedJSON(t *testing.T, in any) string {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func inspectSaved(t *testing.T, kind, input string, expected int, options ...string) string {
	t.Helper()
	var out, diag bytes.Buffer
	code := Inspect(kind, append([]string{"--input", "-"}, options...), strings.NewReader(input), &out, &diag)
	if code != expected || (diag.Len() == 0) != (expected == 0) {
		t.Fatalf("inspect %s %v: status %d, stderr %q, stdout %s", kind, options, code, &diag, &out)
	}
	for _, secret := range []string{"private-a", "raw-failure", "SELECT Id", "unknown-secret"} {
		if strings.Contains(out.String()+diag.String(), secret) {
			t.Fatalf("leaked %s", secret)
		}
	}
	return out.String()
}

func savedRows(t *testing.T, s string) []savedRow {
	t.Helper()
	var doc savedInspection
	if err := json.Unmarshal([]byte(s), &doc); err != nil || doc.Evidence != "recorded_only" || !doc.Complete || len(doc.Rows) == 0 {
		t.Fatalf("%v: %s", err, s)
	}
	return doc.Rows
}

func TestSavedPlanReport(t *testing.T) {
	config, dir, opts := feedbackReportFixture(t)
	opts.Optimizer.Version = "6"
	model := &querygen.QueryCodegenPlan{Queries: []querygen.QueryCodegenPlanQuery{{Name: "Read", Catalog: "good", Kind: "sql", SQL: "SELECT Id FROM T", Variants: []querygen.QueryCodegenPlanQueryVariant{{Label: "(none)", SQL: "SELECT Id FROM T"}}}}}
	open := func(context.Context, spanemuboost.RuntimeHandle, querygen.QueryCodegenSchema, string, *spanalyzer.ProtoDescriptorSet, planReportOptimizer) (planReportAnalyzer, error) {
		return &feedbackPlanAnalyzer{}, nil
	}
	doc, err := buildPlanReportWithAnalyzer(t.Context(), config, model, dir, opts, nil, open)
	if err != nil {
		t.Fatal(err)
	}
	doc.includeRenderedTrees()
	for _, summary := range []bool{true, false} {
		doc.Summary = summary
		var out bytes.Buffer
		if err := writePlanReport(&out, "json", doc); err != nil {
			t.Fatal(err)
		}
		input := out.String()
		rows := savedRows(t, inspectSaved(t, "plan", input, 0, "--target", "query/Read", "--optimizer-versions=6"))
		row := rows[0]
		if len(rows) != 1 || row.Variant != "(none)" || row.Effective != nil || row.RowsScanned != nil || row.Seeks != nil || row.FullScans == nil || *row.FullScans != 1 || len(row.Scans) != 1 || row.Scans[0].Target != "T" || (len(row.Operators) == 0) != summary {
			t.Fatalf("summary=%t, %+v", summary, row)
		}
		if got := inspectSaved(t, "plan", input, 0, "--output=markdown"); !strings.Contains(got, "`T`") || !strings.Contains(got, "query/Read") {
			t.Fatal(got)
		}
		if got := inspectSaved(t, "plan", input, 1, "--ddl", "nonexistent"); got != "" {
			t.Fatal(got)
		}
		if got := inspectSaved(t, "profile", input, 1); got != "" {
			t.Fatal(got)
		}
	}
	// These errors occur after collecting valid targets. Both saved shapes
	// must keep that fact without exporting the producer's diagnostic text.
	for _, id := range []string{"plan-report-cleanup-error", "mutation-count-measurement-failed", "mutation-index-snapshot-rejected", "advisory-only"} {
		withWarning := doc
		withWarning.Warnings = []planReportDiagnostic{{ID: id, Message: "raw-failure"}}
		status := 1
		if id == "advisory-only" {
			status = 0
		}
		for _, summary := range []bool{false, true} {
			withWarning.Summary = summary
			var out bytes.Buffer
			if err := writePlanReport(&out, "json", withWarning); err != nil {
				t.Fatal(err)
			}
			got := inspectSaved(t, "plan", out.String(), status)
			if strings.Contains(got, "raw-failure") || strings.Contains(got, `"complete":false`) != (status != 0) {
				t.Fatal(got)
			}
		}
	}
	q := doc.Queries[0]
	doc.Queries = append(doc.Queries, planReportQuery{TargetID: "query/Fail", Name: "Fail", Catalog: "good", Kind: "sql", Status: "error", Error: "raw-failure"})
	doc.TargetSummary.IncludedCount++
	doc.TargetSummary.Errors++
	if got := inspectSaved(t, "plan", savedJSON(t, summarizePlanReport(doc)), 1, "--target", q.TargetID); !strings.Contains(got, `"complete":false`) {
		t.Fatal(got)
	}
	doc.Queries[1].TargetID = q.TargetID
	if got := inspectSaved(t, "plan", savedJSON(t, summarizePlanReport(doc)), 1); got != "" {
		t.Fatal(got)
	}
}

func TestSavedPlanMatrix(t *testing.T) {
	plan := testMatrixCapture(t, "", "").Result.GetStats().GetQueryPlan()
	versions := optimizerVersions{"4", "9"}
	q := planReportQuery{TargetID: "query/Read", SQLSHA256: planReportDigest("SELECT Id FROM T"), DDLSHA256: planReportDigest("ddl"), Status: "ok"}
	for _, v := range versions {
		row := optimizerMatrixRow{Requested: v, Status: "ok"}
		row.observePlan(plan)
		q.versionRows = append(q.versionRows, row)
	}
	doc := buildPlanOptimizerMatrix(planReport{Status: "ok", TargetSummary: planReportTargetSummary{IncludedCount: 2, Planned: 1, Skipped: 1}, Queries: []planReportQuery{q, {TargetID: "write/Skip", Status: "skipped"}}}, versions, "")
	input := savedJSON(t, doc)
	rows := savedRows(t, inspectSaved(t, "plan", input, 0, "--optimizer-versions=9"))
	if len(rows) != 2 || rows[0].Effective != nil || rows[1].Status != "skipped" || rows[1].Counts != nil {
		t.Fatal(rows)
	}
	for _, bad := range []string{
		strings.Replace(input, `"requested_version":"4"`, `"requested_version":"9"`, 1),
		strings.Replace(input, `"effective_version":null`, `"effective_version":"4"`, 1),
		strings.Replace(input, `"included_count":2`, `"included_count":1`, 1),
	} {
		if got := inspectSaved(t, "plan", bad, 1, "--target=write/Skip"); got != "" {
			t.Fatal(got)
		}
	}
}

func savedProfileMatrix(t *testing.T, axes *profileMatrixAxes, pkg string) *optimizerMatrix {
	t.Helper()
	m := newOptimizerMatrix(optimizerVersions{"9", "4"})
	for i := 1; i <= 2; i++ {
		pair := preparedProfilePair{profileWorkloadPair: profileWorkloadPair{CaseID: "same|label", Baseline: "a", Candidate: "b"}}
		capture := func(_, _ string, o *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error) {
			p := testMatrixCapture(t, o.OptimizerVersion, pkg)
			if o.OptimizerVersion == "4" {
				p.Result.Rows[0], p.Result.Rows[2] = p.Result.Rows[2], p.Result.Rows[0]
			}
			p.Result.Stats.QueryPlan.PlanNodes[0].ExecutionStats.Fields["Seek Count"] = structpb.NewStructValue(&structpb.Struct{Fields: map[string]*structpb.Value{"total": structpb.NewStringValue("0")}})
			return p, nil
		}
		if err := m.capturePair(t.Context(), i, pair, pkg, capture, nil, profileMatrixRun{axes: axes}); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func savedAxisReport(t *testing.T) profileBatchComparison {
	t.Helper()
	doc := profileBatchComparison{Version: "v1alpha1", Mode: "ddl_phases", Comparisons: []profileComparison{}, DDLPhases: &profilePhaseReport{Complete: true}}
	axes := &profileMatrixAxes{anchors: map[axisAnchor]*loadedProfile{}}
	for i, pkg := range []string{"analyze_x", "analyze_y"} {
		axes.phase = i
		p := profilePhase{Number: i, Kind: []string{"baseline", "additive_ddl"}[i], Package: pkg, Status: "ok", Statements: i, Confirmed: i, OptimizerMatrix: savedProfileMatrix(t, axes, pkg)}
		doc.DDLPhases.Phases = append(doc.DDLPhases.Phases, p)
	}
	return doc
}

func TestSavedProfileAxes(t *testing.T) {
	doc := savedAxisReport(t)
	input := savedJSON(t, doc)
	rows := savedRows(t, inspectSaved(t, "profile", input, 0, "--target=same|label", "--optimizer-versions", "4"))
	if len(rows) != 8 || *rows[7].Phase != 1 || rows[7].Pair != 2 || rows[7].Axis != "sql_and_ddl" || *rows[7].Effective != "4" || rows[7].VersusPhaseZero == nil || *rows[7].VersusFirst.Ordered || rows[7].Seeks == nil || *rows[7].Seeks != 0 {
		t.Fatal(rows)
	}
	md := inspectSaved(t, "profile", input, 0, "--output=md")
	for _, want := range []string{"same\\|label", "sql_only", "sql_and_ddl", "analyze_x", "analyze_y", "Rows scanned", "Hash Aggregate", "SpoolBuild", "Ordered equal"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %s in Markdown", want)
		}
	}
	for name, mutate := range map[string]func(*optimizerMatrix){
		"duplicate":         func(m *optimizerMatrix) { m.Rows[1] = m.Rows[0] },
		"missing":           func(m *optimizerMatrix) { m.Rows = m.Rows[1:] },
		"phase anchor":      func(m *optimizerMatrix) { m.Rows[2].VersusPhaseZero = nil },
		"first version":     func(m *optimizerMatrix) { m.Rows[2].VersusFirst = nil },
		"baseline":          func(m *optimizerMatrix) { m.Rows[3].VersusBaseline = nil },
		"unexpected anchor": func(m *optimizerMatrix) { m.Rows[0].VersusFirst = m.Rows[2].VersusFirst },
		"side":              func(m *optimizerMatrix) { m.Rows[1].Side = "x" },
		"axis":              func(m *optimizerMatrix) { m.Rows[2].Axis = "sql_only" },
		"request":           func(m *optimizerMatrix) { m.Rows[2].Requested = "8" },
		"workload":          func(m *optimizerMatrix) { m.Rows[2].SQLSHA256 = planReportDigest("other") },
		"version":           func(m *optimizerMatrix) { m.Rows[2].Effective = new("6") },
		"seek":              func(m *optimizerMatrix) { m.Rows[2].SeekCount = new(int64(10)) },
		"policy":            func(m *optimizerMatrix) { m.RowPolicy = &profileRowPolicy{Mode: "unknown"} },
	} {
		t.Run(name, func(t *testing.T) {
			doc := savedAxisReport(t)
			mutate(doc.DDLPhases.Phases[1].OptimizerMatrix)
			if got := inspectSaved(t, "profile", savedJSON(t, doc), 1, "--optimizer-versions=9"); got != "" {
				t.Fatal(got)
			}
		})
	}
	for name, mutate := range map[string]func(*optimizerMatrix){
		"incomplete":  func(m *optimizerMatrix) { m.Complete = false },
		"result rows": func(m *optimizerMatrix) { m.Rows[2].ResultRows = new(4) },
		"multiset":    func(m *optimizerMatrix) { m.Rows[2].VersusPhaseZero.Equal = new(false) },
		"package":     func(m *optimizerMatrix) { m.Rows[2].EffectivePackage = new("analyze_x") },
		"partial":     func(m *optimizerMatrix) { m.Rows[2].ServerStatisticsPartial = true },
		"downgrade": func(m *optimizerMatrix) {
			m.Rows[2].Effective = new("3")
			m.Rows[2].VersionMatches = new(false)
			m.VersionMismatches = 1
		},
	} {
		t.Run(name, func(t *testing.T) {
			doc := savedAxisReport(t)
			mutate(doc.DDLPhases.Phases[1].OptimizerMatrix)
			if got := inspectSaved(t, "profile", savedJSON(t, doc), 1, "--optimizer-versions=9"); !strings.Contains(got, `"complete":false`) || !strings.Contains(got, `"issues"`) {
				t.Fatal(got)
			}
		})
	}
}

func TestSavedStandaloneMatrix(t *testing.T) {
	m := savedProfileMatrix(t, nil, "")
	m.Rows[0].Effective, m.Rows[0].VersionMatches, m.VersionMismatches = new("7"), new(false), 1
	doc := profileBatchComparison{Version: "v1alpha1", Mode: "optimizer_matrix", OptimizerMatrix: m, Comparisons: []profileComparison{}}
	rows := savedRows(t, inspectSaved(t, "profile", savedJSON(t, doc), 0, "--optimizer-versions=9"))
	if len(rows) != 4 || *rows[0].Matches || *rows[0].Effective != "7" {
		t.Fatal(rows)
	}
	m.RowPolicy = &profileRowPolicy{Mode: "ordered"}
	if out := inspectSaved(t, "profile", savedJSON(t, doc), 1, "--optimizer-versions=9"); !strings.Contains(out, "row policy") {
		t.Fatal(out)
	}
	m.RowPolicy = &profileRowPolicy{Mode: "multiset", Columns: []string{"tags"}}
	input := savedJSON(t, doc)
	if got := inspectSaved(t, "profile", input, 0); !strings.Contains(got, "tags") {
		t.Fatal(got)
	}
	for _, bad := range []string{
		strings.Replace(input, `"rows_scanned":"4"`, `"rows_scanned":"4","Rows_scanned":"2"`, 1),
		strings.Replace(input, `"rows_scanned":"4"`, `"rows_scanned":{"value":1}`, 1),
		strings.Replace(input, `"comparisons":[]`, `"comparisons":[{}]`, 1),
		strings.Replace(input, `"comparisons":[]`, `"comparisons":[],"queryPlan":{}`, 1),
		strings.Replace(input, `"comparisons":[]`, `"comparisons":[],"unknown-secret":1`, 1),
		input + "{}",
	} {
		if got := inspectSaved(t, "profile", bad, 1); got != "" {
			t.Fatal(got)
		}
	}
	for _, selector := range []string{"--target=missing", "--optimizer-versions=9,8"} {
		inspectSaved(t, "profile", input, 1, selector)
	}
	for _, selector := range []string{"--optimizer-versions=0", "--optimizer-versions=01", "--optimizer-versions=9,9", "--target="} {
		inspectSaved(t, "profile", input, 2, selector)
	}
}

func TestSavedMeasurement(t *testing.T) {
	m := newProfileMeasurement(measurementFlags{purpose: "work"}, 0)
	if _, err := m.capture("", func() (any, error) { return profileBatchComparison{}, nil }); err != nil {
		t.Fatal(err)
	}
	input := savedJSON(t, m)
	got := inspectSaved(t, "profile", input, 0)
	if !strings.Contains(got, `"metadata_only":true`) || !strings.Contains(got, `"rows":[]`) || strings.Contains(got, "operator_counts") {
		t.Fatal(got)
	}
	if md := inspectSaved(t, "profile", input, 0, "--output=md"); !strings.Contains(md, "Metadata only") {
		t.Fatal(md)
	}
	inspectSaved(t, "profile", input, 1, "--target=case")
	m.Environment.OwnedRuntime = true
	m.Environment.PeakFixtures = 1
	m.Jobs = 1
	m.StartupUS, m.RuntimeCloseUS, m.RuntimeClosed = new(int64(20)), new(int64(20)), new(true)
	m.WallUS = 1000
	database := &profileDatabaseTrial{Role: "capture", Opened: true, OpenAndSeedUS: 50, Closed: new(true), CloseUS: new(int64(10))}
	m.Fixtures = []profileFixtureTrial{{Ordinal: 1, Status: "completed", StartUS: new(int64(100)), WallUS: new(int64(500)), Databases: []*profileDatabaseTrial{database}}}
	inspectSaved(t, "profile", savedJSON(t, m), 0)
	m.RuntimeClosed = new(false)
	inspectSaved(t, "profile", savedJSON(t, m), 1)
	m.RuntimeClosed = new(true)
	database.Closed = nil
	inspectSaved(t, "profile", savedJSON(t, m), 1)
	database.Closed = new(true)
	m.Status = "failed"
	if got := inspectSaved(t, "profile", savedJSON(t, m), 1); !strings.Contains(got, "failed") {
		t.Fatal(got)
	}
}

func TestSavedProfileComparison(t *testing.T) {
	p := testMatrixCapture(t, "9", "analyze_x")
	c, err := compareProfiles(p, p, true)
	if err != nil {
		t.Fatal(err)
	}
	rows := savedRows(t, inspectSaved(t, "profile", savedJSON(t, c), 0, "--optimizer-versions=9"))
	if len(rows) != 2 || *rows[0].Operators[0].PlanNode != 1 || rows[0].Seeks != nil {
		t.Fatal(rows)
	}
	c.Baseline.RenderedTree = "| ID | Operator |\n| *2 | +[Input]Merge Join<Row> (raw-failure) |\nPredicates(identified by ID):\n 2: Condition: x='lit|eral'\n    Residual Condition: test\nID 2 CPU 1 msecs"
	c.CaseID = "a`\n|b"
	input := savedJSON(t, c)
	if got := inspectSaved(t, "profile", input, 0); strings.Contains(got, "lit|eral") || !strings.Contains(got, "Merge Join") {
		t.Fatal(got)
	}
	md := inspectSaved(t, "profile", input, 0, "--include-predicates", "--output=markdown")
	if !strings.Contains(md, "lit\\|eral") || !strings.Contains(md, "a`\\n\\|b") || !strings.Contains(md, "Residual Condition") || strings.Contains(md, "ID 2 CPU") {
		t.Fatal(md)
	}
	if got := inspectSaved(t, "profile", strings.Replace(input, " 2: Condition", " 7: Condition", 1), 1); got != "" {
		t.Fatal(got)
	}
	// Older reports have no scan_count, full_scans or distributed_cross_apply.
	var doc map[string]any
	if err := json.Unmarshal([]byte(input), &doc); err != nil {
		t.Fatal(err)
	}
	for _, side := range []string{"baseline", "candidate"} {
		counts := doc[side].(map[string]any)["operator_counts"].(map[string]any)
		for _, name := range []string{"scan_count", "full_scans", "distributed_cross_apply"} {
			delete(counts, name)
		}
	}
	legacy := savedJSON(t, doc)
	if got := inspectSaved(t, "profile", legacy, 0); strings.Contains(got, `"scan_count"`) || strings.Contains(got, `"distributed_cross_apply"`) {
		t.Fatal(got)
	}
	inspectSaved(t, "profile", exampleProfile, 1, "--target=lookup")
}

func TestSavedMatrixSchedule(t *testing.T) {
	m := savedProfileMatrix(t, nil, "")
	type sample struct {
		Round   int            `json:"round"`
		First   string         `json:"first"`
		Metrics profileMetrics `json:"metrics"`
	}
	type scheduled struct {
		optimizerMatrixRow
		Schedule profileSchedule    `json:"schedule"`
		Samples  []sample           `json:"samples"`
		Summary  profileSideSummary `json:"summary"`
		Variant  string             `json:"variant"`
	}
	var rows []scheduled
	for _, cell := range m.Rows {
		p := testMatrixCapture(t, cell.Requested, "")
		first := p.metrics()
		first.SQLSHA256, first.PlanNodesSHA256 = cell.SQLSHA256, cell.PlanNodesSHA256
		first.Scans[0].Scan = cell.Scans[0]
		second := first
		second.RowsScanned = structpb.NewStringValue("5")
		summary := summarizeProfileSamples([]profileSample{{Baseline: first}, {Baseline: second}})
		rows = append(rows, scheduled{cell, profileSchedule{Repeat: 2, Order: profileAlternatingOrder}, []sample{{1, "baseline", first}, {2, "candidate", second}}, summary.Baseline, "shape"})
	}
	doc := map[string]any{"version": "v1alpha1", "mode": "optimizer_matrix", "comparisons": []any{}, "optimizer_matrix": map[string]any{"rows": rows, "complete": true, "version_mismatches": 0, "versions": m.Versions}}
	got := savedRows(t, inspectSaved(t, "profile", savedJSON(t, doc), 0, "--optimizer-versions=4"))
	if len(got) != 8 || got[0].Round != 1 || got[1].Round != 2 || got[0].VersusFirst == nil || got[1].VersusFirst != nil || got[1].First != "candidate" || got[1].Variant != "shape" || metricText(got[1].RowsScanned) != "5" {
		t.Fatal(got)
	}
	if got[0].Summary == nil || got[0].Summary.RowsScanned.Valid != 2 || got[1].Summary != nil {
		t.Fatal(got)
	}
	rows[0].Summary.RowsScanned.Valid = 0
	if out := inspectSaved(t, "profile", savedJSON(t, doc), 1, "--optimizer-versions=4"); out != "" {
		t.Fatal(out)
	}
	rows[0].Summary.RowsScanned.Valid = 2
	rows[0].Samples[1].Round = 1
	if out := inspectSaved(t, "profile", savedJSON(t, doc), 1); out != "" {
		t.Fatal(out)
	}
}

func TestSavedProfilePhasesAndRounds(t *testing.T) {
	a, b := testMatrixCapture(t, "9", "analyze_x"), testMatrixCapture(t, "9", "analyze_y")
	c, err := compareProfiles(a, a, false)
	if err != nil {
		t.Fatal(err)
	}
	next, err := compareProfiles(a, b, false)
	if err != nil {
		t.Fatal(err)
	}
	doc := profileBatchComparison{Version: "v1alpha1", Mode: "ddl_phases", Comparisons: []profileComparison{}, DDLPhases: &profilePhaseReport{Complete: true, Phases: []profilePhase{
		{Kind: "baseline", Status: "ok", Package: "analyze_x", Comparisons: []profileComparison{c}},
		{Kind: "additive_ddl", Number: 1, Status: "ok", Package: "analyze_y", Statements: 1, Confirmed: 1, Comparisons: []profileComparison{next}},
	}}}
	rows := savedRows(t, inspectSaved(t, "profile", savedJSON(t, doc), 0))
	if len(rows) != 4 || rows[2].Package != "analyze_x" || rows[3].Package != "analyze_y" {
		t.Fatal(rows)
	}
	doc.DDLPhases.Phases[1].Status = "comparison_failed"
	doc.DDLPhases.Phases[1].Comparisons = nil
	doc.DDLPhases.Complete = false
	if got := inspectSaved(t, "profile", savedJSON(t, doc), 1); !strings.Contains(got, "comparison_failed") || !strings.Contains(got, "lookup") {
		t.Fatal(got)
	}
	c.Samples = []profileSample{{Round: 1, First: "baseline", OrderedEqual: c.OrderedEqual, Baseline: c.Baseline, Candidate: c.Candidate}, {Round: 2, First: "candidate", OrderedEqual: new(false), Baseline: c.Baseline, Candidate: c.Candidate}}
	c.SampleSummary = summarizeProfileSamples(c.Samples)
	doc = profileBatchComparison{Version: "v1alpha1", Schedule: &profileSchedule{Repeat: 2, Order: profileAlternatingOrder}, Comparisons: []profileComparison{c}}
	if got := savedRows(t, inspectSaved(t, "profile", savedJSON(t, doc), 0)); len(got) != 4 || got[2].Round != 2 {
		t.Fatal(got)
	}
	doc.Comparisons[0].RowPolicy = &profileRowPolicy{Mode: "ordered"}
	if got := inspectSaved(t, "profile", savedJSON(t, doc), 1); !strings.Contains(got, "order mismatch") {
		t.Fatal(got)
	}
}

func TestSavedProfileRewrites(t *testing.T) {
	in, err := readProfileRewrites([]byte(rewriteWorkload), false)
	if err != nil {
		t.Fatal(err)
	}
	run := func(bad bool) *rewriteReport {
		n := 0
		res, err := in.capture(t.Context(), profileCaptureTarget{}, false, func(sql string) (*loadedProfile, error) {
			n++
			p := testMatrixCapture(t, "9", "analyze_x")
			p.Capture.SQL = sql
			if bad && n == 4 {
				p.Result.Rows = nil
			}
			return p, nil
		})
		if err != nil || n != 4 {
			t.Fatal(n, err)
		}
		return res
	}
	doc := profileBatchComparison{Version: "v1alpha1", Mode: "rewrites", Rewrites: run(false)}
	good := savedJSON(t, doc)
	rows := savedRows(t, inspectSaved(t, "profile", good, 0, "--optimizer-versions", "9", "--target", "lookup"))
	if len(rows) != 4 || rows[0].Side != "baseline" || rows[1].Side != "baseline_repeat" || rows[1].RewriteMatches == nil || !*rows[1].RewriteMatches || rows[2].Variant != in.names[0] || rows[3].SameOptimizer == nil || !*rows[3].SameOptimizer || rows[2].VersusBaseline != nil {
		t.Fatal(rows)
	}
	if md := inspectSaved(t, "profile", good, 0, "--output", "markdown"); !strings.Contains(md, "Recorded rewrite checks") {
		t.Fatal(md)
	}
	doc.Rewrites.Variants[1].OrderedEqual = new(false)
	inspectSaved(t, "profile", savedJSON(t, doc), 1)
	doc.Rewrites = run(true)
	if bad := inspectSaved(t, "profile", savedJSON(t, doc), 1); !strings.Contains(bad, "rewrite baseline or variant check") {
		t.Fatal(bad)
	}
	doc.Rewrites = run(false)
	doc.Rewrites.Variants[1].Name = doc.Rewrites.Variants[0].Name
	inspectSaved(t, "profile", savedJSON(t, doc), 1)
}

func TestSavedRepeatedAxes(t *testing.T) {
	probe := func(sql, pkg string) *loadedProfile {
		p := testMatrixCapture(t, "9", pkg)
		p.Capture.SQL = sql
		return p
	}
	before, after := "analyze_x", "analyze_y"
	control := probe("SELECT Id FROM T", before)
	other := "SELECT Id FROM T ORDER BY Id"
	cell := func(axis string, p *loadedProfile) profileComparison {
		c, err := compareProfiles(control, p, false)
		if err != nil {
			t.Fatal(err)
		}
		c.Axis, c.InputPair, c.Variant = axis, 1, "sorted"
		for i, first := range []string{"baseline", "candidate"} {
			if axis != "sql_only" {
				first = ""
			}
			c.Samples = append(c.Samples, profileSample{Round: i + 1, First: first, OrderedEqual: c.OrderedEqual, Baseline: c.Baseline, Candidate: c.Candidate})
		}
		c.SampleSummary = summarizeProfileSamples(c.Samples)
		if axis != "sql_only" {
			c.SampleSummary.TimingOverlap = profileTimingOverlap{}
			c.SampleSummary.TimingOverlapOmitted = "reused_baseline"
		}
		return c
	}
	sched := &profileSchedule{Repeat: 2, Order: profileAlternatingOrder}
	build := func() profileBatchComparison {
		return profileBatchComparison{Version: "v1alpha1", Mode: "ddl_phases", DDLPhases: &profilePhaseReport{Complete: true, Phases: []profilePhase{
			{Kind: "baseline", Status: "ok", Package: before, Schedule: sched, Comparisons: []profileComparison{cell("sql_only", probe(other, before))}},
			{Number: 1, Kind: "additive_ddl", Status: "ok", Statements: 1, Confirmed: 1, Package: after, Schedule: sched, Comparisons: []profileComparison{
				cell("ddl_only", probe(control.Capture.SQL, after)), cell("sql_and_ddl", probe(other, after)),
			}},
		}}}
	}
	if rows := savedRows(t, inspectSaved(t, "profile", savedJSON(t, build()), 0)); len(rows) != 12 || rows[11].Variant != "sorted" || rows[11].Reused || !rows[10].Reused || rows[8].Summary == nil || rows[8].Summary.RowsScanned.Valid != 2 {
		t.Fatal(rows)
	}
	if md := inspectSaved(t, "profile", savedJSON(t, build()), 0, "--output", "markdown"); !strings.Contains(md, "CPU (ms)") || !strings.Contains(md, "(replayed)") {
		t.Fatal(md)
	}
	for name, mutate := range map[string]func([]profilePhase){
		"control SQL": func(p []profilePhase) { p[1].Comparisons[0] = cell("ddl_only", probe(other, after)) },
		"other SQL":   func(p []profilePhase) { p[1].Comparisons[1] = cell("sql_and_ddl", probe(control.Capture.SQL, after)) },
		"warmup": func(p []profilePhase) {
			p[1].Schedule = &profileSchedule{Warmup: 1, Repeat: 2, Order: profileAlternatingOrder}
		},
		"replay": func(p []profilePhase) { p[1].Comparisons[0].Samples[1].Baseline.RenderedTree = "invalid" },
		"version drift": func(p []profilePhase) {
			for i := range p {
				for j := range p[i].Comparisons {
					s := &p[i].Comparisons[j].Samples[1]
					s.Baseline.OptimizerVersion = structpb.NewStringValue("4")
					s.Candidate.OptimizerVersion = structpb.NewStringValue("4")
				}
			}
		},
		"physical total": func(p []profilePhase) { p[0].Comparisons[0].Baseline.OperatorCounts.ScanCount++ },
	} {
		t.Run(name, func(t *testing.T) {
			doc := build()
			mutate(doc.DDLPhases.Phases)
			inspectSaved(t, "profile", savedJSON(t, doc), 1)
		})
	}
}

func TestSavedOperatorTitles(t *testing.T) {
	tree := `|  1 | +- Unit Relation <Row> |
|  3 | +- [Scalar] Array Subquery |
|  5 |    +- [Scalar] Scalar Subquery |
|  6 |       +- Compute Struct (private-a) |
| *7 |          +- Index Scan on Ix <Row> |
|  9 |             +- unknown-secret (raw-failure) |
| 10 | +- Apply Mutations <Row> |
| 11 | +- Union Input <Batch> |
| 12 | +- Push Broadcast Hash Join Semi Apply |
| 13 | +- Push Broadcast Hash Join Anti Semi Apply |
| 14 | +- Push Broadcast Hash Join Outer Apply |
| 15 | +- Apply Future Wrapper <Row> |
| 16 | +- Hash Join Wrapper (raw-failure) |
Predicates(identified by ID):
 7: Seek Condition: $Id = 'private-a'
`
	for _, expose := range []bool{false, true} {
		ops, err := savedOperators(tree, expose)
		if err != nil || len(ops) != 13 {
			t.Fatal(err, ops)
		}
		for i, want := range []string{"Unit Relation", "Array Subquery", "Scalar Subquery", "Compute Struct", "Index Scan", "", "Apply Mutations", "Union Input", "Push Broadcast Hash Join Semi Apply", "Push Broadcast Hash Join Anti Semi Apply", "Push Broadcast Hash Join Outer Apply", "", ""} {
			if ops[i].Name != want {
				t.Fatalf("name %d: got %q, want %q", i, ops[i].Name, want)
			}
		}
		shown := savedJSON(t, ops)
		if strings.Contains(shown, "unknown-secret") || strings.Contains(shown, "raw-failure") || strings.Contains(shown, "private-a") != expose {
			t.Fatal(shown)
		}
	}
}

func TestSavedJoinAndScanCounts(t *testing.T) {
	names := map[string]int{"Distributed Cross Apply": 1, "Distributed Outer Apply": 1, "Cross Apply": 1, "Push Broadcast Hash Join Semi Apply": 1, "Apply Mutations": 1}
	counts := savedCounts{"by_display_name": names, "apply_join": 1, "distributed_cross_apply": 2, "push_broadcast_hash_join": 1, "batch_scan": 0, "index_scan": 0, "table_scan": 0}
	show := func() string {
		t.Helper()
		var out bytes.Buffer
		report := savedInspection{Source: "plan_report", Rows: []savedRow{{Counts: counts}}}
		if err := report.markdown(&out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if md := show(); strings.Contains(md, "Display names |") || strings.Contains(md, "Cross Apply") || !strings.Contains(md, "apply_join=1, distributed_cross_apply=2, push_broadcast_hash_join=1") || !strings.Contains(md, "batch_scan=0, index_scan=0, table_scan=0") {
		t.Fatal(md)
	}
	// Historical reports counted Distributed Cross Apply literally, so
	// the original total can exclude Distributed Outer Apply even at zero.
	counts["distributed_cross_apply"] = 1
	if md := show(); !strings.Contains(md, "| 1 | `distributed_cross_apply=1` | `Distributed Cross Apply=1, Distributed Outer Apply=1` |") ||
		strings.Contains(md, "distributed_cross_apply=2") || strings.Contains(md, "Mutations") {
		t.Fatal(md)
	}
	delete(names, "Distributed Cross Apply")
	counts["distributed_cross_apply"] = 0
	if md := show(); !strings.Contains(md, "| 1 | `distributed_cross_apply=0` | `Distributed Outer Apply=1` |") ||
		strings.Contains(md, "distributed_cross_apply=1") {
		t.Fatal(md)
	}
	delete(counts, "distributed_cross_apply")
	names["Future Hash Join"] = 2
	if md := show(); !strings.Contains(md, "| 1 | - | `Distributed Outer Apply=1` |") ||
		!strings.Contains(md, "| 1 | - | `Future Hash Join=2` |") ||
		strings.Contains(md, "hash_join=2") || strings.Contains(md, "Mutations") {
		t.Fatal(md)
	}
	counts = savedCounts{"by_display_name": map[string]int{"Apply Mutations": 1}, "sort_limit": 0}
	if md := show(); strings.Contains(md, "Mutations") || !strings.Contains(md, "none recorded") {
		t.Fatal(md)
	}
}

func TestSavedFailedWarmupHasNoMeasurement(t *testing.T) {
	m := newOptimizerMatrix(optimizerVersions{"9", "4"})
	pair := preparedProfilePair{profileWorkloadPair: profileWorkloadPair{CaseID: "lookup", Baseline: "a", Candidate: "b"}}
	capture := func(sql, _ string, o *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error) {
		p := testMatrixCapture(t, o.OptimizerVersion, o.OptimizerStatisticsPackage)
		p.Capture.SQL = sql
		if sql == "b" {
			p.Result.Rows = p.Result.Rows[:1]
		}
		return p, nil
	}
	run := profileMatrixRun{schedule: &profileSchedule{Warmup: 1, Repeat: 2, Order: profileAlternatingOrder}}
	if err := m.capturePair(t.Context(), 1, pair, "analyze_example", capture, nil, run); err != nil {
		t.Fatal(err)
	}
	if m.Rows[1].Status != "comparison_error" || m.Rows[1].EffectivePackage != nil {
		t.Fatal(m.Rows[1])
	}
	doc := profileBatchComparison{Version: "v1alpha1", Mode: optimizerMatrixMode, OptimizerMatrix: m, Comparisons: []profileComparison{}}
	got := inspectSaved(t, "profile", savedJSON(t, doc), 1)
	if !strings.Contains(got, "failed observations") || strings.Contains(got, "package mismatch") {
		t.Fatalf("issues from a discarded warmup: %.280s", got)
	}
	var view savedInspection
	if err := json.Unmarshal([]byte(got), &view); err != nil || view.Complete || len(view.Rows) != 6 {
		t.Fatal(err, view)
	}
	for _, row := range view.Rows {
		if row.Side == "candidate" && (row.ReportingScans != nil || row.ResultRows != nil || row.EffectivePackage != nil) {
			t.Fatal(row)
		}
	}
}

func TestSavedUnsupportedMatrix(t *testing.T) {
	for _, mode := range []string{profileFixtureMatrixMode, profileSchemaMatrixMode} {
		var out, diag bytes.Buffer
		code := Inspect("profile", []string{"--input", "-"}, strings.NewReader(`{"version":"v1alpha1","mode":"`+mode+`"}`), &out, &diag)
		if code != 1 || out.Len() != 0 || !strings.Contains(diag.String(), mode) {
			t.Fatalf("status %d: %s", code, diag.String())
		}
	}
}
