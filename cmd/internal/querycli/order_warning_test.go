package querycli

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanemuboost"
)

const ledgerChoices = `version: v1alpha
go: {package: db}
catalogs:
- {name: app, kind: spanner, ddl: schema.sql}
queries:
- name: FindLedger
  catalog: app
  kind: sql
  sql: |
    SELECT Id, Amount FROM Ledger WHERE TRUE
    /*?choice:state*/ AND Active /*?end*/
    /*?orderby:sort*/ ORDER BY Id /*?end*/
  params:
  - name: state
    type: STRING
    optional: sql_choice
    default: active
    choices:
      active: ' AND Active'
      inactive: ' AND NOT Active'
  - name: sort
    type: STRING
    optional: orderby_choice
    default: id
    choices:
      id: ' ORDER BY Id'
      amount: ' ORDER BY Amount DESC, Id'
  result: {cardinality: many, struct: LedgerRow}
`

func TestOrdinalInspection(t *testing.T) {
	_, dir, opts := feedbackReportFixture(t)
	writeTestFile(t, filepath.Join(dir, "schema.sql"), "CREATE TABLE Ledger (Id INT64 NOT NULL, Amount INT64, Active BOOL) PRIMARY KEY (Id)")
	configPath := filepath.Join(dir, "querygen.yaml")
	for _, tc := range []struct {
		name, extra         string
		ordinal, suppressed bool
	}{
		{"named", "", false, false},
		{"only noncanonical choice", "", true, false},
		{"suppressed", `rules:
  suppressions:
  - scope: query/FindLedger
    rule: order-by-ordinal
    reason: Intentional column position
`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := ledgerChoices + tc.extra
			if tc.ordinal {
				input = strings.Replace(input, "id: ' ORDER BY Id'", "id: ' ORDER BY 1'", 1)
			}
			writeTestFile(t, configPath, input)
			config, err := readConfig(configPath)
			if err != nil {
				t.Fatal(err)
			}
			model := querygen.BuildQueryCodegenReportPlan(config, dir)
			if len(model.Queries) != 1 || len(model.Queries[0].Variants) != 4 || strings.Contains(model.Queries[0].SQL, "ORDER BY 1") {
				t.Fatalf("expected four analyzed shapes and a named canonical sort, got %+v", model.Queries)
			}
			for _, flag := range []string{"--plan-only=true", "--plan-only=false"} {
				var out, stderr bytes.Buffer
				if err := run([]string{"vet", "--config", configPath, "--output", "json", flag}, &out, &stderr); err != nil {
					t.Fatalf("vet: %v %s %s", err, &out, &stderr)
				}
				var result vetReport
				if err := json.Unmarshal(out.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if len(result.Diagnostics) > 1 || (len(result.Diagnostics) == 1) != tc.ordinal || (len(result.Warnings) > 0) != (tc.ordinal && !tc.suppressed) {
					t.Errorf("vet %s: %+v", flag, result)
				} else if tc.ordinal {
					d := result.Diagnostics[0]
					if d.Name != "FindLedger" || d.Rule != "order-by-ordinal" || d.Severity != "warning" || !d.Suppressible || d.Suppressed != tc.suppressed || (d.Suppression != nil) != tc.suppressed {
						t.Errorf("warning: %+v", d)
					}
				}
			}
			a := &feedbackPlanAnalyzer{}
			open := func(context.Context, spanemuboost.RuntimeHandle, querygen.QueryCodegenSchema, string, *spanalyzer.ProtoDescriptorSet, planReportOptimizer) (planReportAnalyzer, error) {
				return a, nil
			}
			report, err := buildPlanReportWithAnalyzer(t.Context(), config, model, dir, opts, nil, open)
			if err != nil || report.TargetSummary.Planned != 4 || len(a.statements) != 4 {
				t.Fatalf("report: %v %+v", err, report.Queries)
			}
			want := tc.ordinal && !tc.suppressed
			if len(report.Warnings) > 1 || (len(report.Warnings) == 1) != want || len(summarizePlanReport(report).Warnings) != len(report.Warnings) {
				t.Errorf("plan warnings: %+v", report.Warnings)
			} else if want && (report.Warnings[0].ID != "order-by-ordinal" || !strings.Contains(report.Warnings[0].Message, "FindLedger")) {
				t.Errorf("plan warning: %+v", report.Warnings[0])
			}
			report.Warnings = append(report.Warnings, planReportDiagnostic{ID: "plan-report-cleanup-error", Message: "private backend error"})
			matrix := buildPlanOptimizerMatrix(report, optimizerVersions{"4", "9"}, "")
			for _, format := range []string{"json", "yaml", "markdown"} {
				var out bytes.Buffer
				if err := writePlanOptimizerMatrix(&out, format, matrix); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(out.String(), "private backend error") || strings.Contains(out.String(), "order-by-ordinal") != want {
					t.Errorf("%s matrix: %s", format, &out)
				}
			}
			shapes := map[string]bool{}
			for _, stmt := range a.statements {
				if len(stmt.Params) != 0 || strings.Contains(stmt.SQL, "/*?") {
					t.Errorf("unresolved SQL or selector binding: %+v", stmt)
				}
				shapes[stmt.SQL] = true
			}
			if len(shapes) != 4 {
				t.Errorf("expanded shapes: %v", shapes)
			}
		})
	}
}

