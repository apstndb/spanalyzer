package querycli

import (
	"context"
	"os"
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

// A query and a write may share a name because they occupy separate
// namespaces. The write's report target must never take the federated query's
// catalog, inner SQL, parameters or scope.
func TestPlanReportWriteTargetIgnoresSameNameExternalQuery(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "spanner.sql"), "CREATE TABLE Products (Id INT64 NOT NULL, Label STRING(100), Rank INT64) PRIMARY KEY (Id);\nCREATE INDEX ByRank ON Products(Rank);\n")
	configPath := filepath.Join(dir, "querygen.yaml")
	writeTestFile(t, configPath, `
version: v1alpha
go:
  package: demo
emit:
  spanner:
    mutations: true
    dml: true
catalogs:
- name: app
  kind: spanner
  ddl: spanner.sql
- name: analytics
  kind: bigquery
  bindings:
    external_query_connections:
    - name: app_conn
      id: example-project.us.example-connection
      spanner_catalog: app
queries:
- name: Shared
  catalog: analytics
  kind: external_query
  binding: app_conn
  inner_sql: SELECT Id FROM Products WHERE Rank = 1
  result:
    struct: SharedRow
writes:
- name: Shared
  catalog: app
  table: Products
  operation: update
  input: ProductWrite
  key: [Id]
  update:
    columns: [Label]
- name: Upsert
  catalog: app
  table: Products
  operation: upsert
  input: ProductUpsert
  key: [Id]
  insert:
    columns: [Id, Label]
  update:
    columns: [Label]
`)
	load := func(t *testing.T) (querygen.QueryCodegenConfig, *querygen.QueryCodegenPlan) {
		t.Helper()
		config, err := readConfig(configPath)
		if err != nil {
			t.Fatal(err)
		}
		plan := querygen.BuildQueryCodegenReportPlan(config, dir)
		for _, query := range plan.Queries {
			if query.PlanningError != "" {
				t.Fatalf("%s: %s", query.Name, query.PlanningError)
			}
		}
		return config, plan
	}
	const update = "UPDATE `Products` SET `Label` = @Label WHERE `Id` = @Id"
	report := func(t *testing.T, config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan) (planReport, *seekComparisonFixtureAnalyzer) {
		t.Helper()
		analyzer := &seekComparisonFixtureAnalyzer{plan: &spannerpb.QueryPlan{}}
		open := func(context.Context, spanemuboost.RuntimeHandle, querygen.QueryCodegenSchema, string, *spanalyzer.ProtoDescriptorSet, planReportOptimizer) (planReportAnalyzer, error) {
			return analyzer, nil
		}
		opts := planReportOptions{Backend: "omni", Format: reference.FormatCurrent, RenderMode: reference.RenderModePlan}
		got, err := buildPlanReportWithAnalyzer(t.Context(), config, plan, dir, opts, nil, open)
		if err != nil {
			t.Fatal(err)
		}
		return got, analyzer
	}

	t.Run("ordinary report", func(t *testing.T) {
		config, plan := load(t)
		got, analyzer := report(t, config, plan)
		byID := map[string]planReportQuery{}
		var ids []string
		for _, query := range got.Queries {
			byID[query.TargetID] = query
			ids = append(ids, query.TargetID)
		}
		write, ok := byID["write/Shared"]
		if !ok || write.Scope != "write" || write.Catalog != "app" || write.SQL != update {
			t.Fatalf("write target = %+v (targets %v)", write, ids)
		}
		if inner, ok := byID["query/Shared#inner"]; !ok || inner.SQL != "SELECT Id FROM Products WHERE Rank = 1" {
			t.Fatalf("external query inner target = %+v (targets %v)", inner, ids)
		}
		for i, stmt := range analyzer.statements {
			if analyzer.dml[i] == strings.HasPrefix(stmt.SQL, "SELECT") {
				t.Errorf("statement %q submitted with dml=%v", stmt.SQL, analyzer.dml[i])
			}
		}
	})

	t.Run("extraction manifest", func(t *testing.T) {
		config, plan := load(t)
		manifest := `{"version":"v1alpha1","origins":[{"target_id":"write/Shared","sql_sha256":"` + planReportDigest(update) + `","source":"app/store.go","fidelity":"verbatim"}]}`
		if err := os.WriteFile(filepath.Join(dir, "extraction.json"), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readExtractionManifest(dir, "extraction.json", config, plan); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("index comparison", func(t *testing.T) {
		config, plan := load(t)
		var static map[string]spanalyzer.MutationCountReport
		for _, write := range plan.Writes {
			if write.Name == "Shared" {
				static = write.MutationCounts
			}
		}
		if len(static) == 0 {
			t.Fatal("fixture must carry static mutation counts")
		}
		if err := prepareIndexComparison(config, plan, dir, "write/Shared", "", 0); err != nil {
			t.Fatal(err)
		}
		got, analyzer := report(t, config, plan)
		if len(got.Queries) != 3 || !slices.Equal(analyzer.dml, []bool{true, true, true}) {
			t.Fatalf("queries = %d, dml = %v", len(got.Queries), analyzer.dml)
		}
		for i, query := range got.Queries {
			if query.Scope != "write" || !strings.HasPrefix(query.TargetID, "write/Shared/variant/") ||
				!strings.HasPrefix(analyzer.statements[i].SQL, "UPDATE Products") {
				t.Fatalf("variant %d = %s %s %q", i, query.Scope, query.TargetID, analyzer.statements[i].SQL)
			}
			// FORCE_INDEX does not change the mutations, so the static
			// counts of the selected write are retained on every variant.
			if len(query.MutationCounts) != len(static) {
				t.Errorf("variant %d mutation counts = %v, want %v", i, query.MutationCounts, static)
			}
		}
	})

	t.Run("upsert rejection uses the public operation", func(t *testing.T) {
		config, plan := load(t)
		err := prepareIndexComparison(config, plan, dir, "write/Upsert", "", 0)
		if err == nil || !strings.Contains(err.Error(), `not "upsert"`) {
			t.Fatalf("err = %v", err)
		}
	})
}
