package querycli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

const rewriteWorkload = `{"version":"v1alpha1","case_id":"lookup","comparison":"ordered",
"baseline_sql":"SELECT V FROM T WHERE Id=@id","bindings":{"id":{"type":{"code":"INT64"},"value":"17"}},
"variants":[{"name":"first","sql":"SELECT V AS Value FROM T WHERE Id=@id"},
{"name":"second","sql":"FROM T |> WHERE Id=@id |> SELECT V"}]}`

func TestReadProfileRewrites(t *testing.T) {
	r, err := readProfileRewrites([]byte(rewriteWorkload), false)
	if err != nil || len(r.pairs) != 2 || r.pairs[1].params["id"] == nil || r.names[1] != "second" {
		t.Fatalf("%+v %v", r, err)
	}
	for _, test := range [][2]string{
		{"v1alpha1", "v2"}, {"ordered", "casual"}, {"first", "second"},
		{`"name":"first"`, `"name":"first", "NAME":"last"`},
		{`"version":`, `"unknown":true,"version":`},
		{`"id":{"type"`, `"ID":{},"id":{"type"`},
		{`"value":"17"`, `"value":"17","VALUE":"11"`},
		{"SELECT V AS Value FROM T WHERE Id=@id", "DELETE FROM T WHERE Id=@id"},
		{"SELECT V FROM T WHERE Id=@id", "UPDATE T SET V='!' WHERE Id=@id"},
		{"Id=@id", "Id=@y"}, {"Id=@id", "Id=3"}, {"Id=@id", "Id=@id; SELECT 1"},
	} {
		if _, err := readProfileRewrites([]byte(strings.Replace(rewriteWorkload, test[0], test[1], 1)), false); err == nil {
			t.Errorf("accepted edit %q", test)
		}
	}
}

func TestProfileRewriteFlagsRejectBeforeOpening(t *testing.T) {
	for _, args := range [][]string{
		{"--include-diff-values"}, {"--rewrites="}, {"--rewrites", "x"}, {"--rewrites", "x", "--fixture", "f", "--fixture", "g"},
		{"--rewrites", "x", "--database", "db", "--fixture", "f"},
		{"--rewrites", "x", "--database", "db", "--capture", "b"},
		{"--rewrites", "x", "--fixture", "f", "--optimizer-versions", "4,6"},
		{"--rewrites", "x", "--database", "db", "--rollback-dml"},
		{"--rewrites", "x", "--database", "db", "--repeat", "1"},
		{"--rewrites", "x", "--database", "db", "--runtime-targets", "local"},
		{"--rewrites", "x", "--fixture", "fixture", "--scan-ddl", "local"},
		{"--rewrites", "x", "--database", "db", "--measurement-purpose", "performance"},
	} {
		var out bytes.Buffer
		err := runProfileCompare("profile compare", args, &out, &out)
		if err == nil || !strings.Contains(err.Error(), "--rewrites") || out.Len() != 0 {
			t.Errorf("for %v got %v %s", args, err, out.String())
		}
	}
}

