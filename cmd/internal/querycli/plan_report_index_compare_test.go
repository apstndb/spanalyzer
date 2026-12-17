package querycli

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/apstndb/spanemuboost"
	"github.com/apstndb/spannerplan/plantree/reference"
)

func TestIndexCompareTargetsOneJoinAlias(t *testing.T) {
	targets := []plancontract.ScanTarget{{Name: "T", Kind: "table", BaseTable: "T"}, {Name: "Idx", Kind: "secondary_index", BaseTable: "T"}}
	sql := "SELECT a.Id FROM T@{FORCE_INDEX=Idx,SCAN_METHOD=BATCH} AS a JOIN T@{FORCE_INDEX=_BASE_TABLE} AS b ON a.Id=b.Id"
	variants, err := indexPlanVariants(sql, "a", 0, targets)
	if err != nil || len(variants) != 3 {
		t.Fatalf("variants = %v, %v", variants, err)
	}
	for _, v := range variants {
		if !strings.Contains(v.sql, "SCAN_METHOD=BATCH") || !strings.Contains(v.sql, "T @{FORCE_INDEX=_BASE_TABLE} AS b") {
			t.Errorf("unrelated hint changed: %s", v.sql)
		}
	}
	if strings.Contains(variants[0].sql, "Idx") || !strings.Contains(variants[2].sql, "FORCE_INDEX=Idx") {
		t.Fatalf("variants = %v", variants)
	}
	for _, ambiguous := range []string{"", "T"} {
		if _, err := indexPlanVariants(sql, ambiguous, 0, targets); err == nil {
			t.Fatalf("accepted ambiguous selector %q", ambiguous)
		}
	}
}

func TestIndexKeyRowsRetainSeekResidualAndUnknown(t *testing.T) {
	pos := int64(0)
	p := planReportAccessPath{AccessPath: plancontract.AccessPath{
		ScanIndex: 4, ScanTarget: "Idx", KeyColumns: []string{"A", "B"},
		SeekKeyPredicates: []plancontract.SeekKeyPredicate{
			{KeyPosition: &pos, Kind: "equality", Expression: "IS_NOT_DISTINCT_FROM($A, @a)"},
			{Kind: "unknown", Expression: "ISNOTNULL($outer)"},
		},
	}, ResidualConditions: []planReportScanCondition{
		{ScanCondition: plancontract.ScanCondition{Expression: "($A = @a)", Columns: []string{"A"}}},
		{ScanCondition: plancontract.ScanCondition{Expression: "($C > 0)", Columns: []string{"C"}}},
	}}
	var b strings.Builder
	writeIndexKeyRows(&b, "variant", p)
	for _, want := range []string{
		"| 4 | Idx | unknown | 0 A | equality IS_NOT_DISTINCT_FROM($A, @a) | ($A = @a) |",
		"| 4 | Idx | unknown | 1 B | - | - |",
		"| 4 | Idx | unknown | Unassigned to a declared key | unknown ISNOTNULL($outer) | ($C > 0) |",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in %s", want, b.String())
		}
	}
}

