package querycli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanemuboost"
)

// countingRuntime is a runtime handle that is never started; it counts
// Close calls and can fail them.
type countingRuntime struct {
	spanemuboost.RuntimeHandle
	closes   *int
	closeErr error
}

func (r countingRuntime) Close() error {
	*r.closes++
	return r.closeErr
}

// fakeFixtureMatrixDeps selects a pinned image without Docker and counts
// runtime starts and closes.
func fakeFixtureMatrixDeps(t *testing.T, starts, closes *int, closeErr error) profileSeededDeps {
	t.Helper()
	t.Setenv("SPANNER_EMULATOR_HOST", "")
	deps := defaultProfileSeededDeps()
	deps.Runtime.HostGOARCH = "arm64"
	deps.Runtime.ResolveImage = func(string, string, string, string) (string, error) {
		return "us-docker.pkg.dev/spanner-omni/images/spanner-omni:2026.r4-lts.3@sha256:" + strings.Repeat("e", 64), nil
	}
	deps.Runtime.NewColdStartRuntime = func(string) (spanemuboost.RuntimeHandle, error) {
		*starts++
		return countingRuntime{RuntimeHandle: spanemuboost.NewLazyRuntime(spanemuboost.BackendOmni), closes: closes, closeErr: closeErr}, nil
	}
	return deps
}

// fakeFixtureRuns prepares one run per fixture name. A run records its order
// and the runtime it got; a run named in fail returns an error.
func fakeFixtureRuns(order *[]string, runtimes *[]spanemuboost.RuntimeHandle, fail string) func(string) (profileFixtureRun, error) {
	return func(fixture string) (profileFixtureRun, error) {
		return profileFixtureRun{digest: planReportDigest(fixture), run: func(_ context.Context, selected planReportRuntimeSelection, _ *profileFixtureTrial) (any, error) {
			*order = append(*order, fixture)
			*runtimes = append(*runtimes, selected.Runtime)
			if fixture == fail {
				return nil, errors.New("seed check rows changed")
			}
			return map[string]string{"fixture": fixture}, nil
		}}, nil
	}
}

// Every fixture runs in flag order on one runtime start, under a one-based
// ordinal and its own fixture digest.
func TestProfileFixtureMatrixRunsOnOneRuntime(t *testing.T) {
	var starts, closes int
	deps := fakeFixtureMatrixDeps(t, &starts, &closes, nil)
	var order []string
	var runtimes []spanemuboost.RuntimeHandle
	result, err := captureProfileFixtureMatrix(t.Context(), deps, "", []string{"sparse", "dense", "skewed"}, fakeFixtureRuns(&order, &runtimes, ""))
	if err != nil {
		t.Fatal(err)
	}
	report, ok := result.(profileFixtureMatrixReport)
	if !ok || report.Mode != profileFixtureMatrixMode || report.RuntimeStarts != 1 || report.ComparisonBoundary == "" ||
		report.Runtime == nil || report.Runtime.Kind != "omni" || report.Runtime.Version != "2026.r4-lts.3" {
		t.Fatalf("report = %+v", result)
	}
	if starts != 1 || closes != 1 || !slices.Equal(order, []string{"sparse", "dense", "skewed"}) || runtimes[0] != runtimes[1] || runtimes[1] != runtimes[2] {
		t.Fatalf("starts %d, closes %d, order %v", starts, closes, order)
	}
	for i, entry := range report.Fixtures {
		if entry.Ordinal != i+1 || entry.FixtureSHA256 != planReportDigest(order[i]) || entry.Report.(map[string]string)["fixture"] != order[i] {
			t.Errorf("entry %d = %+v", i, entry)
		}
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("sparse.json")) || !bytes.Contains(data, []byte(`"ordinal":3`)) {
		t.Fatalf("json = %s", data)
	}
}

