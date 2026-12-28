package querycli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestPhaseBatchRequiresExplicitWorkloads(t *testing.T) {
	dir := t.TempDir()
	batch := filepath.Join(dir, "batch.json")
	sql := func(v int) string {
		return fmt.Sprintf(`{"version":"v1alpha1","pairs":[{"case_id":"repeated","baseline_sql":"SELECT %d","candidate_sql":"SELECT %d","bindings":{}}]}`, v, v)
	}
	writeTestFile(t, filepath.Join(dir, "a.json"), sql(1))
	writeTestFile(t, filepath.Join(dir, "b.json"), sql(2))
	writeTestFile(t, filepath.Join(dir, "write.json"), strings.ReplaceAll(sql(1), "SELECT 1", "DELETE FROM T WHERE TRUE"))
	writeTestFile(t, batch, `{"version":"v1alpha1","workloads":["b.json","a.json","b.json"]}`)
	pairs, err := readPhaseBatch(batch)
	if err != nil || len(pairs) != 3 {
		t.Fatalf("load relative batch: %v %d", err, len(pairs))
	}
	for i, v := range []int{2, 1, 2} {
		if pairs[i].Baseline != fmt.Sprintf("SELECT %d", v) || pairs[i].CaseID != "repeated" {
			t.Errorf("wrong pair %d: %+v", i, pairs[i])
		}
	}
	for _, data := range []string{
		`{"version":"v1alpha1","pairs":[{"baseline":"a.json","candidate":"b.json"}]}`,
		`{"version":"v1alpha1","workloads":["a.json"],"pairs":[]}`,
		`{"version":"v1alpha1","workloads":["a.json","write.json"]}`,
		`{"version":"v1alpha1","workloads":["a.json","missing"]}`,
		`{"version":"v1alpha1","workloads":[" "]}`,
		`{"version":"v1alpha1","workloads":[]}`,
		`{"version":"v1alpha1","workloads":["b.json"],"workloads":["a.json"]}`,
		`{"version":"v1alpha1","workloads":["a.json"]} {}`,
	} {
		writeTestFile(t, batch, data)
		if got, err := readPhaseBatch(batch); err == nil || got != nil {
			t.Errorf("accepted invalid batch %s", data)
		}
	}
}

func TestPhaseRewriteAndBatchFlags(t *testing.T) {
	dir := t.TempDir()
	add := filepath.Join(dir, "add.sql")
	fixture := filepath.Join(dir, "seed.json")
	rew := filepath.Join(dir, "rew.json")
	batch := filepath.Join(dir, "batch.json")
	writeTestFile(t, add, "CREATE INDEX ByScore ON Scores(Score)")
	writeTestFile(t, fixture, `{"version":"v1alpha1","ddl":["CREATE TABLE Scores(Id INT64, Score INT64) PRIMARY KEY(Id)"],"seed":["INSERT INTO Scores(Id,Score) VALUES (1,2)"],"seed_check":{"sql":"SELECT Id FROM Scores"},"analyze":true}`)
	writeTestFile(t, rew, `{"version":"v1alpha1","case_id":"score","comparison":"ordered","baseline_sql":"SELECT Id FROM Scores","bindings":{},"variants":[{"name":"fast","sql":"@{OPTIMIZER_VERSION=5} SELECT Id FROM Scores"}]}`)
	writeTestFile(t, batch, `{"version":"v1alpha1","workloads":["absent.json"]}`)
	base := []string{"--phase-ddl", add, "--fixture", fixture, "--warmup=1", "--repeat=2"}
	t.Setenv(profileStatisticsPackageEnv, "")
	t.Setenv(profileOptimizerEnv, "")
	for _, tc := range []struct {
		extra []string
		want  string
	}{
		{[]string{"--batch", batch}, "--batch workload 1"},
		{[]string{"--batch", batch, "--compare-axes", "--optimizer-versions=4,9"}, "--batch workload 1"},
		{[]string{"--rewrites", rew, "--compare-axes", "--optimizer-versions=4,9", "--include-rendered-tree"}, "version_hint"},
		{[]string{"--rewrites", rew, "--include-diff-values"}, "--include-diff-values"},
		{[]string{"--rewrites", rew, "--equivalence-mode=multiset"}, "conflicts"},
		{[]string{"--rewrites", rew, "--batch", batch}, "exactly one"},
		{[]string{"--rewrites", rew, "--capture="}, "exactly one"},
		{[]string{"--capture", rew, "--batch", batch}, "exactly one"},
		{[]string{"--batch", batch, "--repeat=0"}, "--repeat"},
	} {
		var out bytes.Buffer
		err := runProfileCompare("profile compare", append(slices.Clone(base), tc.extra...), &out, io.Discard)
		if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
			t.Errorf("flags %v got %v, want %q", tc.extra, err, tc.want)
		}
	}
}

