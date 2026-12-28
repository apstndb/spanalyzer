package querycli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/protobuf/types/known/structpb"
)

// No runtime should be contacted. Reach workload validation only after
// checking that the two flags can safely share a seeded fixture.
func TestProfileAxisMatrixFlags(t *testing.T) {
	d := t.TempDir()
	ddl := filepath.Join(d, "add.sql")
	writeTestFile(t, ddl, "CREATE INDEX ByScore ON Scores(Score)")
	fixture := filepath.Join(d, "fixture.json")
	writeTestFile(t, fixture, `{"version":"v1alpha1","ddl":["CREATE TABLE Scores(Id INT64, Score INT64) PRIMARY KEY(Id)"],"seed":["INSERT INTO Scores(Id,Score) VALUES (1,2)"],"seed_check":{"sql":"SELECT Id FROM Scores"},"analyze":true}`)
	pairs := filepath.Join(d, "pairs.json")
	writeTestFile(t, pairs, `{"version":"v1alpha1","pairs":[{"case_id":"read","baseline_sql":"SELECT Id FROM Scores","candidate_sql":"@{OPTIMIZER_VERSION=5} SELECT Id FROM Scores","bindings":{}}]}`)
	base := []string{"--fixture", fixture, "--capture", pairs, "--optimizer-versions", "9,4", "--phase-ddl", ddl}
	t.Setenv(profileStatisticsPackageEnv, "")
	t.Setenv(profileOptimizerEnv, "ignored version")
	for _, tc := range []struct {
		extra []string
		want  string
	}{
		{[]string{"--compare-axes", "--phase-wait=0", "--fixture-timeout=5m", "--measurement-purpose=correctness", "--equivalence-mode=ordered", "--output=markdown"}, "version_hint"},
		{nil, "--phase-ddl"},
		{[]string{"--compare-axes=false"}, "--phase-ddl"},
		{[]string{"--compare-axes", "--optimizer-version=9"}, "--optimizer-version"},
		{[]string{"--compare-axes", "--optimizer-statistics-package=latest"}, "--optimizer-statistics-package"},
		{[]string{"--compare-axes", "--database=external"}, "--database"},
		{[]string{"--compare-axes", "--include-rendered-tree"}, "version_hint"},
		{[]string{"--compare-axes", "--warmup=1", "--repeat=2"}, "version_hint"},
		{[]string{"--compare-axes", "--phase-ddl", ddl}, "--compare-axes"},
	} {
		var out bytes.Buffer
		err := runProfileCompare("profile compare", append(base, tc.extra...), &out, io.Discard)
		if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
			t.Errorf("extra=%v: got %v stdout %q, want %s", tc.extra, err, out.String(), tc.want)
		}
	}
}