func profileRewriteSample(t *testing.T, rows string, n int) *loadedProfile {
	t.Helper()
	s := strings.Replace(exampleProfile, `["private-a"],["private-a"],["private-b"]`, rows, 1)
	s = strings.Replace(s, `"rows_returned":"3"`, fmt.Sprintf(`"rows_returned":"%d"`, n), 1)
	result, err := decodeProfile([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestRewriteRowIdentity(t *testing.T) {
	a := profileRewriteSample(t, `["a"],[null],["a"]`, 3)
	b := profileRewriteSample(t, `[null],["a"],["a"]`, 3)
	ordered, err := compareRewrite(a, b, "ordered", true)
	if err != nil || *ordered.Matches || ordered.Reason != "result_order" || *ordered.Difference.CandidateRow != 1 || ordered.Difference.BaselineValues.AsSlice()[0] != "a" || ordered.Difference.CandidateValues.AsSlice()[0] != nil {
		t.Fatalf("ordered %+v, %v", ordered, err)
	}
	eq, err := compareRewrite(a, b, "multiset", false)
	if err != nil || !*eq.Matches || *eq.OrderedEqual || eq.Difference != nil {
		t.Fatalf("multiset %+v, %v", eq, err)
	}
	shorter := profileRewriteSample(t, `["a"],[null]`, 2)
	for _, p := range []*loadedProfile{a, b} {
		m, err := compareRewrite(p, shorter, "multiset", true)
		if err != nil || *m.Matches || *m.Difference.BaselineCount != 2 || *m.Difference.CandidateCount != 1 || m.Difference.BaselineValues.AsSlice()[0] != "a" {
			t.Fatalf("duplicate count %+v %v", m, err)
		}
	}
	m, err := compareRewrite(a, shorter, "ordered", true)
	if err != nil || *m.Matches || *m.Difference.BaselineRow != 3 || m.Difference.CandidateRow != nil || m.Difference.CandidateValues != nil {
		t.Fatalf("length mismatch %+v %v", m, err)
	}
	empty := profileRewriteSample(t, "", 0)
	m, err = compareRewrite(empty, empty, "ordered", false)
	if err != nil || !*m.Matches {
		t.Fatalf("empty %+v %v", m, err)
	}
	m, err = compareRewrite(empty, b, "multiset", false)
	if err != nil || *m.Matches || m.Difference.BaselineRow != nil || *m.Difference.BaselineCount != 0 {
		t.Fatalf("empty side %+v %v", m, err)
	}
	b.Result.Metadata.RowType.Fields[0].Name = "Alias"
	m, err = compareRewrite(a, b, "multiset", false)
	if err != nil || !*m.Matches || *m.NamesEqual {
		t.Fatalf("alias %+v %v", m, err)
	}
}

func TestRewriteTypedRows(t *testing.T) {
	sample := func(code, rows string) *loadedProfile {
		t.Helper()
		s := strings.Replace(exampleProfile, `"type":{"code":"STRING"}`, `"type":`+code, 1)
		s = strings.Replace(s, `["private-a"],["private-a"],["private-b"]`, rows, 1)
		s = strings.Replace(s, `"rows_returned":"3"`, `"rows_returned":"1"`, 1)
		p, err := decodeProfile([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	const floats = `{"code":"ARRAY","arrayElementType":{"code":"FLOAT64"}}`
	const scalar = `{"code":"FLOAT64"}`
	for _, tc := range []struct {
		a, b   *loadedProfile
		reason string
	}{
		{sample(scalar, `[-0]`), sample(scalar, `[0]`), "result_multiset"},
		{sample(floats, `[[1,2,null]]`), sample(floats, `[[2,1,null]]`), "result_multiset"},
		{sample(floats, `[[]]`), sample(floats, `[null]`), "result_multiset"},
		{sample(floats, `[["NaN"]]`), sample(floats, `[["NaN"]]`), ""},
		{sample(scalar, `[null]`), sample(floats, `[null]`), "result_type"},
	} {
		r, err := compareRewrite(tc.a, tc.b, "multiset", false)
		if err != nil || r.Reason != tc.reason || *r.Matches != (tc.reason == "") || (r.Difference != nil) != (tc.reason == "result_multiset") {
			t.Fatalf("%+v %v want %s", r, err, tc.reason)
		}
	}
}

func TestRewriteCompleteAndPartial(t *testing.T) {
	r, err := readProfileRewrites([]byte(rewriteWorkload), false)
	if err != nil {
		t.Fatal(err)
	}
	a := profileRewriteSample(t, `["private-a"]`, 1)
	b := profileRewriteSample(t, `["private-b"]`, 1)
	for _, test := range []struct {
		label                string
		series               [4]*loadedProfile
		total, first, second string
	}{
		{"two matches", [4]*loadedProfile{a, a, a, a}, "true", "true", "true"},
		{"mismatch", [4]*loadedProfile{a, a, b, a}, "false", "false", "true"},
		{"unstable", [4]*loadedProfile{a, b, a, a}, "null", "null", "null"},
		{"baseline error", [4]*loadedProfile{nil, a, b, a}, "null", "null", "null"},
		{"repeat error", [4]*loadedProfile{a, nil, a, a}, "null", "null", "null"},
		{"variant error", [4]*loadedProfile{a, a, nil, a}, "null", "null", "true"},
		{"partial with mismatch", [4]*loadedProfile{a, a, b, nil}, "null", "false", "null"},
	} {
		t.Run(test.label, func(t *testing.T) {
			n := 0
			res, err := r.capture(context.Background(), profileCaptureTarget{}, false, func(sql string) (*loadedProfile, error) {
				expected := []string{r.pairs[0].Baseline, r.pairs[0].Baseline, r.pairs[0].Candidate, r.pairs[1].Candidate}
				if sql != expected[n] {
					t.Fatalf("statement %d %q", n, sql)
				}
				p := test.series[n]
				n++
				if p == nil {
					return nil, status.Error(codes.InvalidArgument, "secret-error")
				}
				return p, nil
			})
			if err != nil || n != 4 || len(res.Variants) != 2 {
				t.Fatalf("got %+v %d %v", res, n, err)
			}
			buf, err := json.Marshal(res)
			if err != nil || bytes.Contains(buf, []byte("private")) || bytes.Contains(buf, []byte("secret")) {
				t.Fatalf("unsafe report %s %v", buf, err)
			}
			for i, v := range []*bool{res.MatchesBaseline, res.Variants[0].Matches, res.Variants[1].Matches} {
				b, err := json.Marshal(v)
				if err != nil || string(b) != []string{test.total, test.first, test.second}[i] {
					t.Fatalf("outcome %d: %s %s", i, b, buf)
				}
			}
			if test.series[2] == nil && res.Variants[0].ErrorCode != "InvalidArgument" {
				t.Fatal("missing safe RPC status")
			}
			m := newProfileMeasurement(measurementFlags{jobs: 1, purpose: "correctness"}, 0)
			path := filepath.Join(t.TempDir(), "receipt.json")
			_, err = m.capture(path, func() (any, error) { return profileBatchComparison{Rewrites: res}, nil })
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			var out profileMeasurement
			if err != nil || json.Unmarshal(data, &out) != nil || (out.Status == "failed") != (test.total != "true") || out.Status != m.Status {
				t.Fatalf("receipt %s %v", data, err)
			}
		})
	}
}

func TestRewriteOptimizerReceiptIncludesFailures(t *testing.T) {
	r, err := readProfileRewrites([]byte(rewriteWorkload), false)
	if err != nil {
		t.Fatal(err)
	}
	sample := func(version, pkg string) *loadedProfile {
		p := profileRewriteSample(t, `["redacted"]`, 1)
		stats := p.Result.Stats.QueryStats.Fields
		stats["optimizer_version"] = structpb.NewStringValue(version)
		stats["optimizer_statistics_package"] = structpb.NewStringValue(pkg)
		return p
	}
	request := profileOptimizerRequest{Version: "9", StatisticsPackageSource: profileOptimizerSourceFixtureAnalyze}
	observer := newProfileOptimizerObserver(request)
	target := profileCaptureTarget{optimizer: observer, statisticsPackage: "analyze_A"}
	list := []*loadedProfile{sample("9", "analyze_A"), sample("9", "analyze_A"), sample("8", "analyze_B"), sample("9", "analyze_A")}
	report, err := r.capture(t.Context(), target, false, func(string) (*loadedProfile, error) {
		p := list[0]
		list = list[1:]
		return p, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got := observer.receipt(false).Effective
	if got.Version != "mixed" || got.StatisticsPackage != "mixed" {
		t.Fatalf("effective receipt excludes failed pin: %+v", got)
	}
	bad, later := report.Variants[0], report.Variants[1]
	if bad.Status != "optimizer_mismatch" || bad.Matches != nil || bad.SameOptimizer == nil || *bad.SameOptimizer || report.MatchesBaseline != nil {
		t.Fatalf("lost mismatch: %+v", report)
	}
	if later.Matches == nil || !*later.Matches || later.SameOptimizer == nil || !*later.SameOptimizer {
		t.Fatal("failed pin suppressed a later match")
	}
}

func TestRewriteOptimizerIndependentOfRowOutcome(t *testing.T) {
	r, err := readProfileRewrites([]byte(rewriteWorkload), true)
	if err != nil {
		t.Fatal(err)
	}
	profile := func(row, pkg string) *loadedProfile {
		p := profileRewriteSample(t, `["`+row+`"]`, 1)
		stats := p.Result.Stats.QueryStats.Fields
		stats["optimizer_version"] = structpb.NewStringValue(" 9 ")
		stats["optimizer_statistics_package"] = structpb.NewStringValue(pkg)
		return p
	}
	a, b, c, d := profile("a", "analyze_A"), profile("b", "analyze_B"), profile("a", " ANALYZE_a "), profile("a", "")
	c.Result.Stats.QueryStats.Fields["optimizer_version"] = structpb.NewNumberValue(9)
	list := []*loadedProfile{a, b, c, d}
	report, err := r.capture(t.Context(), profileCaptureTarget{}, false, func(string) (*loadedProfile, error) {
		p := list[0]
		list = list[1:]
		return p, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Stable == nil || *report.Stable || report.RepeatSameOptimizer == nil || *report.RepeatSameOptimizer || report.MatchesBaseline != nil ||
		report.Variants[0].SameOptimizer == nil || !*report.Variants[0].SameOptimizer || report.Variants[1].SameOptimizer != nil {
		t.Fatalf("optimizer comparison must be independent: %+v", report)
	}
	if diff := report.RepeatDifference; diff == nil || diff.BaselineValues.AsSlice()[0] != "a" || diff.CandidateValues.AsSlice()[0] != "b" {
		t.Fatalf("missing repeat difference: %+v", diff)
	}
	// A known difference takes precedence over an unreported field.
	x, y := a.metrics(), d.metrics()
	y.OptimizerVersion = structpb.NewStringValue("8")
	if same := matchingOptimizer(&x, &y); same == nil || *same {
		t.Fatal("missing package masked a known version difference")
	}
}

func TestRewriteRestartInBaselineRepeat(t *testing.T) {
	r, err := readProfileRewrites([]byte(rewriteWorkload), false)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	report, err := r.capture(t.Context(), profileCaptureTarget{}, false, func(string) (*loadedProfile, error) {
		calls++
		p := profileRewriteSample(t, `["a"]`, 1)
		if calls == 2 {
			p.Result.Stats.QueryStats.Fields["statistics_since_last_restart"] = structpb.NewBoolValue(true)
		}
		return p, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Stable == nil || !*report.Stable || len(report.BaselineRepeatWarnings) != 1 || !strings.Contains(report.BaselineRepeatWarnings[0], "statistics_since_last_restart") || !report.BaselineRepeat.Metrics.ServerStatisticsPartial {
		t.Fatalf("lost repeat warning: %+v", report)
	}
	for _, v := range report.Variants {
		if len(v.Warnings) != 0 {
			t.Fatalf("warning leaked to variant: %+v", v)
		}
	}
}

func TestRewriteRestartOnMismatch(t *testing.T) {
	a := profileRewriteSample(t, `["a"]`, 1)
	b := profileRewriteSample(t, `["b"]`, 1)
	b.Result.Stats.QueryStats.Fields["statistics_since_last_restart"] = structpb.NewStringValue("true")
	for _, reason := range []string{"result_multiset", "result_type"} {
		if reason == "result_type" {
			b.Result.Metadata.RowType.Fields = nil
		}
		got, err := compareRewrite(a, b, "ordered", false)
		if err != nil || got.Reason != reason || len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "statistics_since_last_restart") {
			t.Fatalf("%s: %+v err=%v", reason, got, err)
		}
	}
}