func TestPhaseAxesScheduledReplay(t *testing.T) {
	a, b, c := &loadedProfile{}, &loadedProfile{}, &loadedProfile{}
	original := &profileBaselineRecording{profiles: [][]*loadedProfile{{a, b, c}}}
	pairs, replay, err := expandAxesReplay([]preparedProfilePair{{variant: "rewrite", profileWorkloadPair: profileWorkloadPair{Baseline: "left", Candidate: "right"}}}, original)
	if err != nil || len(pairs) != 2 || pairs[0].Candidate != "left" || pairs[1].Candidate != "right" || pairs[0].variant != "rewrite" || pairs[1].variant != "rewrite" {
		t.Fatal("expanded pairs", pairs, err)
	}
	if err := replay.start(2); err != nil {
		t.Fatal(err)
	}
	for i := range pairs {
		for _, want := range original.profiles[0] {
			if got, err := replay.next(i); err != nil || got != want {
				t.Fatal("missing or shared cursor", i, err)
			}
		}
		if err := replay.finish(i); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPhaseMatrixSchedule(t *testing.T) {
	axes := &profileMatrixAxes{anchors: make(map[axisAnchor]*loadedProfile)}
	schedule := &profileSchedule{Warmup: 1, Repeat: 3, Order: profileAlternatingOrder}
	run := profileMatrixRun{schedule: schedule, axes: axes, tree: true}
	pair := preparedProfilePair{variant: "fast|read", rowPolicy: &profileRowPolicy{Mode: "ordered"}, profileWorkloadPair: profileWorkloadPair{CaseID: "repeat", Baseline: "L", Candidate: "R"}}
	var phases profilePhaseReport
	for n, pkg := range []string{"analyze_x", "analyze_y"} {
		axes.phase = n
		m := newOptimizerMatrix(optimizerVersions{"4", "9"})
		var order strings.Builder
		observe := func(sql, execution string, o *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error) {
			if o.OptimizerStatisticsPackage != pkg || o.OptimizerVersion != m.Versions[order.Len()/8] {
				t.Fatalf("options %v", o)
			}
			order.WriteString(sql)
			p := testMatrixCapture(t, o.OptimizerVersion, pkg)
			p.Capture.SQL = sql
			fields := p.Result.Stats.QueryStats.Fields
			fields["rows_scanned"] = structpb.NewNumberValue(float64(order.Len()))
			fields["cpu_time"] = structpb.NewStringValue(fmt.Sprintf("%d msecs", order.Len()))
			return p, nil
		}
		if err := m.capturePair(t.Context(), 1, pair, pkg, observe, newProfileOptimizerObserver(profileOptimizerRequest{}), run); err != nil {
			t.Fatal(err)
		}
		if order.String() != strings.Repeat("LRLRRLLR", 2) || len(m.Rows) != 4 || !m.Complete {
			t.Fatalf("bad schedule %s %+v", order.String(), m)
		}
		for i, r := range m.Rows {
			if r.Variant != pair.variant || r.Schedule != schedule || r.RenderedTree == "" || r.Summary == nil || len(r.Samples) != 3 || r.Summary.CPUTimeMS.Valid != 3 || r.Summary.RowsScanned.Valid != 3 {
				t.Fatalf("row %d: %+v", i, r)
			}
			if (r.VersusPhaseZero != nil) != (n > 0) || (r.VersusBaseline != nil) != (i%2 == 1) || (r.VersusFirst != nil) != (i > 1) {
				t.Errorf("missing anchor %d", i)
			}
			want := []int{3, 6, 7}
			if i%2 == 1 {
				want = []int{4, 5, 8}
			}
			for j, s := range r.Samples {
				if s.Round != j+1 || s.First != []string{"baseline", "candidate", "baseline"}[j] || s.Metrics.RenderedTree == "" || s.Metrics.RowsScanned.GetNumberValue() != float64(8*(i/2)+want[j]) || s.Metrics.SQLSHA256 != r.SQLSHA256 {
					t.Fatalf("sample %d,%d: %+v", i, j, s)
				}
			}
			if r.RenderedTree != r.Samples[0].Metrics.RenderedTree || r.RowsScanned.GetNumberValue() != float64(8*(i/2)+want[0]) || r.Summary.CPUTimeMS.Median.String() != fmt.Sprint(8*(i/2)+want[1]) {
				t.Errorf("sample basis: %+v", r)
			}
		}
		phases.Phases = append(phases.Phases, profilePhase{Number: n, Status: "ok", OptimizerMatrix: m})
	}
	phases.Complete = true
	var out bytes.Buffer
	if err := writeProfileExcerpt(&out, profileBatchComparison{DDLPhases: &phases}); err != nil || strings.Count(out.String(), " round ") != 24 || !strings.Contains(out.String(), "fast\\|read") {
		t.Fatalf("excerpt: %v\n%s", err, out.String())
	}
	if len(axes.anchors) != 0 {
		t.Error("retained obsolete baselines")
	}
}

func TestAxesVersionIsLocalToEachScheduledPair(t *testing.T) {
	observer := newProfileOptimizerObserver(profileOptimizerRequest{})
	for _, tc := range []struct {
		versions []string
		issue    string
	}{
		{[]string{"4", "4", "4", "4", "4", "4"}, ""},
		{[]string{"9", "9", "9", "9", "9", "9"}, ""},
		{[]string{"4", "9"}, "optimizer_mismatch"},
		{[]string{"4", "4", "9"}, "optimizer_mismatch"},
		{[]string{"4", "4", "4", "4", ""}, "optimizer_mismatch"},
		{[]string{"4", "4", "4", "4", "4", "restart"}, "partial_statistics"},
	} {
		var pairVersion axisPairVersion
		calls := 0
		capture := func(int, string, string) (*loadedProfile, error) {
			v := tc.versions[calls]
			calls++
			p := testMatrixCapture(t, v, "analyze_x")
			switch v {
			case "":
				delete(p.Result.Stats.QueryStats.Fields, "optimizer_version")
			case "restart":
				p.Result.Stats.QueryStats.Fields["statistics_since_last_restart"] = structpb.NewBoolValue(true)
			}
			if err := observer.observeOn(p, "analyze_x"); err != nil {
				return nil, err
			}
			return p, pairVersion.observe(p)
		}
		_, err := captureProfilePair(capture, "pair", preparedProfilePair{}, &profileSchedule{Warmup: 1, Repeat: 2}, false)
		if calls != len(tc.versions) || (err == nil) != (tc.issue == "") {
			t.Fatalf("versions %v, calls %d: %v", tc.versions, calls, err)
		}
		if err != nil {
			p := profilePhase{}
			if e, ok := errors.AsType[*profilePairFailure](p.labelAxes(nil, failedProfilePair(1, true, err))); !ok || e.reason != tc.issue {
				t.Fatalf("wrong failure %v", e)
			}
		}
	}
}

func TestPhaseRepeatDiagnostic(t *testing.T) {
	for _, reason := range []string{"result_type", "result_order", "result_multiset"} {
		t.Run(reason, func(t *testing.T) {
			count := 0
			read := func(int, string, string) (*loadedProfile, error) {
				p := testMatrixCapture(t, "9", "analyze_x")
				count++
				// Both sides of the second round still agree with each other.
				if count > 2 {
					switch reason {
					case "result_type":
						p.Result.Metadata.RowType.Fields[0].Type.Code = spannerpb.TypeCode_INT64
						for i, row := range p.Result.Rows {
							row.Values[0] = structpb.NewStringValue(fmt.Sprint(i))
						}
					case "result_order":
						p.Result.Rows[0], p.Result.Rows[2] = p.Result.Rows[2], p.Result.Rows[0]
					case "result_multiset":
						p.Result.Rows = p.Result.Rows[:1]
					}
				}
				return p, nil
			}
			_, err := captureProfilePair(read, "pair", preparedProfilePair{rowPolicy: &profileRowPolicy{Mode: "ordered"}}, &profileSchedule{Repeat: 2}, false)
			if err == nil || !strings.Contains(err.Error(), "first measured round") {
				t.Fatalf("incorrect diagnostic %v", err)
			}
			failure, ok := errors.AsType[*profilePairFailure](failedProfilePair(2, false, err))
			if !ok || failure.reason != reason || failure.pair != 2 {
				t.Fatalf("failure = %#v", failure)
			}
		})
	}
}

func TestPhaseMatrixRejectsBadRepetitions(t *testing.T) {
	for _, tc := range []struct {
		issue        string
		at           int
		status, code string
	}{
		{"rpc", 5, "capture_error", "profile_unavailable"},
		{"warmup", 2, "comparison_error", "result_multiset"},
		{"rows", 5, "comparison_error", "result_multiset"},
		{"package", 5, "statistics_package_mismatch", ""},
		{"restart", 5, "partial_statistics", ""},
		{"restart", 2, "partial_statistics", ""},
		{"version", 5, "optimizer_mismatch", ""},
	} {
		t.Run(fmt.Sprintf("%s_%d", tc.issue, tc.at), func(t *testing.T) {
			run := profileMatrixRun{schedule: &profileSchedule{Warmup: 1, Repeat: 2}, axes: &profileMatrixAxes{anchors: make(map[axisAnchor]*loadedProfile)}}
			m := newOptimizerMatrix(optimizerVersions{"4", "9"})
			calls := 0
			read := func(sql, execution string, o *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error) {
				p := testMatrixCapture(t, o.OptimizerVersion, o.OptimizerStatisticsPackage)
				calls++
				if calls == tc.at {
					fields := p.Result.Stats.QueryStats.Fields
					switch tc.issue {
					case "rpc":
						return nil, errors.New("private-error")
					case "rows", "warmup":
						p.Result.Rows[1].Values[0] = structpb.NewStringValue("private-result")
					case "package":
						fields["optimizer_statistics_package"] = structpb.NewStringValue("analyze_other")
					case "restart":
						fields["statistics_since_last_restart"] = structpb.NewBoolValue(true)
					case "version":
						fields["optimizer_version"] = structpb.NewStringValue("3")
					}
				}
				return p, nil
			}
			if err := m.capturePair(t.Context(), 1, preparedProfilePair{}, "analyze_x", read, newProfileOptimizerObserver(profileOptimizerRequest{}), run); err != nil {
				t.Fatal(err)
			}
			bad := m.Rows[1]
			if m.Complete || bad.Status != tc.status || bad.ErrorCode != tc.code || len(bad.Samples) > 0 || bad.Summary != nil || m.Rows[0].Status != "ok" || m.Rows[3].Status != "ok" || m.Rows[3].VersusFirst != nil {
				t.Fatalf("unexpected rows: %+v", m)
			}
			if tc.at == 2 {
				for _, sample := range m.Rows[0].Samples {
					if sample.First != "" {
						t.Errorf("missing candidate cannot have an execution order: %+v", sample)
					}
				}
			}
			data, err := json.Marshal(m)
			if err != nil || strings.Contains(string(data), "private-") {
				t.Fatal("unsafe diagnostic", err)
			}
		})
	}
}
