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
