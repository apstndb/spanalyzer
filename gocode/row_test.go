package gocode_test

import (
	"fmt"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/gocode"
	"google.golang.org/protobuf/proto"
)

func ExampleRow() {
	row := &spannerpb.StructType{Fields: []*spannerpb.StructType_Field{
		{Name: "SingerId", Type: &spannerpb.Type{Code: spannerpb.TypeCode_INT64}},
	}}
	source, err := gocode.Row(row, gocode.Options{Package: "singers", Name: "Singer"})
	if err != nil {
		panic(err)
	}
	fmt.Print(string(source))
	// Output:
	// package singers
	//
	// import (
	// 	"cloud.google.com/go/spanner"
	// )
	//
	// type Singer struct {
	// 	SingerId spanner.NullInt64 `spanner:"SingerId"`
	// }
}

func col(name string, typ *spannerpb.Type) *spannerpb.StructType_Field {
	return &spannerpb.StructType_Field{Name: name, Type: typ}
}
func fields(cols ...*spannerpb.StructType_Field) *spannerpb.StructType {
	return &spannerpb.StructType{Fields: cols}
}
func structOf(row *spannerpb.StructType) *spannerpb.Type {
	return &spannerpb.Type{Code: spannerpb.TypeCode_STRUCT, StructType: row}
}
func arrayOf(elem *spannerpb.Type) *spannerpb.Type {
	return &spannerpb.Type{Code: spannerpb.TypeCode_ARRAY, ArrayElementType: elem}
}

func TestRow(t *testing.T) {
	id := &spannerpb.Type{Code: spannerpb.TypeCode_INT64}
	nested := structOf(fields(col("Id", id)))
	shape := fields(col("Items", arrayOf(nested)), col("Pair", nested), col("Ids", arrayOf(id)))
	before := proto.Clone(shape)
	got, err := gocode.Row(shape, gocode.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parser.ParseFile(token.NewFileSet(), "row.go", got, parser.AllErrors); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"package main", "type QueryRow struct", "[]*QueryRowItems", "[]spanner.NullInt64", "*QueryRowPair"} {
		if !strings.Contains(string(got), s) {
			t.Errorf("missing %q in %s", s, got)
		}
	}
	if !proto.Equal(shape, before) {
		t.Error("modified input")
	}
	for _, bad := range []gocode.Options{{Name: "row"}, {Package: "123"}, {Package: "go"}} {
		if got, err := gocode.Row(shape, bad); err == nil || got != nil {
			t.Errorf("accepted options %+v", bad)
		}
	}
}

func TestRowSpannerDecoderTypes(t *testing.T) {
	enum := &spannerpb.Type{Code: spannerpb.TypeCode_ENUM, ProtoTypeFqn: "examples.user.User.UserType"}
	row := fields(
		col("Info", &spannerpb.Type{Code: spannerpb.TypeCode_PROTO, ProtoTypeFqn: "examples.shipping.Order"}),
		col("Status", enum),
		col("History", arrayOf(enum)),
		col("Duration", &spannerpb.Type{Code: spannerpb.TypeCode_INTERVAL}),
	)
	got, err := gocode.Row(row, gocode.Options{})
	if err != nil {
		t.Fatal(err)
	}
	compact := strings.Join(strings.Fields(string(got)), " ")
	for _, want := range []string{"Info []byte", "Status spanner.NullInt64", "History []spanner.NullInt64", "Duration spanner.NullInterval"} {
		if !strings.Contains(compact, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
}

func TestMalformedRow(t *testing.T) {
	id := &spannerpb.Type{Code: spannerpb.TypeCode_INT64}
	cycle := fields()
	cycle.Fields = append(cycle.Fields, col("R", structOf(cycle)))
	for i, row := range []*spannerpb.StructType{
		nil, {}, fields(nil), fields(col("X", nil)), fields(col("", id)), fields(col("$anon", id)), fields(col("A", id), col("a", id)),
		fields(col("X", arrayOf(nil))), fields(col("X", arrayOf(arrayOf(id)))), fields(col("X", structOf(nil))),
		fields(col("X", structOf(fields(nil)))), fields(col("X", &spannerpb.Type{Code: 888})), cycle,
	} {
		if got, err := gocode.Row(row, gocode.Options{}); err == nil || got != nil {
			t.Errorf("accepted malformed row %d", i)
		}
	}
}

func TestRowRejectsAnnotatedTypes(t *testing.T) {
	for _, tt := range []struct {
		code       spannerpb.TypeCode
		annotation spannerpb.TypeAnnotationCode
	}{
		{spannerpb.TypeCode_NUMERIC, spannerpb.TypeAnnotationCode_PG_NUMERIC},
		{spannerpb.TypeCode_JSON, spannerpb.TypeAnnotationCode_PG_JSONB},
		{spannerpb.TypeCode_INT64, spannerpb.TypeAnnotationCode_PG_OID},
		{spannerpb.TypeCode_STRING, spannerpb.TypeAnnotationCode(999)},
	} {
		t.Run(tt.annotation.String(), func(t *testing.T) {
			typ := &spannerpb.Type{Code: tt.code, TypeAnnotation: tt.annotation}
			for _, field := range []*spannerpb.Type{typ, arrayOf(typ), structOf(fields(col("Value", typ)))} {
				source, err := gocode.Row(fields(col("Data", field)), gocode.Options{})
				if err == nil || source != nil || !strings.Contains(err.Error(), "Data") || !strings.Contains(err.Error(), tt.annotation.String()) {
					t.Fatalf("Row with %v returned %q, %v", field, source, err)
				}
			}
			// The same wire code without a dialect annotation remains supported.
			typ.TypeAnnotation = spannerpb.TypeAnnotationCode_TYPE_ANNOTATION_CODE_UNSPECIFIED
			if source, err := gocode.Row(fields(col("Data", typ)), gocode.Options{}); err != nil || len(source) == 0 {
				t.Fatalf("unannotated %v: %v", tt.code, err)
			}
		})
	}
}
