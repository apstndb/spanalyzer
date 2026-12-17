package querycli

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanemuboost"
	"github.com/apstndb/spannerplan/plantree/reference"
)

// indexTargetsFixture registers a self-join query and an UPDATE write over a
// table with two indexes.
func indexTargetsFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "schema.sql"), "CREATE TABLE Products (Id INT64 NOT NULL, Label STRING(100), Rank INT64) PRIMARY KEY (Id);\nCREATE INDEX ByRank ON Products(Rank);\nCREATE INDEX ByLabel ON Products(Label);")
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
  ddl: schema.sql
queries:
- name: Pairs
  catalog: app
  kind: sql
  sql: SELECT a.Id FROM Products a JOIN Products b ON a.Rank = b.Rank WHERE b.Label = 'x'
  result:
    struct: PairRow
writes:
- name: Relabel
  catalog: app
  table: Products
  operation: update
  input: ProductWrite
  key: [Id]
  update:
    columns: [Label]
`)
	return dir, config
}

func TestPlanReportIndexCompareFile(t *testing.T) {
	dir, configPath := indexTargetsFixture(t)
	config, err := readConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	plan := querygen.BuildQueryCodegenReportPlan(config, dir)
	two := 2
	groups, err := prepareIndexComparisons(config, plan, dir, []indexCompareSelector{
		{Target: "Pairs", Table: "Products", Occurrence: &two},
		{Target: "write/Relabel"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 || groups[0].SourceTargetID != "query/Pairs" || groups[0].Occurrence != 2 || groups[0].Table != "Products" ||
		groups[1].SourceTargetID != "write/Relabel" || len(plan.Writes) != 1 || plan.Writes[0].Name != "Relabel" {
		t.Fatalf("groups = %+v, writes = %+v", groups, plan.Writes)
	}
	analyzer := &seekComparisonFixtureAnalyzer{plan: &spannerpb.QueryPlan{}}
	open := func(context.Context, spanemuboost.RuntimeHandle, querygen.QueryCodegenSchema, string, *spanalyzer.ProtoDescriptorSet, planReportOptimizer) (planReportAnalyzer, error) {
		return analyzer, nil
	}
	opts := planReportOptions{Backend: "omni", Format: reference.FormatCurrent, RenderMode: reference.RenderModePlan}
	report, err := buildPlanReportWithAnalyzer(t.Context(), config, plan, dir, opts, nil, open)
	if err != nil {
		t.Fatal(err)
	}
	// Optimizer, _BASE_TABLE, ByLabel and ByRank for each target.
	var ids []string
	for _, query := range report.Queries {
		ids = append(ids, query.TargetID)
	}
	if len(ids) != 8 || !slices.Equal(slices.Concat(groups[0].VariantTargetIDs, groups[1].VariantTargetIDs), ids) {
		t.Fatalf("report targets %q, groups %+v", ids, groups)
	}
	// The occurrence selector rewrites only the second Products reference.
	forced := analyzer.statements[3].SQL
	if !strings.Contains(forced, "FROM Products a INNER JOIN Products @{FORCE_INDEX=ByRank} b ON") || !analyzer.dml[4] || analyzer.dml[3] {
		t.Fatalf("statement %q, dml %v", forced, analyzer.dml)
	}
	report.IndexComparisonTargets = groups
	var md bytes.Buffer
	if err := writePlanReport(&md, "markdown", report); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Index comparison: query/Pairs", "## Index comparison: write/Relabel", "## Relabel (index=force:ByRank)"} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("markdown lacks %q", want)
		}
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"index_comparison_target"`) || !strings.Contains(string(data), `"index_comparison_targets"`) {
		t.Fatalf("report fields: %s", data)
	}
}

// Every rejection happens before a runtime is selected: the command has no
// endpoint configured and the file is checked after the offline plan.
func TestPlanReportIndexCompareFileRejections(t *testing.T) {
	dir, configPath := indexTargetsFixture(t)
	t.Setenv("SPANEMUBOOST_ENDPOINT_FILE", filepath.Join(dir, "missing-endpoint.json"))
	t.Setenv("SPANEMUBOOST_OMNI_URI", "")
	for _, tc := range []struct {
		name, body string
		flags      []string
		want       string
	}{
		{"empty", `{"version":"v1alpha1","targets":[]}`, nil, "at least one target"},
		{"version", `{"version":"v1","targets":[{"target":"Pairs"}]}`, nil, `requires version "v1alpha1"`},
		{"unknown field", `{"version":"v1alpha1","targets":[{"target":"Pairs","index":"ByRank"}]}`, nil, "unknown field"},
		{"trailing", `{"version":"v1alpha1","targets":[{"target":"Pairs"}]} {}`, nil, "trailing data"},
		{"blank target", `{"version":"v1alpha1","targets":[{"target":" "}]}`, nil, "target 1: target is required"},
		{"zero occurrence", `{"version":"v1alpha1","targets":[{"target":"Pairs","occurrence":0}]}`, nil, "positive position"},
		{"unknown target", `{"version":"v1alpha1","targets":[{"target":"Missing"}]}`, nil, `target 1: comparison target "Missing" was not found`},
		{"ambiguous table", `{"version":"v1alpha1","targets":[{"target":"Pairs"}]}`, nil, "target 1:"},
		{"duplicate", `{"version":"v1alpha1","targets":[{"target":"Pairs","table":"a"},{"target":"query/Pairs","table":"b"}]}`, nil, "targets 1 and 2 both select query/Pairs"},
		{"with index-compare", `{"version":"v1alpha1","targets":[{"target":"Pairs","table":"a"}]}`, []string{"--index-compare", "Pairs"}, "replaces --index-compare"},
		{"with occurrence", `{"version":"v1alpha1","targets":[{"target":"Pairs","table":"a"}]}`, []string{"--index-occurrence", "1"}, "--index-occurrence requires --index-compare"},
		{"with seek-compare", `{"version":"v1alpha1","targets":[{"target":"Pairs","table":"a"}]}`, []string{"--seek-compare", "Pairs"}, "incompatible with --seek-compare"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeTestFile(t, filepath.Join(dir, "targets.json"), tc.body)
			args := append([]string{"plan-report", "--config", configPath, "--index-compare-file", "targets.json", "--output", "json"}, tc.flags...)
			var out bytes.Buffer
			err := run(args, &out, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
				t.Fatalf("err = %v, want %q; output %q", err, tc.want, out.String())
			}
			if strings.Contains(err.Error(), "endpoint") {
				t.Fatalf("reached runtime selection: %v", err)
			}
		})
	}
}
