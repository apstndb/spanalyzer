package spanalyzer

import (
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/protobuf/proto"
)

func TestEnumQueryParameters(t *testing.T) {
	const (
		enum        = "examples.user.User.UserType"
		message     = "examples.user.User"
		descriptors = "testdata/protos/complex/complex_descriptors.pb"
		ddl         = "CREATE PROTO BUNDLE (" + message + ", " + enum + ");" +
			"CREATE TABLE People (Id " + enum + " NOT NULL, Bucket INT64) PRIMARY KEY (Id)"
	)
	e := &spannerpb.Type{Code: spannerpb.TypeCode_ENUM, ProtoTypeFqn: enum}
	m := &spannerpb.Type{Code: spannerpb.TypeCode_PROTO, ProtoTypeFqn: message}
	array := func(t *spannerpb.Type) *spannerpb.Type {
		return &spannerpb.Type{Code: spannerpb.TypeCode_ARRAY, ArrayElementType: t}
	}
	for _, tc := range []struct {
		name, typ, sql string
		positional     bool
		want           *spannerpb.Type
	}{
		{"named", enum, "SELECT @user AS result FROM People WHERE Id=@user AND Bucket=1", false, e},
		{"positional", "`" + enum + "`", "SELECT ? AS result", true, e},
		{"positional predicate", enum, "SELECT Id AS result FROM People WHERE Id=? AND Bucket=1", true, e},
		{"array", "ARRAY<" + enum + ">", "SELECT @user AS result", false, array(e)},
		{"struct", "STRUCT<kind " + enum + ">", "SELECT @user.kind AS result", false, e},
		{"mixed nested", "ARRAY<STRUCT<kind " + enum + ", person " + message + ">>", "SELECT ? AS result", true,
			array(&spannerpb.Type{Code: spannerpb.TypeCode_STRUCT, StructType: &spannerpb.StructType{Fields: []*spannerpb.StructType_Field{{Name: "kind", Type: e}, {Name: "person", Type: m}}}})},
		{"message", message, "SELECT @user AS result", false, m},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, err := NewAnalyzerFromDDLWithProtoDescriptorFiles("schema.sql", ddl, []string{descriptors})
			if err != nil {
				t.Fatal(err)
			}
			spec, err := ParseTypeSpec("param", tc.typ)
			if err != nil {
				t.Fatal(err)
			}
			before, err := spec.SpannerPB()
			if err != nil {
				t.Fatal(err)
			}
			if tc.positional {
				err = a.AddPositionalQueryParameter(spec)
			} else {
				err = a.AddQueryParameter("user", spec)
			}
			if err != nil {
				t.Fatalf("register %s: %v", tc.typ, err)
			}
			after, err := spec.SpannerPB()
			if err != nil || !proto.Equal(before, after) {
				t.Fatalf("registration changed the caller's TypeSpec: before %v, after %v, error %v", before, after, err)
			}
			got, err := a.RowTypeForStatement(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.GetFields()) != 1 || !proto.Equal(got.Fields[0].Type, tc.want) {
				t.Errorf("row = %v, want one field of type %v", got, tc.want)
			}
		})
	}
}

// A descriptor can be available even after the enum leaves the bundle.
// The view still projects the field of the active parent message.
func TestEnumParameterBundleBoundary(t *testing.T) {
	const enum = "examples.user.User.UserType"
	const ddl = "CREATE PROTO BUNDLE (examples.user.User, examples.user.User.UserType);" +
		"ALTER PROTO BUNDLE DELETE (examples.user.User.UserType);" +
		"CREATE TABLE People (Id INT64 NOT NULL, Info examples.user.User) PRIMARY KEY (Id);" +
		"CREATE VIEW Kinds SQL SECURITY INVOKER AS SELECT Info.type AS Kind FROM People"
	a, err := NewAnalyzerFromDDLWithProtoDescriptorFiles("schema.sql", ddl, []string{"testdata/protos/complex/complex_descriptors.pb"})
	if err != nil {
		t.Fatal(err)
	}
	row, err := a.RowTypeForStatement("SELECT Kind FROM Kinds")
	if err != nil || len(row.GetFields()) != 1 {
		t.Fatalf("projected enum field: %v, %v", row, err)
	}
	assertEnumField(t, row.Fields[0], "Kind", enum)
	for _, code := range []spannerpb.TypeCode{spannerpb.TypeCode_PROTO, spannerpb.TypeCode_ENUM} {
		leaf := &TypeSpec{Code: code, ProtoTypeFQN: enum}
		if err := a.AddQueryParameter("kind", leaf); err == nil || !strings.Contains(err.Error(), "active proto bundle") {
			t.Errorf("named %s: %v", code, err)
		}
		nested := &TypeSpec{Code: spannerpb.TypeCode_ARRAY, ArrayElement: &TypeSpec{
			Code: spannerpb.TypeCode_STRUCT, StructFields: []StructField{{Name: "kind", Type: leaf}},
		}}
		if err := a.AddPositionalQueryParameter(nested); err == nil || !strings.Contains(err.Error(), "active proto bundle") {
			t.Errorf("nested positional %s: %v", code, err)
		}
	}
}
