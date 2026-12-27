package analyze_test

import (
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/analyze"
	"github.com/apstndb/spanalyzer/ddl"
)

func TestEnumParametersUseStatementCatalog(t *testing.T) {
	const (
		enum        = "examples.user.User.UserType"
		bundle      = "CREATE PROTO BUNDLE (`examples.user.User`, `" + enum + "`)"
		descriptors = "../testdata/protos/complex/complex_descriptors.pb"
	)
	newAnalyzer := func(sql string, files ...string) *analyze.Analyzer {
		t.Helper()
		s, err := ddl.ParseWithDescriptors("schema.sql", sql, files...)
		if err != nil {
			t.Fatal(err)
		}
		a, err := analyze.New(s, analyze.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	active := newAnalyzer(bundle, descriptors)
	inactive := newAnalyzer("CREATE PROTO BUNDLE (examples.user.User)", descriptors)
	missing := newAnalyzer(bundle)
	for _, tc := range []struct {
		a              *analyze.Analyzer
		sql, name, typ string
		want           spannerpb.TypeCode
		fail           string
	}{
		{active, "SELECT @id", "id", enum, spannerpb.TypeCode_ENUM, ""},
		{inactive, "SELECT @id", "id", enum, 0, "active proto bundle"},
		{missing, "SELECT @id", "id", enum, 0, "descriptor set"},
		{active, "SELECT @id", "id", enum + "X", 0, enum + "X"},
		{active, "SELECT @id", "id", strings.ToLower(enum), 0, strings.ToLower(enum)},
		{active, "SELECT @id", "id", "STRING", spannerpb.TypeCode_STRING, ""},
		{active, "SELECT ?", "", "`" + enum + "`", spannerpb.TypeCode_ENUM, ""},
	} {
		got, err := tc.a.Statement(tc.sql, analyze.Parameter{Name: tc.name, Type: tc.typ})
		if tc.fail != "" {
			if err == nil || !strings.Contains(err.Error(), tc.fail) || got.Shape != analyze.Unknown {
				t.Errorf("%s %s: got %+v, %v, want failure containing %q", tc.sql, tc.typ, got, err, tc.fail)
			}
			continue
		}
		if err != nil || got.Shape != analyze.Row || len(got.RowType.GetFields()) != 1 {
			t.Fatalf("%s %s: got %+v, %v", tc.sql, tc.typ, got, err)
		}
		typ := got.RowType.Fields[0].Type
		if typ.GetCode() != tc.want || (tc.want == spannerpb.TypeCode_ENUM && typ.GetProtoTypeFqn() != enum) {
			t.Errorf("%s %s: field type = %v", tc.sql, tc.typ, typ)
		}
	}
}