// A failed fixture stops the run before later fixtures, and a failed runtime
// cleanup returns no report either.
func TestProfileFixtureMatrixFailureAndCleanup(t *testing.T) {
	var starts, closes int
	deps := fakeFixtureMatrixDeps(t, &starts, &closes, nil)
	var order []string
	var runtimes []spanemuboost.RuntimeHandle
	result, err := captureProfileFixtureMatrix(t.Context(), deps, "", []string{"sparse", "dense", "skewed"}, fakeFixtureRuns(&order, &runtimes, "dense"))
	if result != nil || err == nil || !strings.Contains(err.Error(), "fixture 2: seed check rows changed") {
		t.Fatalf("result %v, err %v", result, err)
	}
	if starts != 1 || closes != 1 || !slices.Equal(order, []string{"sparse", "dense"}) {
		t.Fatalf("starts %d, closes %d, order %v", starts, closes, order)
	}

	starts, closes, order = 0, 0, nil
	deps = fakeFixtureMatrixDeps(t, &starts, &closes, errors.New("container stuck"))
	result, err = captureProfileFixtureMatrix(t.Context(), deps, "", []string{"sparse", "dense"}, fakeFixtureRuns(&order, &runtimes, ""))
	if result != nil || err == nil || !strings.Contains(err.Error(), "close Omni runtime: container stuck") || closes != 1 || len(order) != 2 {
		t.Fatalf("result %v, err %v, closes %d", result, err, closes)
	}
}

// Both owned flows read every fixture, workload and DDL before the runtime
// starts, so an invalid later fixture fails without runtime activity.
func TestProfileFixtureMatrixPreflightsEveryFixture(t *testing.T) {
	t.Setenv("SPANNER_EMULATOR_HOST", "")
	dir := t.TempDir()
	path := func(name, body string) string {
		p := filepath.Join(dir, name)
		writeTestFile(t, p, body)
		return p
	}
	const table = "CREATE TABLE T (Id INT64 NOT NULL, A INT64) PRIMARY KEY (Id)"
	work := path("work.json", `{"version":"v1alpha1","pairs":[{"case_id":"c","baseline_sql":"SELECT A FROM T","candidate_sql":"SELECT A FROM T","bindings":{}}]}`)
	withDDL := path("with-ddl.json", `{"version":"v1alpha1","ddl":["`+table+`"],"seed":[],"seed_check":{"sql":"SELECT COUNT(*) FROM T"}}`)
	shared := path("shared.json", `{"version":"v1alpha1","seed":[],"seed_check":{"sql":"SELECT COUNT(*) FROM T"}}`)
	ddl := path("t.sql", table+";")
	indexed := path("indexed.sql", table+";\nCREATE INDEX TByA ON T(A);")
	deps := defaultProfileSeededDeps()
	deps.Runtime.ResolveImage = func(string, string, string, string) (string, error) {
		t.Fatal("resolved a runtime before every fixture was checked")
		return "", nil
	}
	missing := filepath.Join(dir, "missing.json")
	for _, tc := range []struct {
		name     string
		fixtures []string
		prepare  func(string) (profileFixtureRun, error)
		want     string
	}{
		{"same schema, missing later fixture", []string{withDDL, missing},
			prepareSeededFixtureRun(profileSeededOptions{WorkloadPath: work}, deps), "fixture 2: "},
		{"schema pair, later fixture declares DDL", []string{shared, withDDL},
			prepareSchemaFixtureRun(profileSchemaPairOptions{WorkloadPath: work, BaselineDDL: ddl}, []string{indexed}, deps), "fixture 2: "},
		{"schema matrix, missing later fixture", []string{shared, missing},
			prepareSchemaFixtureRun(profileSchemaPairOptions{WorkloadPath: work, BaselineDDL: ddl}, []string{indexed, ddl}, deps), "fixture 2: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := captureProfileFixtureMatrix(t.Context(), deps, "", tc.fixtures, tc.prepare)
			if result != nil || err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("result %v, err %v", result, err)
			}
		})
	}

	// The schema flows keep the digest of the fixture file itself.
	run, err := prepareSchemaFixtureRun(profileSchemaPairOptions{WorkloadPath: work, BaselineDDL: ddl}, []string{indexed}, deps)(shared)
	if err != nil {
		t.Fatal(err)
	}
	seeded, err := prepareSeededFixtureRun(profileSeededOptions{WorkloadPath: work}, deps)(withDDL)
	if err != nil {
		t.Fatal(err)
	}
	if !profilecheck.IsDigest(run.digest) || !profilecheck.IsDigest(seeded.digest) || run.digest == seeded.digest {
		t.Fatalf("digests %q %q", run.digest, seeded.digest)
	}
}

func TestProfileFixtureMatrixFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--fixture", ""}, "fixture path is empty"},
		{[]string{"--capture", "w.json", "--fixture", "a.json", "--fixture", "b.json", "--database", "projects/p/instances/i/databases/d"}, "--fixture and --database are mutually exclusive"},
		{[]string{"--fixture", "a.json", "--fixture", "b.json"}, "--fixture requires --capture"},
	} {
		var out bytes.Buffer
		err := runProfileCompare("spanner-query-gen profile-compare", tc.args, &out, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
			t.Errorf("%v: got err %v and output %q", tc.args, err, out.String())
		}
	}
}

// A replayed baseline keeps both timing distributions but reports its
// timing_overlap values as JSON null, not false.
func TestProfileReplayedTimingOverlapIsNull(t *testing.T) {
	summary := profileSampleSummary{TimingOverlap: profileTimingOverlap{}}
	data, err := json.Marshal(summary.TimingOverlap)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != `{"elapsed_time_ms":null,"cpu_time_ms":null}` {
		t.Fatalf("timing_overlap = %s", got)
	}
	receipt, err := json.Marshal(profileMatrixCandidateReceipt{Ordinal: 2, DDLSHA256: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(`{"ordinal":2,"ddl_sha256":"%s"}`, strings.Repeat("a", 64)); string(receipt) != want {
		t.Fatalf("matrix_candidate = %s", receipt)
	}
}

func TestProfileMatrixSharedExtraction(t *testing.T) {
	evidence := &extractionEvidence{Attestation: "caller", ManifestSHA256: planReportDigest("workload"),
		extractionManifest: extractionManifest{Version: "v1alpha1",
			Origins:    []sqlOrigin{{TargetID: "query/Q", OriginalSQL: "SELECT 42"}},
			Unanalysed: []sourceGap{{Reason: "unknown paths"}},
		}}
	check := func(t *testing.T, v any, count int, top bool) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var outer struct {
			Extraction *extractionEvidence `json:"extraction"`
		}
		if err := json.Unmarshal(b, &outer); err != nil {
			t.Fatal(err)
		}
		if (outer.Extraction != nil) != top {
			t.Errorf("outer extraction %v, want %t", outer.Extraction, top)
		}
		for _, token := range []string{`"extraction":`, `"original_sql":"SELECT 42"`, "unknown paths", evidence.ManifestSHA256} {
			if n := bytes.Count(b, []byte(token)); n != count {
				t.Errorf("%q occurs %d times, want %d", token, n, count)
			}
		}
	}
	batch := profileBatchComparison{Extraction: evidence}
	check(t, batch, 1, true)
	for _, nested := range []bool{false, true} {
		var opens, closes int
		deps := fakeFixtureMatrixDeps(t, &opens, &closes, nil)
		rep, err := captureProfileFixtureMatrix(t.Context(), deps, "", []string{"low", "high"}, func(name string) (profileFixtureRun, error) {
			return profileFixtureRun{digest: planReportDigest(name), run: func(context.Context, planReportRuntimeSelection, *profileFixtureTrial) (any, error) {
				if !nested {
					return batch, nil
				}
				matrix := profileSchemaMatrixReport{Candidates: []profileBatchComparison{batch, batch}}
				matrix.collectExtraction()
				return matrix, nil
			}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		check(t, rep, 1, true)
	}
	m := profileSchemaMatrixReport{Candidates: []profileBatchComparison{batch, batch}}
	m.collectExtraction()
	check(t, m, 1, true)
	// A partially populated or mixed report must never make a shared attestation.
	for _, other := range []*extractionEvidence{nil, {Attestation: "different"}} {
		mixed := profileSchemaMatrixReport{Candidates: []profileBatchComparison{batch, {Extraction: other}}}
		mixed.collectExtraction()
		if mixed.Extraction != nil || mixed.Candidates[0].Extraction != evidence || mixed.Candidates[1].Extraction != other {
			t.Error("changed mixed schema evidence")
		}
		fixtures := profileFixtureMatrixReport{Fixtures: []profileFixtureMatrixEntry{{Report: batch}, {Report: profileBatchComparison{Extraction: other}}}}
		fixtures.collectExtraction()
		if fixtures.Extraction != nil || fixtures.Fixtures[0].Report.(profileBatchComparison).Extraction != evidence {
			t.Error("changed mixed fixture evidence")
		}
	}
	check(t, batch, 1, true)
	check(t, profileSchemaMatrixReport{}, 0, false)
}
