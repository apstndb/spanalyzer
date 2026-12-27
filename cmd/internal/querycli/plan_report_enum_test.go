package querycli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const planReportUserType = "examples.user.User.UserType"

func enumReportFixture(t *testing.T) (querygen.QueryCodegenConfig, *querygen.QueryCodegenPlan, string, planReportOptions) {
	t.Helper()
	config, dir, opts := feedbackReportFixture(t)
	descriptors, err := filepath.Abs("../../../testdata/protos/complex/complex_descriptors.pb")
	if err != nil {
		t.Fatal(err)
	}
	config.Schemas[0].ProtoDescriptorFiles = []string{descriptors}
	const ddl = "CREATE PROTO BUNDLE (`examples.user.User`, `examples.user.User.UserType`);\n" +
		"CREATE TABLE T (Id `examples.user.User.UserType` NOT NULL, Info `examples.user.User`) PRIMARY KEY (Id)"
	if err := os.WriteFile(filepath.Join(dir, "schema.sql"), []byte(ddl), 0600); err != nil {
		t.Fatal(err)
	}
	model := &querygen.QueryCodegenPlan{}
	for _, tc := range []struct{ name, predicate, typ string }{
		{"Scalar", "Id = @p", "`" + planReportUserType + "`"},
		{"Array", "Id IN UNNEST(@p)", "ARRAY<" + planReportUserType + ">"},
		{"Struct", "Id = @p.kind", "STRUCT<kind " + planReportUserType + ">"},
		{"Nested", "Id IN UNNEST(@p.kinds)", "STRUCT<kinds ARRAY<" + planReportUserType + ">>"},
		{"ArrayOfStruct", "Id IN (SELECT x.kind FROM UNNEST(@p) AS x)", "ARRAY<STRUCT<kind " + planReportUserType + ">>"},
	} {
		model.Queries = append(model.Queries, querygen.QueryCodegenPlanQuery{
			Name: tc.name, Catalog: "good", Kind: "sql", SQL: "SELECT Info.user_id FROM T WHERE " + tc.predicate,
			Params: []querygen.QueryCodegenParam{{Name: "p", Type: tc.typ}},
		})
	}
	opts.DropCreatedDatabases = true
	return config, model, dir, opts
}

func TestPlanReportEnumParameters(t *testing.T) {
	config, model, dir, opts := enumReportFixture(t)
	valid := len(model.Queries)
	// Give both catalogs the same descriptors. Only one activates the enum.
	config.Schemas[1].ProtoDescriptorFiles = config.Schemas[0].ProtoDescriptorFiles
	config.Schemas[1].DDL = "inactive.sql"
	if err := os.WriteFile(filepath.Join(dir, "inactive.sql"), []byte("CREATE PROTO BUNDLE (`examples.user.User`)"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, catalog, typ string }{
		{"Inactive", "bad", planReportUserType},
		{"InactiveNested", "bad", "ARRAY<STRUCT<kind " + planReportUserType + ">>"},
		{"Unknown", "good", planReportUserType + "X"},
		{"Message", "good", "examples.user.User"},
	} {
		model.Queries = append(model.Queries, querygen.QueryCodegenPlanQuery{
			Name: tc.name, Catalog: tc.catalog, Kind: "sql", SQL: "SELECT @p",
			Params: []querygen.QueryCodegenParam{{Name: "p", Type: tc.typ}},
		})
	}
	analyzer := &feedbackPlanAnalyzer{}
	open := func(context.Context, spanemuboost.RuntimeHandle, querygen.QueryCodegenSchema, string, *spanalyzer.ProtoDescriptorSet, planReportOptimizer) (planReportAnalyzer, error) {
		return analyzer, nil
	}
	report, err := buildPlanReportWithAnalyzer(t.Context(), config, model, dir, opts, nil, open)
	if err != nil || report.TargetSummary.Planned != valid || report.TargetSummary.Errors != 4 || len(analyzer.statements) != valid || len(report.Queries) != len(model.Queries) {
		t.Fatalf("planned %d, errors %d, statements %d, err %v", report.TargetSummary.Planned, report.TargetSummary.Errors, len(analyzer.statements), err)
	}
	for _, result := range report.Queries[valid:] {
		if result.Status != "error" || !strings.Contains(result.Error, "unsupported plan-report parameter type") || !strings.Contains(result.Error, "active proto bundle") {
			t.Errorf("%s: expected a parameter error, got %s %s", result.TargetID, result.Status, result.Error)
		}
	}
	// The first declared value is REGULAR = 1 in this proto2 fixture.
	scalar := &spannerpb.Type{Code: spannerpb.TypeCode_ENUM, ProtoTypeFqn: planReportUserType}
	array := &spannerpb.Type{Code: spannerpb.TypeCode_ARRAY, ArrayElementType: scalar}
	field := func(name string, typ *spannerpb.Type) *spannerpb.Type {
		return &spannerpb.Type{Code: spannerpb.TypeCode_STRUCT, StructType: &spannerpb.StructType{
			Fields: []*spannerpb.StructType_Field{{Name: name, Type: typ}},
		}}
	}
	for i, want := range []struct {
		typ   *spannerpb.Type
		value any
	}{
		{scalar, "1"},
		{array, []any{"1"}},
		{field("kind", scalar), []any{"1"}},
		{field("kinds", array), []any{[]any{"1"}}},
		{&spannerpb.Type{Code: spannerpb.TypeCode_ARRAY, ArrayElementType: field("kind", scalar)}, []any{[]any{"1"}}},
	} {
		stmt := analyzer.statements[i]
		value, err := structpb.NewValue(want.value)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := stmt.Params["p"].(spanner.GenericColumnValue)
		if !ok || !proto.Equal(got.Type, want.typ) || !proto.Equal(got.Value, value) {
			t.Errorf("%s: got %v, want %v %v", stmt.SQL, stmt.Params["p"], want.typ, value)
		}
	}
}
