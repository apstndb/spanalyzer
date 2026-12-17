package mutationcount_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/ddl"
	"github.com/apstndb/spanalyzer/mutationcount"
	"github.com/apstndb/spanalyzer/schema"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const singers = `CREATE TABLE Singers (SingerId INT64 NOT NULL, LastName STRING(40)) PRIMARY KEY(SingerId);
CREATE INDEX ByName ON Singers(LastName);`

func update(name string) *spannerpb.Mutation {
	return &spannerpb.Mutation{Operation: &spannerpb.Mutation_Update{Update: &spannerpb.Mutation_Write{
		Table: "Singers", Columns: []string{"SingerId", "LastName"},
		Values: []*structpb.ListValue{{Values: []*structpb.Value{structpb.NewStringValue("1"), structpb.NewStringValue(name)}}},
	}}}
}

func ExampleAnalyzer_AnalyzeMutations() {
	s, err := ddl.Parse("schema.sql", singers)
	if err != nil {
		panic(err)
	}
	a, err := mutationcount.New(s)
	if err != nil {
		panic(err)
	}
	yes := true
	writes := []*spannerpb.Mutation{update("Lee")}
	for _, prev := range []string{"", "Lee", "Chen"} {
		var opts mutationcount.Options
		if prev != "" {
			opts.Facts = []mutationcount.RowFacts{{Exists: &yes, Old: map[string]any{"LastName": prev}}}
		}
		report, err := a.AnalyzeMutations(writes, opts)
		if err != nil {
			panic(err)
		}
		fmt.Println(report.Effective.Lower, *report.Effective.Upper)
	}
	// Output:
	// 2 4
	// 2 2
	// 4 4
}

func TestTypedCommitMatchesCanonicalJSON(t *testing.T) {
	s, err := ddl.Parse("schema.sql", singers)
	if err != nil {
		t.Fatal(err)
	}
	a, err := mutationcount.New(s)
	if err != nil {
		t.Fatal(err)
	}
	b, err := mutationcount.NewFromDDL(singers)
	if err != nil {
		t.Fatal(err)
	}
	m := update("Lee")
	before := proto.Clone(m)
	got, err := a.AnalyzeMutations([]*spannerpb.Mutation{m}, mutationcount.Options{})
	if err != nil {
		t.Fatal(err)
	}
	want, err := b.AnalyzeMutationsJSON([]byte(`[{"update":{"values":[["1","Lee"]],"columns":["SingerId","LastName"],"table":"Singers"}}]`), mutationcount.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got.SchemaSHA256 != s.SHA256() || !reflect.DeepEqual(got, want) || !proto.Equal(m, before) {
		t.Fatalf("typed %+v, JSON %+v", got, want)
	}
	count := int64(4)
	opts := mutationcount.Options{Observation: &mutationcount.Observation{SchemaSHA256: want.SchemaSHA256, InputSHA256: want.InputSHA256, Scope: want.Scope, Successful: true, Runtime: "test", ObservedAt: "2026-12-01T00:00:00Z", StatsPresent: true, Count: &count}}
	match, err := a.AnalyzeMutations([]*spannerpb.Mutation{m}, opts)
	if err != nil || match.Effective.Lower != 4 || match.Bounds.Count.Lower != 2 {
		t.Fatalf("observed %+v: %v", match, err)
	}
	// A report belongs to its caller even when the measurement came from
	// another API. Editing the report must not change the original statistic.
	*match.Observation.Count = 99
	if count != 4 || *match.Effective.Upper != 4 {
		t.Fatal("observation count aliases a caller-owned count or an interval")
	}
	if _, err := a.AnalyzeMutations([]*spannerpb.Mutation{update("Kim")}, opts); err == nil {
		t.Fatal("accepted an unrelated observation")
	}
	stmts := []string{"UPDATE Singers SET LastName='Lee' WHERE SingerId=1"}
	dml, err := a.AnalyzeDML(stmts, mutationcount.Options{})
	if err != nil {
		t.Fatal(err)
	}
	other, err := b.AnalyzeDML(stmts, mutationcount.Options{})
	if err != nil || !reflect.DeepEqual(dml, other) || dml.Scope == got.Scope {
		t.Fatalf("DML %+v %+v: %v", dml, other, err)
	}
}

type stale struct{ schema.Snapshot }

func (stale) SHA256() string { return "stale" }

func TestMalformedCommitAndUnsupportedSchema(t *testing.T) {
	s, err := ddl.Parse("schema.sql", singers)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mutationcount.New(stale{s}); err == nil {
		t.Fatal("digest mismatch was ignored")
	}
	if _, err := mutationcount.New(nil); err == nil {
		t.Fatal("accepted nil schema")
	}
	expr, err := ddl.Parse("extra.sql", singers+" CREATE INDEX Normalized ON Singers((LOWER(LastName)));")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mutationcount.New(expr); err == nil || !strings.Contains(err.Error(), "expression") {
		t.Fatalf("expression key: %v", err)
	}
	a, err := mutationcount.New(s)
	if err != nil {
		t.Fatal(err)
	}
	bad := update("x")
	bad.GetUpdate().Values[0].Values[1] = nil
	for _, m := range []*spannerpb.Mutation{nil, {}, {Operation: (*spannerpb.Mutation_Insert)(nil)}, {Operation: &spannerpb.Mutation_Update{}}, bad} {
		if _, err := a.AnalyzeMutations([]*spannerpb.Mutation{update("ok"), m}, mutationcount.Options{}); err == nil || !strings.Contains(err.Error(), "mutation 1:") {
			t.Fatalf("missing position: %v", err)
		}
	}
}