func TestIndexCompareRegisteredWrites(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"schema.sql": "CREATE TABLE Products (Id INT64 NOT NULL, Label STRING(100), Rank INT64) PRIMARY KEY (Id);\nCREATE INDEX ByRank ON Products(Rank);",
		"querygen.yaml": `version: v1alpha
go:
  package: demo
  out: demo.sql.go
emit:
  spanner:
    mutations: true
    dml: DML
catalogs:
- name: app
  kind: spanner
  ddl: schema.sql
queries:
- name: UpdateLabel
  catalog: app
  kind: sql
  sql: SELECT Id FROM Products WHERE Rank = 1
  result:
    struct: ProductIdRow
writes:
- name: UpdateLabel
  catalog: app
  table: Products
  operation: update
  input: ProductWrite
  key: [Id]
  update:
    columns: [Label]
- name: DeleteLabel
  catalog: app
  table: Products
  operation: delete
  input: ProductKey
  key: [Id]
- name: InsertLabel
  catalog: app
  table: Products
  operation: insert
  input: ProductInsert
  insert:
    columns: [Id, Label]
`,
	}
	for name, body := range files {
		for _, dml := range []string{"true", "false"} {
			if name == "querygen.yaml" {
				body = strings.Replace(files[name], "DML", dml, 1)
			}
			if err := os.MkdirAll(filepath.Join(dir, dml), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, dml, name), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	load := func(dml string) (querygen.QueryCodegenConfig, *querygen.QueryCodegenPlan, string) {
		path := filepath.Join(dir, dml, "querygen.yaml")
		config, err := readConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		return config, querygen.BuildQueryCodegenReportPlan(config, filepath.Dir(path)), filepath.Dir(path)
	}

	for _, tc := range []struct{ target, sql string }{
		{"write/UpdateLabel", "UPDATE Products@{FORCE_INDEX=ByRank} SET Label = @Label WHERE Id = @Id"},
		{"write/DeleteLabel", "DELETE FROM Products@{FORCE_INDEX=ByRank} WHERE Id = @Id"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			config, plan, base := load("true")
			if err := prepareIndexComparison(config, plan, base, tc.target, "", 0); err != nil {
				t.Fatal(err)
			}
			analyzer := &seekComparisonFixtureAnalyzer{plan: &spannerpb.QueryPlan{}}
			open := func(context.Context, spanemuboost.RuntimeHandle, querygen.QueryCodegenSchema, string, *spanalyzer.ProtoDescriptorSet, planReportOptimizer) (planReportAnalyzer, error) {
				return analyzer, nil
			}
			opts := planReportOptions{Backend: "omni", Format: reference.FormatCurrent, RenderMode: reference.RenderModePlan}
			report, err := buildPlanReportWithAnalyzer(t.Context(), config, plan, base, opts, nil, open)
			if err != nil || len(report.Queries) != 3 || len(analyzer.statements) != 3 {
				t.Fatalf("report = %#v, statements = %v, err = %v", report, analyzer.statements, err)
			}
			if !slices.Equal(analyzer.dml, []bool{true, true, true}) || analyzer.statements[2].SQL != tc.sql {
				t.Fatalf("DML = %v, forced statement = %q", analyzer.dml, analyzer.statements[2].SQL)
			}
			for i, label := range []string{"index=optimizer", "index=force:_BASE_TABLE", "index=force:ByRank"} {
				query, stmt := report.Queries[i], analyzer.statements[i]
				if query.Scope != "write" || query.Variant.Label != label ||
					!strings.HasPrefix(query.TargetID, tc.target+"/variant/") || !reflect.DeepEqual(stmt.Params, analyzer.statements[0].Params) {
					t.Fatalf("variant %d = %#v, params %v", i, query, stmt.Params)
				}
			}
			if _, ok := analyzer.statements[0].Params["Id"]; !ok {
				t.Fatalf("write parameters are unbound: %v", analyzer.statements[0].Params)
			}
		})
	}

	for _, tc := range []struct{ dml, target, want string }{
		{"true", "write/InsertLabel", `supports UPDATE and DELETE writes, not "insert"`},
		{"false", "write/UpdateLabel", "mutation-only write has no SQL PLAN target"},
		{"true", "DeleteLabel", "was not found"},
	} {
		config, plan, base := load(tc.dml)
		if err := prepareIndexComparison(config, plan, base, tc.target, "", 0); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s (dml %s): err = %v, want %q", tc.target, tc.dml, err, tc.want)
		}
	}
	// A bare name keeps selecting the query; seek comparison never selects a write.
	config, plan, _ := load("true")
	if selected, id, err := selectComparisonQuery(config, plan, "UpdateLabel", true); err != nil || id != "query/UpdateLabel" || selected.ReportScope != "" {
		t.Errorf("bare name selected %v %q, %v", selected, id, err)
	}
	if _, err := prepareSeekComparison(config, plan, "write/UpdateLabel", []int{1}); err == nil || !strings.Contains(err.Error(), "is a write") {
		t.Errorf("seek comparison of a write: %v", err)
	}
}
