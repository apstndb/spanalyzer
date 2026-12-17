package querycli

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanemuboost"
	"github.com/apstndb/spannerplan/plantree/reference"
	"google.golang.org/protobuf/types/known/structpb"
)

const planCompareBaseDDL = "CREATE TABLE Samples (Id INT64 NOT NULL, Seq INT64, Payload STRING(MAX)) PRIMARY KEY (Id);"

// planCompareFixture registers one query and one update write on catalog app
// and an unrelated query on catalog other.
func planCompareFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "base.sql"), planCompareBaseDDL)
	writeTestFile(t, filepath.Join(dir, "other.sql"), "CREATE TABLE Others (Id INT64 NOT NULL) PRIMARY KEY (Id);")
	config := filepath.Join(dir, "querygen.yaml")
	writeTestFile(t, config, `version: v1alpha
go:
  package: demo
emit:
  spanner:
    dml: true
catalogs:
- name: app
  kind: spanner
  ddl: base.sql
- name: other
  kind: spanner
  ddl: other.sql
queries:
- name: Payload
  catalog: app
  kind: sql
  sql: SELECT Payload FROM Samples WHERE Seq = @seq
  params:
  - name: seq
    type: INT64
  result:
    struct: PayloadRow
- name: OtherIds
  catalog: other
  kind: sql
  sql: SELECT Id FROM Others
  result:
    struct: OtherRow
writes:
- name: Relabel
  catalog: app
  table: Samples
  operation: update
  input: SampleWrite
  key: [Id]
  update:
    columns: [Payload]
`)
	return dir, config
}

// ddlPlanAnalyzer returns a full scan of Samples, or an index scan when the
// side's DDL declares an index.
type ddlPlanAnalyzer struct {
	indexed    bool
	statements []spanner.Statement
	closed     *int
}

func (a *ddlPlanAnalyzer) AnalyzePlan(_ context.Context, stmt spanner.Statement, _ bool) (*spannerpb.QueryPlan, error) {
	a.statements = append(a.statements, stmt)
	target := "Samples"
	if a.indexed {
		target = "SamplesBySeq"
	}
	metadata, err := structpb.NewStruct(map[string]any{"scan_target": target, "scan_type": "TableScan"})
	if err != nil {
		return nil, err
	}
	return &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{{Index: 0, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan", Metadata: metadata}}}, nil
}

func (a *ddlPlanAnalyzer) Close() error { *a.closed++; return nil }

func runPlanCompareFixture(t *testing.T, dir, config string, candidate string, stable bool) (planCompareReport, []string, int, error) {
	t.Helper()
	cfg, err := readConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "candidate.sql"), candidate)
	opts := planCompareOptions{
		Catalog: "app", BaselineDDL: filepath.Join(dir, "base.sql"), CandidateDDL: filepath.Join(dir, "candidate.sql"),
		Report: planReportOptions{Backend: "omni", Format: reference.FormatCurrent, RenderMode: reference.RenderModePlan, Stable: stable},
	}
	sides, err := preparePlanCompareSides(cfg, dir, opts)
	if err != nil {
		return planCompareReport{}, nil, 0, err
	}
	runtimes, closed := 0, 0
	var opened []string
	deps := planReportRuntimeDeps{
		InspectOmniEndpoint: func() (bool, error) { return true, nil },
		NewAttachedRuntime: func() (spanemuboost.RuntimeHandle, error) {
			runtimes++
			return spanemuboost.NewLazyRuntime(spanemuboost.BackendOmni), nil
		},
	}
	open := func(_ context.Context, _ spanemuboost.RuntimeHandle, schema querygen.QueryCodegenSchema, _ string, _ *spanalyzer.ProtoDescriptorSet, _ planReportOptimizer) (planReportAnalyzer, error) {
		opened = append(opened, schema.Name+":"+filepath.Base(schema.DDL))
		return &ddlPlanAnalyzer{indexed: strings.Contains(schema.DDL, "candidate") && strings.Contains(candidate, "CREATE INDEX"), closed: &closed}, nil
	}
	report, err := runPlanCompareSides(t.Context(), sides, opts, deps, open)
	if runtimes != 1 && err == nil {
		t.Fatalf("runtimes = %d", runtimes)
	}
	if closed != len(opened) {
		t.Fatalf("closed %d of %d analyzers", closed, len(opened))
	}
	return report, opened, runtimes, err
}

func planCompareStatuses(report planCompareReport) map[string]string {
	out := map[string]string{}
	for _, target := range report.Targets {
		out[target.TargetID] = target.Status
	}
	return out
}

