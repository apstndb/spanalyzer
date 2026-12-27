package main

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestSchemaSuggestIndexesEnumParameters(t *testing.T) {
	const typ = "examples.user.User.UserType"
	const ddl = "CREATE PROTO BUNDLE (`examples.user.User`, `examples.user.User.UserType`); " +
		"CREATE TABLE People (Id `examples.user.User.UserType` NOT NULL, Bucket INT64) PRIMARY KEY(Id);"
	const sql = "SELECT Id FROM People WHERE Id=@id AND Bucket=1; SELECT Id FROM People WHERE Id=@id;"
	desc := filepath.Join("..", "..", "testdata", "protos", "complex", "complex_descriptors.pb")
	r := runDesign(t, ddl, sql, true, "--proto-descriptors-file", desc, "--param", "id="+typ)
	if len(r.Candidates) != 0 || len(r.Queries) != 2 ||
		r.Queries[0].Skipped != "primary_key_prefix" || r.Queries[1].Skipped != "primary_key_prefix" ||
		!reflect.DeepEqual(r.Queries[0].Equality, []designKey{{Name: "Id"}, {Name: "Bucket"}}) ||
		!reflect.DeepEqual(r.Queries[1].Equality, []designKey{{Name: "Id"}}) {
		t.Fatalf("missed ENUM primary key: %+v", r)
	}
}
