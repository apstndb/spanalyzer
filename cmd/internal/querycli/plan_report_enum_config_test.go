package querycli

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanemuboost"
	"github.com/apstndb/spannerplan/plantree/reference"
)

// Exercise the actual config planner in the cmd module. A prebuilt report
// plan skips analysis and would not detect an outdated root dependency.
func enumConfigFixture(t *testing.T) (config, ddl string) {
	t.Helper()
	dir := t.TempDir()
	ddl = filepath.Join(dir, "schema.sql")
	config = filepath.Join(dir, "config.yaml")
	desc, err := filepath.Abs("../../../testdata/protos/complex/complex_descriptors.pb")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, ddl, "CREATE PROTO BUNDLE (examples.user.User, examples.user.User.UserType);\n"+
		"CREATE TABLE People (Id examples.user.User.UserType NOT NULL, Bucket INT64) PRIMARY KEY(Id);")
	writeTestFile(t, config, `version: v1alpha
go:
  package: db
catalogs:
- name: app
  kind: spanner
  ddl: schema.sql
  proto_descriptors: [`+strconv.Quote(desc)+`]
queries:
- name: EnumKey
  catalog: app
  kind: sql
  sql: SELECT Bucket FROM People WHERE Id=@id
  params:
  - {name: id, type: examples.user.User.UserType}
  result: {struct: BucketRow}
`)
	return config, ddl
}

func TestPlanReportEnumFromConfig(t *testing.T) {
	path, _ := enumConfigFixture(t)
	dir := filepath.Dir(path)
	config, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	plan := querygen.BuildQueryCodegenReportPlan(config, dir)
	analyzer := &feedbackPlanAnalyzer{}
	open := func(context.Context, spanemuboost.RuntimeHandle, querygen.QueryCodegenSchema, string, *spanalyzer.ProtoDescriptorSet, planReportOptimizer) (planReportAnalyzer, error) {
		return analyzer, nil
	}
	opts := planReportOptions{Backend: "omni", Format: reference.FormatCurrent, RenderMode: reference.RenderModePlan}
	report, err := buildPlanReportWithAnalyzer(t.Context(), config, plan, dir, opts, nil, open)
	if err != nil {
		t.Fatal(err)
	}
	if report.TargetSummary.Planned != 1 || report.TargetSummary.Errors != 0 || len(analyzer.statements) != 1 {
		t.Fatalf("summary %+v, statements %d, queries %+v", report.TargetSummary, len(analyzer.statements), report.Queries)
	}
	value, ok := analyzer.statements[0].Params["id"].(spanner.GenericColumnValue)
	if !ok || value.Type.GetCode() != spannerpb.TypeCode_ENUM || value.Type.GetProtoTypeFqn() != planReportUserType || value.Value.GetStringValue() != "1" {
		t.Fatalf("enum parameter = %+v", analyzer.statements[0].Params["id"])
	}
}

func TestProfileConfigPairsRejectEnumBeforeBinding(t *testing.T) {
	path, ddl := enumConfigFixture(t)
	cases := filepath.Join(filepath.Dir(path), "cases.json")
	writeTestFile(t, cases, `{"version":"v1alpha1","cases":[
      {"case_id":"e","target":"query/EnumKey","values":{"id":"not-a-number"}}]}`)
	input := profileConfigInput{ConfigPath: path, Catalog: "app", CasesPath: cases}
	pairs, _, err := profileConfigPairs(input, ddl, ddl)
	if len(pairs) != 0 || err == nil || !strings.Contains(err.Error(), planReportUserType+" requires proto descriptors") {
		t.Fatalf("got %d pairs and error %v, want descriptor error", len(pairs), err)
	}
}