// Both pairs have the same label. Versions return the same multiset in
// different orders, so a cross-wired reference is observable in Ordered.
func TestProfileAxisMatrix(t *testing.T) {
	a := &profileMatrixAxes{anchors: make(map[axisAnchor]*loadedProfile)}
	phases := &profilePhaseReport{Complete: true}
	calls := 0
	for phase, pkg := range []string{"analyze_x", "analyze_y"} {
		a.phase = phase
		m := newOptimizerMatrix(optimizerVersions{"9", "4"})
		for n := 1; n <= 2; n++ {
			pair := preparedProfilePair{profileWorkloadPair: profileWorkloadPair{CaseID: "a|b", Baseline: "first", Candidate: "second", CandidateExecution: "replacement"}}
			capture := func(sql, exec string, o *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error) {
				if o.OptimizerStatisticsPackage != pkg || o.OptimizerVersion != m.Versions[(calls/2)%2] ||
					sql != []string{"first", "second"}[calls%2] || exec != []string{"", "replacement"}[calls%2] {
					t.Fatalf("call %d %q %q: %v", calls, sql, exec, o)
				}
				p := testMatrixCapture(t, o.OptimizerVersion, pkg)
				p.Result.Stats.QueryStats.Fields["rows_scanned"] = structpb.NewNumberValue(float64(calls))
				if n == 2 {
					p.Result.Rows[1].Values[0] = structpb.NewStringValue("other")
				}
				if o.OptimizerVersion == "4" {
					p.Result.Rows[0], p.Result.Rows[2] = p.Result.Rows[2], p.Result.Rows[0]
				}
				calls++
				return p, nil
			}
			if err := m.capturePair(t.Context(), n, pair, pkg, capture, newProfileOptimizerObserver(profileOptimizerRequest{}), profileMatrixRun{axes: a}); err != nil {
				t.Fatal(err)
			}
		}
		p := profilePhase{Number: phase, Status: "ok"}
		if err := p.acceptMatrix(profileBatchComparison{OptimizerMatrix: m}); err != nil || !m.Complete || len(m.Rows) != 8 {
			t.Fatalf("phase %d: %v %+v", phase, err, p)
		}
		phases.Phases = append(phases.Phases, p)
		for i, r := range m.Rows {
			if r.Axis != []string{"baseline", "sql_only", "ddl_only", "sql_and_ddl"}[2*phase+i%2] || r.PairNumber != i/4+1 ||
				(r.VersusFirst != nil) != (i%4 >= 2) || (r.VersusBaseline != nil) != (i%2 == 1) || (r.VersusPhaseZero != nil) != (phase == 1) {
				t.Fatalf("phase %d row %d: %+v", phase, i, r)
			}
			for _, check := range r.checks() {
				if check != nil && (check.Equal == nil || !*check.Equal || check.Ordered == nil || *check.Ordered != (check != r.VersusFirst)) {
					t.Fatalf("phase %d row %d: %+v", phase, i, check)
				}
			}
		}
	}
	if calls != 16 || len(a.anchors) != 0 {
		t.Fatalf("calls %d, remaining anchors %d", calls, len(a.anchors))
	}
	var buf bytes.Buffer
	if err := writeProfileExcerpt(&buf, profileBatchComparison{DDLPhases: phases}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"| 1 | `a\\|b` | `9` | `0` | `1` | `8` | `9` |", "| 2 | `a\\|b` | `4` | `6` | `7` | `14` | `15` |", "phase 1", "sql_and_ddl", "requested 9 / effective 9"} {
		if !strings.Contains(buf.String(), s) {
			t.Errorf("missing %q in %s", s, buf.String())
		}
	}
	if strings.Count(buf.String(), "requested ") != 16 {
		t.Fatalf("wrong number of observations: %s", buf.String())
	}
}

