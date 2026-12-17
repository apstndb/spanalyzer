package analyze_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/apstndb/spanalyzer/analyze"
	"github.com/apstndb/spanalyzer/ddl"
)

const singers = `CREATE TABLE Singers (Id INT64 NOT NULL, Name STRING(MAX)) PRIMARY KEY(Id);
CREATE INDEX ByName ON Singers((LOWER(Name)));`

func ExampleAnalyzer_Statement() {
	d, err := ddl.Parse("schema.sql", singers)
	if err != nil {
		panic(err)
	}
	a, err := analyze.New(d, analyze.Options{})
	if err != nil {
		panic(err)
	}
	r, err := a.Statement("SELECT Name FROM Singers WHERE Id=@id", analyze.Parameter{Name: "id", Type: "INT64"})
	if err != nil {
		panic(err)
	}
	fmt.Println(r.Shape, r.RowType.Fields[0].Name, r.RowType.Fields[0].Type.Code)
	// Output:
	// row Name STRING
}
func TestShapes(t *testing.T) {
	d, err := ddl.Parse("", singers)
	if err != nil {
		t.Fatal(err)
	}
	a, err := analyze.New(d, analyze.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.TableNames()) != 1 {
		t.Fatal("system tables leaked into user snapshot")
	}
	for _, tt := range []struct {
		sql    string
		params []analyze.Parameter
		shape  analyze.Shape
		typ    string
	}{
		{"SELECT @x AS x", []analyze.Parameter{{"x", "STRING"}}, analyze.Row, "STRING"},
		{"SELECT @x AS x", nil, analyze.Unknown, ""},
		{"SELECT @x AS x", []analyze.Parameter{{"x", "INT64"}}, analyze.Row, "INT64"},
		{"SELECT ? AS name, ? AS id", []analyze.Parameter{{"", "STRING"}, {"", "INT64"}}, analyze.Row, "STRING"},
		{"SELECT @x AS x", []analyze.Parameter{{"x", "INT64"}, {"X", "STRING"}}, analyze.Unknown, ""},
		{"SELECT @x AS x", []analyze.Parameter{{"x", "INT64"}, {"", "STRING"}}, analyze.Unknown, ""},
		{"SELECT @x AS x", []analyze.Parameter{{"x", "INT64"}, {"y", "BAD TYPE"}}, analyze.Unknown, ""},
		{"SELECT @x AS x", nil, analyze.Unknown, ""},
		{"SELECT AS VALUE 1", nil, analyze.ValueTable, "INT64"},
		{"SELECT AS STRUCT Id FROM Singers", nil, analyze.ValueTable, "STRUCT"},
		{"UPDATE Singers SET Name='B' WHERE Id=1", nil, analyze.NoRows, ""},
		{"UPDATE Singers SET Name='B' WHERE Id=1 THEN RETURN Name", nil, analyze.Row, "STRING"},
		{"SELECT Id FROM Singers WHERE FALSE", nil, analyze.Row, "INT64"},
		{"SELECT * FROM Missing", nil, analyze.Unknown, ""},
	} {
		got, err := a.Statement(tt.sql, tt.params...)
		if got.Shape != tt.shape || (err != nil) != (tt.shape == analyze.Unknown) {
			t.Errorf("%s: got %s (%v), want %s", tt.sql, got.Shape, err, tt.shape)
			continue
		}
		if tt.typ == "" {
			if got.RowType != nil {
				t.Errorf("unexpected type for %s", tt.sql)
			}
			continue
		}
		if len(got.RowType.GetFields()) == 0 || got.RowType.Fields[0].Type.Code.String() != tt.typ {
			t.Errorf("%s: %v", tt.sql, got.RowType)
		}
	}
}
func TestProto(t *testing.T) {
	sql, err := os.ReadFile("../testdata/order-proto-schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	d, err := ddl.ParseWithDescriptors("orders", string(sql), "../testdata/protos/order_descriptors.pb")
	if err != nil {
		t.Fatal(err)
	}
	a, err := analyze.New(d, analyze.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Statement("SELECT OrderInfo.order_number FROM Orders")
	if err != nil || got.Shape != analyze.Row || len(got.RowType.GetFields()) != 1 || got.RowType.Fields[0].Type.Code.String() != "STRING" {
		t.Fatalf("%+v: %v", got, err)
	}
}

func TestStrictNameResolutionPerStatement(t *testing.T) {
	s, err := ddl.Parse("", singers)
	if err != nil {
		t.Fatal(err)
	}
	strict, err := analyze.New(s, analyze.Options{StrictNameResolution: true})
	if err != nil {
		t.Fatal(err)
	}
	loose, err := analyze.New(s, analyze.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []*analyze.Analyzer{strict, loose, strict} {
		if _, err := a.Statement("SELECT Name FROM Singers"); (err != nil) != (a == strict) {
			t.Fatalf("strict %t: %v", a == strict, err)
		}
		if _, err := a.Statement("SELECT s.Name FROM Singers AS s"); err != nil {
			t.Fatal(err)
		}
	}
}
