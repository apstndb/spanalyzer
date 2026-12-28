package querycli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"
)

func TestOperatorInspectExcerpts(t *testing.T) {
	const raw = `{"queryPlan":{"planNodes":[
    {"index":0,"kind":"RELATIONAL","displayName":"Distributed Cross Apply"},
    {"index":1,"kind":"RELATIONAL","displayName":"Cross Apply"},
    {"index":2,"kind":"RELATIONAL","displayName":"Scan","metadata":{"Full scan":"true","scan_target":"My|Index"},"executionStats":{"num_executions":104}},
    {"index":3,"kind":"RELATIONAL","displayName":"Scan","metadata":{"Full scan":true,"scan_target":"My|Index"}},
    {"index":4,"kind":"RELATIONAL","displayName":"Scan","metadata":{"Full scan":true}},
    {"index":5,"kind":"RELATIONAL","displayName":"Scan","metadata":{"scan_type":"BatchScan","scan_target":"Skip"}},
    {"index":6,"kind":"SCALAR","displayName":"Scan","metadata":{"Full scan":true,"scan_target":"Skip"}}
    ]},"queryStats":{"rows_scanned":"0","optimizer_version":9,"statistics_since_last_restart":true}}`
	for _, kind := range []string{"plan", "profile"} {
		var out bytes.Buffer
		invoke := func(format string) int {
			out.Reset()
			return Inspect(kind, []string{"--input", "-", "--output", format}, strings.NewReader(raw), &out, &out)
		}
		var res struct {
			Counts operatorCounts `json:"operator_counts"`
		}
		if invoke("json") != 0 || json.Unmarshal(out.Bytes(), &res) != nil {
			t.Fatal(out.String())
		}
		c := res.Counts
		if c.ScanCount != 4 || c.DistributedCrossApply != 1 || c.ApplyJoin != 1 || !reflect.DeepEqual(c.FullScans, []string{"My|Index", "My|Index", ""}) {
			t.Fatalf("wrong counts: %+v", c)
		}
		if invoke("markdown") != 0 || !strings.Contains(out.String(), "| 4 | `My\\|Index`, `My\\|Index`, (unnamed) | 1 |") || strings.Contains(out.String(), "Skip") {
			t.Fatal(out.String())
		}
		if strings.Contains(out.String(), "`9` | `partial since restart` | `0`") != (kind == "profile") {
			t.Fatal(out.String())
		}
		if invoke("tree") != 2 {
			t.Fatal("unsupported output accepted")
		}
	}
}

func TestOperatorComparisonExcerpt(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sample.json")
	writeTestFile(t, p, exampleProfile)
	var out bytes.Buffer
	if err := run([]string{"profile-compare", "--output", "markdown", "--baseline", p, "--candidate", p}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "| `4` | 1 | none |") != 2 || strings.Contains(out.String(), "private-a") || strings.Contains(out.String(), "SELECT ") {
		t.Fatal(out.String())
	}
	if err := run([]string{"profile-compare", "--output", "tree", "--baseline", p, "--candidate", p}, &out, &out); err == nil {
		t.Fatal("unsupported format")
	}
	for _, flag := range []string{"--include-rendered-tree", "--include-diff-values"} {
		err := run([]string{"profile-compare", "--output", "markdown", flag, "--capture", "missing"}, &out, &out)
		if err == nil || !strings.Contains(err.Error(), "require --output json") {
			t.Fatalf("%s: %v", flag, err)
		}
	}
	if excerptStatus("ok", "", "baseline_unstable") != "ok baseline_unstable" || operatorMeasurement(" baseline", "", profileMetrics{}).target != "baseline" {
		t.Error("padded label or status")
	}
}

func TestOperatorNestedReportExcerpt(t *testing.T) {
	counts := &operatorCounts{ScanCount: 1, FullScans: []string{"a`\n|b"}}
	sample := profileMetrics{OperatorCounts: counts, RowsScanned: structpb.NewNumberValue(10)}
	pair := profileComparison{CaseID: "B", Baseline: sample, Samples: []profileSample{{Round: 1, Baseline: sample, Candidate: sample}}}
	batch := profileBatchComparison{Comparisons: []profileComparison{pair}}
	fixture := profileFixtureMatrixReport{Fixtures: []profileFixtureMatrixEntry{{Ordinal: 1, Report: profileSchemaMatrixReport{Candidates: []profileBatchComparison{batch}}}}}
	var out bytes.Buffer
	if err := writeProfileExcerpt(&out, fixture); err != nil || strings.Count(out.String(), "fixture 1 schema 1 B round 1") != 2 || strings.Count(out.String(), "a`\\n\\|b") != 2 {
		t.Fatalf("%v, %s", err, &out)
	}
	out.Reset()
	batch.DDLPhases = &profilePhaseReport{Phases: []profilePhase{{Kind: "base", Status: "ok", Comparisons: batch.Comparisons}, {Number: 1, Kind: "ddl", Status: "failed", ErrorCode: "NotFound"}}}
	if err := writeProfileExcerpt(&out, batch); err != nil || !strings.Contains(out.String(), "failed NotFound") || strings.Count(out.String(), "`10`") != 2 {
		t.Fatalf("%v, %s", err, &out)
	}
	out.Reset()
	m := &optimizerMatrix{Rows: []optimizerMatrixRow{{Requested: "5", Effective: new("4"), Status: "ok", OperatorCounts: counts}, {Requested: "6", Status: "failed", ErrorCode: "InvalidArgument"}}}
	if err := writeProfileExcerpt(&out, profileBatchComparison{OptimizerMatrix: m}); err != nil || !strings.Contains(out.String(), "requested 5 / effective 4") || !strings.Contains(out.String(), "failed InvalidArgument") {
		t.Fatalf("%v, %s", err, &out)
	}
	out.Reset()
	q := &rewriteReport{CaseID: "test", Stable: new(false), Variants: []rewriteVariant{{Name: "candidate", rewriteComparison: rewriteComparison{Reason: "baseline_unstable"}}}}
	if err := writeProfileExcerpt(&out, profileBatchComparison{Rewrites: q}); err != nil || strings.Count(out.String(), "baseline_unstable") != 2 {
		t.Fatalf("%v, %s", err, &out)
	}
}
