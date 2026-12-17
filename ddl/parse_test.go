package ddl_test

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/ddl"
	"github.com/apstndb/spanalyzer/schema"
)

const people = `CREATE TABLE People (
  Tenant INT64 NOT NULL,
  Id INT64 NOT NULL,
  Email STRING(128),
  CreatedAt TIMESTAMP NOT NULL,
  Payload BYTES(MAX)
) PRIMARY KEY(Tenant, Id DESC);
CREATE INDEX ByEmail ON People(Tenant, (LOWER(Email)), CreatedAt DESC) STORING(Payload);
`

func ExampleParse() {
	d, err := ddl.Parse("schema.sql", people)
	if err != nil {
		panic(err)
	}
	i, _ := d.Index("ByEmail")
	fmt.Println(i.Keys[1].Expression, i.Keys[2].Desc, i.Implicit[0].Name)
	fmt.Println(i.ContainsColumns("Tenant", "Id", "Payload"), i.ContainsColumns("Email"))
	// Output:
	// LOWER(Email) true Id
	// true false
}

func TestSchema(t *testing.T) {
	d, err := ddl.Parse("test.sql", people+`CREATE UNIQUE NULL_FILTERED INDEX Early ON People(Id, Email);
 CREATE INDEX Later ON People(CreatedAt) WHERE CreatedAt IS NOT NULL;
 ALTER INDEX Later ADD STORED COLUMN Email;`)
	if err != nil {
		t.Fatal(err)
	}
	p, s := d.DDL()
	if p != "test.sql" || d.SHA256() != fmt.Sprintf("%x", sha256.Sum256([]byte(s))) || !strings.HasPrefix(s, people) {
		t.Fatal("source identity")
	}
	if !slices.Equal(d.TableNames(), []string{"People"}) || !slices.Equal(d.IndexNames(), []string{"ByEmail", "Early", "Later"}) {
		t.Fatal("unexpected objects")
	}
	table, ok := d.Table("People")
	if !ok || len(table.Columns) != 5 || len(table.PrimaryKey) != 2 || !table.PrimaryKey[1].Desc || table.Columns[2].Type.Code != spannerpb.TypeCode_STRING || *table.Columns[2].Length != 128 || !table.Columns[4].Max {
		t.Fatal(table)
	}
	table.Columns[2].Type.Code = 0
	*table.Columns[2].Length = 1
	table.PrimaryKey[0].Name = "changed"
	other, _ := d.Table("People")
	if other.Columns[2].Type.Code != spannerpb.TypeCode_STRING || *other.Columns[2].Length != 128 || other.PrimaryKey[0].Name != "Tenant" {
		t.Error("table changed")
	}
	idx, ok := d.Index("ByEmail")
	if !ok || !slices.Equal(idx.Implicit, []schema.Key{{Name: "Id", Desc: true}}) || idx.ContainsColumns("Email") || !idx.ContainsColumns("id", "pAyLoAd") || idx.ContainsColumns("") {
		t.Fatal(idx)
	}
	idx.Keys[0].Name = "changed"
	idx.StoredColumns[0] = "changed"
	idx.Implicit[0].Name = "changed"
	otherIdx, _ := d.Index("ByEmail")
	if !otherIdx.ContainsColumns("Tenant", "Id", "Payload") {
		t.Error("index changed")
	}
	early, _ := d.Index("Early")
	if !early.Unique || !early.NullFiltered || !slices.Equal(early.Implicit, []schema.Key{{Name: "Tenant"}}) {
		t.Error(early)
	}
	later, _ := d.Index("Later")
	if !later.ContainsColumns("Email") || later.PredicateSQL != "CreatedAt IS NOT NULL" {
		t.Error(later)
	}
	if _, ok := d.Table("INFORMATION_SCHEMA.TABLES"); ok {
		t.Error("undeclared table")
	}
	if _, ok := d.Index("Missing"); ok {
		t.Error("undeclared index")
	}
}
func TestIncompleteIndexes(t *testing.T) {
	for _, sql := range []string{"CREATE INDEX Bad ON Missing(K)", people + "CREATE INDEX Bad ON People(UnknownCol)", people + "CREATE INDEX Bad ON People(Tenant) STORING(UnknownCol)"} {
		if d, err := ddl.Parse("", sql); err == nil || d != nil {
			t.Errorf("invalid DDL accepted: %s", sql)
		}
	}
}