func TestProfileAxisMatrixRejectsIncomparableCells(t *testing.T) {
	for _, tc := range []struct{ defect, reason string }{
		{"downgrade", "optimizer_mismatch"}, {"absent", "optimizer_mismatch"}, {"package", "statistics_package_mismatch"},
		{"restart", "partial_statistics"}, {"read", "capture_error"}, {"rows", "result_multiset"}, {"order", "result_order"}, {"missing", "missing_baseline"},
		{"column", "unordered_array_column_missing"},
	} {
		t.Run(tc.defect, func(t *testing.T) {
			a := &profileMatrixAxes{phase: 1, anchors: make(map[axisAnchor]*loadedProfile)}
			m := newOptimizerMatrix(optimizerVersions{"5", "9"})
			for _, v := range m.Versions {
				if tc.defect != "missing" || v != "5" {
					ref := testMatrixCapture(t, v, "analyze_a")
					ref.rowPolicy = &profileRowPolicy{Mode: "ordered"}
					a.anchors[axisAnchor{2, v}] = ref
				}
			}
			pair := preparedProfilePair{rowPolicy: &profileRowPolicy{Mode: "ordered"}, profileWorkloadPair: profileWorkloadPair{CaseID: "item", Baseline: "left", Candidate: "right"}}
			if tc.defect == "column" {
				pair.rowPolicy.Columns = []string{"NotInResult"}
			}
			capture := func(sql, _ string, o *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error) {
				p := testMatrixCapture(t, o.OptimizerVersion, o.OptimizerStatisticsPackage)
				// In the rows case both sides drift together after DDL.
				if o.OptimizerVersion != "5" || (sql != "left" && tc.defect != "rows") {
					return p, nil
				}
				fields := p.Result.Stats.QueryStats.Fields
				switch tc.defect {
				case "downgrade":
					fields["optimizer_version"] = structpb.NewNumberValue(4)
				case "absent":
					delete(fields, "optimizer_version")
				case "package":
					fields["optimizer_statistics_package"] = structpb.NewStringValue("analyze_a")
				case "restart":
					fields["statistics_since_last_restart"] = structpb.NewBoolValue(true)
				case "read":
					return nil, errors.New("private error text")
				case "rows":
					p.Result.Rows[1].Values[0] = structpb.NewStringValue("private-b")
				case "order":
					p.Result.Rows[0], p.Result.Rows[2] = p.Result.Rows[2], p.Result.Rows[0]
				}
				return p, nil
			}
			if err := m.capturePair(t.Context(), 2, pair, "analyze_b", capture, newProfileOptimizerObserver(profileOptimizerRequest{}), profileMatrixRun{axes: a}); err != nil {
				t.Fatal(err)
			}
			p := profilePhase{Number: 1}
			err := p.acceptMatrix(profileBatchComparison{OptimizerMatrix: m})
			if err == nil {
				t.Fatal("accepted invalid phase")
			}
			p.fail("comparison_failed", err)
			lastStatus := "ok"
			if tc.defect == "column" {
				lastStatus = "comparison_error"
			}
			if tc.defect == "rows" {
				// Both sides of the second version differ from the first version.
				lastStatus = "result_mismatch"
			}
			if m.Complete || len(m.Rows) != 4 || m.Rows[3].Status != lastStatus || p.FailedPair != 2 || p.FailedAxis != "ddl_only" || p.FailedVersion != "5" || p.ComparisonReason != tc.reason {
				t.Fatalf("phase %+v, want %q and %q", p, tc.reason, lastStatus)
			}
			if tc.defect == "rows" {
				right := m.Rows[1]
				if right.VersusBaseline == nil || right.VersusBaseline.Equal == nil || !*right.VersusBaseline.Equal ||
					right.VersusPhaseZero == nil || right.VersusPhaseZero.Reason != "result_multiset" {
					t.Fatalf("missed shared drift: %+v", right)
				}
			}
			if tc.defect == "downgrade" && (m.VersionMismatches != 1 || *m.Rows[0].Effective != "4") {
				t.Fatal("lost version drift")
			}
			var buf bytes.Buffer
			report := profileBatchComparison{DDLPhases: &profilePhaseReport{Phases: []profilePhase{{}, p}}}
			if err := writeProfileExcerpt(&buf, report); err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(report)
			if err != nil || bytes.Contains(data, []byte("private")) || strings.Contains(buf.String(), "private") || !strings.Contains(buf.String(), tc.reason) || strings.Contains(buf.String(), "## Rows scanned by optimizer version") {
				t.Fatalf("%v: %s", err, buf.String())
			}
		})
	}
}

func TestProfileAxisMatrixStopsBeforeDDL(t *testing.T) {
	plan := profilePhasePlan{compareAxes: true, steps: []profileSchemaDDL{{}, {digest: "add", statements: []string{"CREATE INDEX ByScore ON Scores(Score)"}}}}
	report, err := plan.run(t.Context(), nil, profilePhaseOps{
		apply:   func(string) error { t.Fatal("applied DDL after failed baseline"); return nil },
		analyze: func() (string, error) { return "analyze_one", nil },
		seed:    func() (*profileSeedCheckReceipt, error) { return &profileSeedCheckReceipt{}, nil },
		verify:  func(*profileSeedCheckReceipt) error { return nil },
		capture: func(p *profilePhase, _ []string) error {
			m := newOptimizerMatrix(optimizerVersions{"5", "9"})
			m.add(optimizerMatrixRow{PairNumber: 1, Axis: "baseline", Requested: "5", Status: "optimizer_mismatch"})
			return p.acceptMatrix(profileBatchComparison{OptimizerMatrix: m})
		},
	})
	if err != nil || report == nil || report.Complete || report.Phases[0].Status != "comparison_failed" ||
		report.Phases[0].FailedVersion != "5" || !report.Phases[0].SeedCheck.UnchangedAfterWorkload || report.Phases[1].Status != "not_run" {
		t.Fatalf("phases: %+v, %v", report, err)
	}
}
