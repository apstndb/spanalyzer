package querycli

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const tagsField = `{"name":"Tags","type":{"code":"ARRAY","arrayElementType":{"code":"INT64"}}}`

func arrayProfileJSON(fields string, rows ...string) string {
	r := strings.NewReplacer(
		`{"name":"V","type":{"code":"STRING"}}`, fields,
		`["private-a"],["private-a"],["private-b"]`, strings.Join(rows, ","),
		`"rows_returned":"3"`, `"rows_returned":"`+strconv.Itoa(len(rows))+`"`,
	)
	return r.Replace(exampleProfile)
}

func TestProfileEquivalenceOffline(t *testing.T) {
	dir := t.TempDir()
	left, right := filepath.Join(dir, "left"), filepath.Join(dir, "right")
	a, b, c := `[["7",null,"8","7"]]`, `[["8","7","7",null]]`, `[["2"]]`
	base := arrayProfileJSON(tagsField, a, b, c)
	permuted := arrayProfileJSON(tagsField, b, b, c)
	reordered := arrayProfileJSON(tagsField, c, a, b)
	other := strings.Replace(tagsField, "Tags", "Other", 1)
	nested := `{"name":"Tags","type":{"code":"ARRAY","arrayElementType":{"code":"STRUCT","structType":{"fields":[{"name":"Id","type":{"code":"INT64"}},` + other + `]}}}}`
	const x, y = `["1",["7","8"]]`, `["2",[]]`
	const col = "--unordered-array-column"
	const mode = "--equivalence-mode"
	flags := []string{col, "Tags"}
	ordered := []string{col, "Tags", mode, "ordered"}
	for _, tc := range []struct {
		name        string
		left, right string
		args        []string
		why         string
	}{
		{"strict array default", base, permuted, nil, "different result row multisets"},
		{"explicit multiset still strict", base, permuted, []string{mode, "multiset"}, "different result row multisets"},
		{"element order", base, permuted, ordered, ""},
		{"row multiset", base, reordered, flags, ""},
		{"strict row order", base, reordered, ordered, "result_order"},
		{"duplicate rows", base, arrayProfileJSON(tagsField, c, a, c), flags, "different result row multisets"},
		{"duplicate elements", base, arrayProfileJSON(tagsField, a, `[["8","7",null,"8"]]`, c), flags, "different result row multisets"},
		{"NULL element", base, arrayProfileJSON(tagsField, a, `[["8","7","7"]]`, c), flags, "different result row multisets"},
		{"NULL vs empty", arrayProfileJSON(tagsField, `[null]`), arrayProfileJSON(tagsField, `[[]]`), flags, "different result row multisets"},
		{"no rows", arrayProfileJSON(tagsField), arrayProfileJSON(tagsField), flags, ""},
		{"name case", base, base, []string{col, "tags"}, "unordered_array_column_missing"},
		{"name not unique", arrayProfileJSON(tagsField + "," + tagsField), base, flags, "unordered_array_column_ambiguous"},
		{"renamed", arrayProfileJSON(tagsField), arrayProfileJSON(other), flags, "unordered_array_column_missing"},
		{"moved", arrayProfileJSON(tagsField + "," + other), arrayProfileJSON(other + "," + tagsField), flags, "unordered_array_column_position"},
		{"type", base, arrayProfileJSON(strings.Replace(tagsField, "INT64", "STRING", 1), a, b, c), flags, "different result row types"},
		{"scalar", exampleProfile, exampleProfile, []string{col, "V"}, "not_array"},
		{"binding", base, strings.Replace(permuted, `"17"`, `"18"`, 1), flags, "different typed bindings"},
		{"unselected column", arrayProfileJSON(tagsField+","+other, `[[],["1","2"]]`), arrayProfileJSON(tagsField+","+other, `[[],["2","1"]]`), flags, "different result row multisets"},
		{"both columns", arrayProfileJSON(tagsField+","+other, `[["1","2"],["1","2"]]`), arrayProfileJSON(tagsField+","+other, `[["2","1"],["2","1"]]`), []string{col, "Tags", col, "Other"}, ""},
		{"whole structs", arrayProfileJSON(nested, "[["+x+","+y+"]]"), arrayProfileJSON(nested, "[["+y+","+x+"]]"), flags, ""},
		{"nested array", arrayProfileJSON(nested, "[["+x+"]]"), arrayProfileJSON(nested, `[[["1",["8","7"]]]]`), flags, "different result row multisets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeTestFile(t, left, tc.left)
			writeTestFile(t, right, tc.right)
			var out bytes.Buffer
			err := run(append([]string{"profile-compare", "--baseline", left, "--candidate", right}, tc.args...), &out, io.Discard)
			if tc.why != "" {
				if err == nil || !strings.Contains(err.Error(), tc.why) || out.Len() != 0 {
					t.Fatalf("want %q with no report, got %v (%s)", tc.why, err, out.String())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var result profileComparison
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.RowPolicy == nil || len(result.RowPolicy.Columns) == 0 || result.ResultMultisetEqual == nil || !*result.ResultMultisetEqual || result.OrderedEqual == nil {
				t.Fatalf("incomplete result: %+v", result)
			}
			if tc.left == base && (result.DistinctRows != 2 || *result.OrderedEqual != (tc.right == permuted) || result.RowPolicy.ordered() != (tc.right == permuted)) {
				t.Fatalf("normalization mismatch: %+v", result)
			}
		})
	}
	writeTestFile(t, left, base)
	writeTestFile(t, right, permuted)
	batch := filepath.Join(dir, "batch")
	writeTestFile(t, batch, `{"version":"v1alpha1","pairs":[{"baseline":"left","candidate":"right"}]}`)
	var out bytes.Buffer
	if err := run([]string{"profile-compare", "--batch", batch, col, "Tags", "--output", "markdown"}, &out, io.Discard); err != nil || !strings.Contains(out.String(), `rows=multiset unordered="Tags"`) {
		t.Fatalf("batch policy missing: %v\n%s", err, &out)
	}
}

func TestProfileEquivalenceConsumers(t *testing.T) {
	makeProfile := func(rows ...string) *loadedProfile {
		t.Helper()
		p, err := decodeProfile([]byte(arrayProfileJSON(tagsField, rows...)))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	a := makeProfile(`[["7","1"]]`, `[[]]`)
	b := makeProfile(`[["1","7"]]`, `[[]]`)
	c := makeProfile(`[[]]`, `[["1","7"]]`)
	before := proto.Clone(&a.Result)
	policy := &profileRowPolicy{Mode: "ordered", Columns: []string{"Tags"}}
	project := func(p *loadedProfile) *loadedProfile {
		t.Helper()
		q, err := policy.project(p)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	l, r, rev := project(a), project(b), project(c)
	if !proto.Equal(&a.Result, before) || !proto.Equal(l.Result.Rows[0], r.Result.Rows[0]) {
		t.Fatal("comparison must sort only the projected elements")
	}
	for _, tc := range []struct {
		right  *loadedProfile
		reason string
	}{{r, ""}, {rev, "result_order"}} {
		if check := compareMatrixResults(l, tc.right); check.Reason != tc.reason || check.Equal == nil || !*check.Equal || *check.Ordered != (tc.reason == "") {
			t.Fatalf("matrix: %+v", check)
		}
		rewrite, err := compareRewrite(l, tc.right, "ordered", false)
		if err != nil || rewrite.Reason != tc.reason || *rewrite.Matches != (tc.reason == "") || (rewrite.Difference != nil) != (tc.reason != "") {
			t.Fatalf("rewrite: %+v %v", rewrite, err)
		}
	}
	pairs := []preparedProfilePair{{}}
	if err := policy.apply(pairs); err != nil {
		t.Fatal(err)
	}
	schedule := &profileSchedule{Repeat: 2, Order: profileAlternatingOrder}
	for _, last := range []*loadedProfile{a, c} {
		calls := 0
		capture := func(side int, sql, execution string) (*loadedProfile, error) {
			calls++
			if calls > 2 {
				return last, nil
			}
			if side == 0 {
				return a, nil
			}
			return b, nil
		}
		report, err := captureProfilePair(capture, "test", pairs[0], schedule, false)
		if last == c {
			if err == nil || !strings.Contains(err.Error(), "ordered result differs") {
				t.Fatalf("accepted order drift: %v", err)
			}
		} else if err != nil || len(report.Samples) != 2 || report.RowPolicy != policy {
			t.Fatalf("schedule: %+v %v", report, err)
		}
	}
}

func TestProfileEquivalenceGuards(t *testing.T) {
	for _, args := range [][]string{
		{"--equivalence-mode", "ignore"},
		{"--equivalence-mode", "ordered", "--equivalence-mode", "multiset"},
		{"--unordered-array-column", " "},
		{"--unordered-array-column", "Tags", "--unordered-array-column", "Tags"},
	} {
		err := run(append([]string{"profile-compare"}, args...), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "invalid value") {
			t.Fatalf("flags %v: %v", args, err)
		}
	}
	rewrites := &profileRewrites{order: "ordered"}
	p := profileRowPolicy{Columns: []string{"Tags"}}
	if inherited, err := p.resolve(rewrites, false); err != nil || !inherited.ordered() {
		t.Fatalf("manifest policy: %+v %v", inherited, err)
	}
	p.Mode = "multiset"
	if _, err := p.resolve(rewrites, false); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("override: %v", err)
	}
	if _, err := p.resolve(nil, true); err == nil {
		t.Fatal("accepted a write workload")
	}
	if err := p.apply([]preparedProfilePair{{dml: "UPDATE"}}); err == nil {
		t.Fatal("accepted live DML")
	}
	if _, err := p.project(&loadedProfile{Decoded: &profilecheck.Decoded{DML: "UPDATE"}}); err == nil || rowPolicyCode(err) != "row_policy_requires_select" {
		t.Fatalf("accepted saved DML: %v", err)
	}
}

func TestProfileEquivalenceMissingColumnIsIncomplete(t *testing.T) {
	policy := &profileRowPolicy{Mode: "multiset", Columns: []string{"Tags"}}
	pair := preparedProfilePair{rowPolicy: policy, profileWorkloadPair: profileWorkloadPair{CaseID: "lookup", Baseline: "left", Candidate: "right"}}
	m := newOptimizerMatrix(optimizerVersions{"4", "9"})
	capture := func(sql, exec string, opts *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error) {
		return testMatrixCapture(t, opts.OptimizerVersion, ""), nil
	}
	if err := m.capturePair(t.Context(), 1, pair, "", capture, nil, profileMatrixRun{}); err != nil {
		t.Fatal(err)
	}
	if m.Complete || m.RowPolicy != policy || len(m.Rows) != 4 {
		t.Fatalf("missing policy error: %+v", m)
	}
	for _, r := range m.Rows {
		if r.Status != "comparison_error" || r.ErrorCode != "unordered_array_column_missing" || r.VersusFirst != nil || r.VersusBaseline != nil {
			t.Fatalf("invalid anchor: %+v", r)
		}
	}
	rewrites := profileRewrites{order: "multiset", pairs: []preparedProfilePair{pair}, names: []string{"variant"}}
	report, err := rewrites.capture(t.Context(), profileCaptureTarget{}, false, func(string) (*loadedProfile, error) { return testMatrixCapture(t, "9", ""), nil })
	if err != nil || report.RowPolicy != policy || report.MatchesBaseline != nil || report.Stable != nil || report.Baseline.ErrorCode != "unordered_array_column_missing" || report.Variants[0].ErrorCode != "unordered_array_column_missing" {
		t.Fatalf("invalid rewrite result: %+v %v", report, err)
	}
}

func TestProfileEquivalencePositionAndRestart(t *testing.T) {
	policy := &profileRowPolicy{Mode: "multiset", Columns: []string{"Tags"}}
	other := strings.Replace(tagsField, "Tags", "Other", 1)
	load := func(fields string) *loadedProfile {
		t.Helper()
		p, err := decodeProfile([]byte(arrayProfileJSON(fields, `[[],[]]`)))
		if err != nil {
			t.Fatal(err)
		}
		q, err := policy.project(p)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	a, b := load(tagsField+","+other), load(other+","+tagsField)
	b.Result.Stats.QueryStats.Fields["statistics_since_last_restart"] = structpb.NewBoolValue(true)
	check, err := compareRewrite(a, b, "multiset", false)
	if err != nil || check.Matches == nil || *check.Matches || check.Reason != "unordered_array_column_position" || len(check.Warnings) != 1 || !strings.Contains(check.Warnings[0], "statistics_since_last_restart") {
		t.Fatalf("lost restart on position mismatch: %+v, %v", check, err)
	}
	if m := compareMatrixResults(a, b); m.Reason != check.Reason || m.Equal != nil {
		t.Fatalf("matrix: %+v", m)
	}
	labels := comparisonOperators("", profileComparison{RowPolicy: policy})
	if labels[0].target != `rows=multiset unordered="Tags" baseline` {
		t.Fatalf("unexpected policy prefix: %q", labels[0].target)
	}
}