func TestQueryOrderPosition(t *testing.T) {
	for _, sql := range []string{
		"SELECT x FROM T ORDER BY 1",
		"@{OPTIMIZER_VERSION=9} SELECT x,y FROM T ORDER BY y, /* ordinal */ 1 DESC LIMIT 3",
		"SELECT * FROM (SELECT x FROM T ORDER BY 1 LIMIT 1)",
		"WITH t AS (SELECT 42 AS x ORDER BY 1) SELECT x FROM t",
		"SELECT 2 AS x UNION ALL SELECT 3 AS x ORDER BY 1",
	} {
		if !hasOrderByOrdinal(sql) {
			t.Errorf("missed %q", sql)
		}
	}
	for _, sql := range []string{
		"SELECT x FROM T ORDER BY -1", "SELECT x FROM T ORDER BY +1",
		"SELECT x FROM T ORDER BY (1)", "SELECT x FROM T ORDER BY 1+0",
		"SELECT x FROM T ORDER BY @p", "SELECT x FROM T GROUP BY 1",
		"SELECT x FROM T ORDER BY 1.0", "SELECT x FROM T ORDER BY x LIMIT 1",
		"SELECT ARRAY_AGG(x ORDER BY 1) FROM T", "SELECT SUM(x) OVER (ORDER BY 1) FROM T",
		"SELECT 'ORDER BY 1' FROM T /* ORDER BY 1 */", "SELECT x FROM T ORDER BY 1,",
	} {
		if hasOrderByOrdinal(sql) {
			t.Errorf("unexpected warning for %q", sql)
		}
	}
}

func TestOrdinalComparison(t *testing.T) {
	config, dir, _ := feedbackReportFixture(t)
	const ordinal = "SELECT Id FROM T ORDER BY 1"
	plan := &querygen.QueryCodegenPlan{Queries: []querygen.QueryCodegenPlanQuery{{Name: "List", Catalog: "good", Kind: "sql", SQL: ordinal}}}
	if err := prepareIndexComparison(config, plan, dir, "query/List", "", 0); err != nil {
		t.Fatal(err)
	}
	if n := len(plan.Queries); n != 2 {
		t.Fatalf("want automatic and forced base scans, got %d", n)
	}
	if ds := ordinalDiagnostics(config, plan); len(ds) != 1 {
		t.Errorf("repeated comparison: %+v", ds)
	}
	// A file can also select different variants of the same source query.
	plan.Queries[0].SQL = "SELECT Id FROM T ORDER BY Id"
	if ds := ordinalDiagnostics(config, plan); len(ds) != 1 {
		t.Errorf("later ordinal missed: %+v", ds)
	}
	second := plan.Queries[1]
	second.Name = "Other"
	plan.Queries = append(plan.Queries, second)
	if ds := ordinalDiagnostics(config, plan); len(ds) != 2 || ds[0].Name != "List" || ds[1].Name != "Other" {
		t.Errorf("different sources: %+v", ds)
	}
}