func TestPlanCompareSides(t *testing.T) {
	dir, config := planCompareFixture(t)

	t.Run("same DDL", func(t *testing.T) {
		report, opened, _, err := runPlanCompareFixture(t, dir, config, planCompareBaseDDL, false)
		if err != nil {
			t.Fatal(err)
		}
		// Each side opens its own catalog database; the other catalog is not planned.
		if strings.Join(opened, ",") != "app:base.sql,app:candidate.sql" {
			t.Fatalf("opened %v", opened)
		}
		if got := planCompareStatuses(report); len(got) != 2 || got["query/Payload"] != planCompareSamePlan || got["write/Relabel"] != planCompareSamePlan {
			t.Fatalf("statuses %v", got)
		}
		target := report.Targets[0]
		if target.AccessPathsEqual == nil || !*target.AccessPathsEqual || target.Baseline.BindingsSHA256 == "" ||
			target.Baseline.BindingsSHA256 != target.Candidate.BindingsSHA256 || target.Baseline.DDLSHA256 != target.Candidate.DDLSHA256 {
			t.Fatalf("target %+v", target)
		}
		if report.Input.BaselineDDLSHA256 != report.Input.CandidateDDLSHA256 || report.ReportVersion != planCompareVersionV1Alpha {
			t.Fatalf("input %+v", report.Input)
		}
	})

	t.Run("added index", func(t *testing.T) {
		report, _, _, err := runPlanCompareFixture(t, dir, config, planCompareBaseDDL+"\nCREATE INDEX SamplesBySeq ON Samples(Seq) STORING (Payload);", false)
		if err != nil {
			t.Fatal(err)
		}
		target := report.Targets[0]
		if target.Status != planCompareDifferentPlan || target.Baseline.Scans[0].ScanTarget != "Samples" || target.Candidate.Scans[0].ScanTarget != "SamplesBySeq" ||
			target.Baseline.DDLSHA256 == target.Candidate.DDLSHA256 || report.Summary[planCompareDifferentPlan] != 2 {
			t.Fatalf("report %+v", report)
		}
	})

	// A changed column type changes the write's typed binding: that is not a
	// schema-only plan difference.
	t.Run("binding changed", func(t *testing.T) {
		report, _, _, err := runPlanCompareFixture(t, dir, config, strings.Replace(planCompareBaseDDL, "Payload STRING(MAX)", "Payload BYTES(MAX)", 1), false)
		if err != nil {
			t.Fatal(err)
		}
		got := planCompareStatuses(report)
		if got["write/Relabel"] != planCompareAnalysisMismatch {
			t.Fatalf("statuses %v", got)
		}
	})

	// The candidate DDL lacks a column the query reads: analysis fails there.
	t.Run("incompatible DDL", func(t *testing.T) {
		report, _, _, err := runPlanCompareFixture(t, dir, config, "CREATE TABLE Samples (Id INT64 NOT NULL, Payload STRING(MAX)) PRIMARY KEY (Id);", false)
		if err != nil {
			t.Fatal(err)
		}
		target := report.Targets[0]
		if target.Status != planCompareError || target.Candidate.Status != "error" || target.Candidate.Error == "" || target.Baseline.Status != "ok" {
			t.Fatalf("target %+v", target)
		}
	})

	data, err := json.Marshal(comparePlanReports([2]*planCompareInputSide{
		{label: "baseline", report: planReport{Queries: []planReportQuery{{TargetID: "query/A", Status: "ok"}}}},
		{label: "candidate", report: planReport{Queries: []planReportQuery{{TargetID: "query/B", Status: "ok"}}}},
	}, "app"))
	if err != nil || !strings.Contains(string(data), `"missing_candidate":1`) || !strings.Contains(string(data), `"missing_baseline":1`) {
		t.Fatalf("missing targets: %s, %v", data, err)
	}
}

func TestPlanCompareOutput(t *testing.T) {
	dir, config := planCompareFixture(t)
	const incompatible = "CREATE TABLE Samples (Id INT64 NOT NULL, Payload STRING(MAX)) PRIMARY KEY (Id);"
	for _, stable := range []bool{false, true} {
		report, _, _, err := runPlanCompareFixture(t, dir, config, incompatible, stable)
		if err != nil {
			t.Fatal(err)
		}
		candidate := report.Targets[0].Candidate
		if candidate.Status != "error" || (candidate.Error == "") != stable {
			t.Fatalf("stable=%v: candidate %+v", stable, candidate)
		}
		if got := report.Sides.Candidate.(planReport); got.Stable != stable ||
			(got.Queries[0].Error == "") != stable {
			t.Fatalf("stable=%v: candidate side error=%q", stable, got.Queries[0].Error)
		}
		for _, format := range []string{"markdown", "md", "json", "yaml"} {
			var out bytes.Buffer
			if err := writePlanCompareReport(&out, report, format); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); !strings.Contains(got, "query/Payload") || !strings.Contains(got, "Samples") {
				t.Fatalf("%s missing target or scan: %s", format, got)
			}
			if strings.Contains(out.String(), "Candidate query/Payload:") != (!stable && (format == "markdown" || format == "md")) {
				t.Fatalf("stable=%v format=%s unexpected diagnostic output: %s", stable, format, &out)
			}
		}
	}
}

// Input errors are reported before any runtime is selected.
func TestPlanCompareRejectsBeforeRuntime(t *testing.T) {
	dir, config := planCompareFixture(t)
	t.Setenv("SPANEMUBOOST_ENDPOINT_FILE", filepath.Join(dir, "missing-endpoint.json"))
	base := filepath.Join(dir, "base.sql")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--catalog", "app", "--baseline-ddl", base}, "requires --catalog, --baseline-ddl and --candidate-ddl"},
		{[]string{"--catalog", "missing", "--baseline-ddl", base, "--candidate-ddl", base}, `catalog "missing" was not found`},
		{[]string{"--catalog", "app", "--baseline-ddl", base, "--candidate-ddl", filepath.Join(dir, "none.sql")}, "--candidate-ddl:"},
		{[]string{"--catalog", "app", "--baseline-ddl", base, "--candidate-ddl", base, "--output", "csv"}, "use json, yaml, or markdown"},
	} {
		var out bytes.Buffer
		err := run(append([]string{"plan-compare", "--config", config}, tc.args...), &out, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 || strings.Contains(err.Error(), "endpoint") {
			t.Errorf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
	}
}
