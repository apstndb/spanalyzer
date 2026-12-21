package ddl_test

import (
	"github.com/apstndb/spanalyzer/mutationcount"
	"reflect"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/ddl"
	"github.com/apstndb/spanalyzer/schema"
)

const eventsDDL = `CREATE TABLE Owners(Id INT64 NOT NULL) PRIMARY KEY(Id);
CREATE TABLE Events(Id INT64 NOT NULL, Seq INT64 NOT NULL, Seen TIMESTAMP NOT NULL, Updated TIMESTAMP,
  CONSTRAINT OwnerFK FOREIGN KEY(Id) REFERENCES Owners(Id) NOT ENFORCED)
PRIMARY KEY(Id, Seq DESC), INTERLEAVE IN Owners,
ROW DELETION POLICY (OLDER_THAN(Seen, INTERVAL 30 DAY));
CREATE INDEX BySeen ON Events(Seen);
CREATE INDEX ByOwner ON Events(Id,Seen), INTERLEAVE IN Owners;`

func TestRelationshipHistory(t *testing.T) {
	s, err := ddl.Parse("events.sql", eventsDDL+`
ALTER TABLE Events REPLACE ROW DELETION POLICY (OLDER_THAN(Updated, INTERVAL 7 DAY));
ALTER TABLE Events SET INTERLEAVE IN PARENT Owners;
ALTER TABLE Events SET ON DELETE CASCADE;
ALTER TABLE Events DROP CONSTRAINT OwnerFK;
ALTER TABLE Owners RENAME TO People;
ALTER TABLE Events ADD CONSTRAINT FKNew FOREIGN KEY(Id) REFERENCES People(Id) ON DELETE CASCADE;`)
	if err != nil {
		t.Fatal(err)
	}
	row, ok := s.Table("Events")
	if !ok || row.Interleave == nil || *row.Interleave != (schema.Interleave{Parent: "People", Enforced: true, DeleteAction: "ON DELETE CASCADE"}) || row.RowDeletionPolicy == nil || *row.RowDeletionPolicy != (schema.RowDeletionPolicy{Column: "Updated", Days: 7}) || !row.PrimaryKey[1].Desc {
		t.Fatalf("table=%+v interleave=%+v policy=%+v", row, row.Interleave, row.RowDeletionPolicy)
	}
	want := []schema.ForeignKey{{Name: "FKNew", Columns: []string{"Id"}, Referenced: "People", ReferenceColumns: []string{"Id"}, Enforced: true, DeleteAction: "ON DELETE CASCADE"}}
	if !reflect.DeepEqual(row.ForeignKeys, want) {
		t.Fatalf("keys %+v", row.ForeignKeys)
	}
	global, _ := s.Index("BySeen")
	local, _ := s.Index("ByOwner")
	if global.InterleaveIn != "" || local.InterleaveIn != "People" {
		t.Fatalf("global %+v, local %+v", global, local)
	}
	row.Interleave.Parent = "modified"
	row.RowDeletionPolicy.Days = 999
	row.ForeignKeys[0].Columns[0] = "modified"
	row.ForeignKeys[0].ReferenceColumns[0] = "modified"
	row.ForeignKeys[0].Enforced = false
	again, _ := s.Table("Events")
	if again.Interleave.Parent != "People" || again.RowDeletionPolicy.Days != 7 || !reflect.DeepEqual(again.ForeignKeys, want) {
		t.Fatalf("snapshot aliases %+v", again)
	}
}

func TestRowDeletionPolicyTransitions(t *testing.T) {
	const drop = "ALTER TABLE Events DROP ROW DELETION POLICY;"
	const add = "ALTER TABLE Events ADD ROW DELETION POLICY (OLDER_THAN(Updated, INTERVAL 14 DAY));"
	for _, tc := range []struct {
		sql  string
		want *schema.RowDeletionPolicy
	}{
		{"", &schema.RowDeletionPolicy{Column: "Seen", Days: 30}},
		{drop, nil}, {drop + add, &schema.RowDeletionPolicy{Column: "Updated", Days: 14}},
	} {
		d, err := ddl.Parse("events.sql", eventsDDL+tc.sql)
		if err != nil {
			t.Fatal(err)
		}
		row, _ := d.Table("Events")
		if !reflect.DeepEqual(row.RowDeletionPolicy, tc.want) || row.Interleave == nil || row.Interleave.Enforced || row.Interleave.Parent != "Owners" || row.ForeignKeys[0].Enforced {
			t.Fatalf("%s: %+v", tc.sql, row)
		}
	}
	for _, bad := range []string{
		add, drop + drop,
		drop + "ALTER TABLE Events REPLACE ROW DELETION POLICY (OLDER_THAN(Updated, INTERVAL 9 DAY));",
		drop + "ALTER TABLE Events ADD ROW DELETION POLICY (OLDER_THAN(Seq, INTERVAL 9 DAY));",
		drop + "ALTER TABLE Events ADD ROW DELETION POLICY (OLDER_THAN(Missing, INTERVAL 9 DAY));",
		"ALTER TABLE Events DROP COLUMN Seen;",
		"ALTER TABLE Events ALTER COLUMN Seen STRING(MAX);",
		drop + "ALTER TABLE Events ADD ROW DELETION POLICY (OLDER_THAN(seen, INTERVAL 9 DAY));",
		"ALTER TABLE Events SET ON DELETE CASCADE;",
		"ALTER TABLE Events SET INTERLEAVE IN PARENT Owners ON DELETE CASCADE;",
		"ALTER TABLE Events SET INTERLEAVE IN PARENT Someone;",
	} {
		if _, err := ddl.Parse("events.sql", eventsDDL+bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestInterleavePlacementNamedSchema(t *testing.T) {
	const script = `CREATE SCHEMA app;
CREATE TABLE app.P(Id INT64 NOT NULL) PRIMARY KEY(Id);
CREATE TABLE app.C(Id INT64 NOT NULL, Seq INT64 NOT NULL) PRIMARY KEY(Id, Seq), INTERLEAVE IN PARENT app.P ON DELETE CASCADE;
CREATE INDEX app.BySeq ON app.C(Id,Seq), INTERLEAVE IN app.P;
ALTER TABLE app.C SET INTERLEAVE IN app.P;`
	d, err := ddl.Parse("app.sql", script)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := d.Table("app.C")
	i, _ := d.Index("app.BySeq")
	if c.Interleave == nil || *c.Interleave != (schema.Interleave{Parent: "app.P"}) || i.InterleaveIn != "app.P" {
		t.Fatalf("child=%+v index=%+v", c.Interleave, i)
	}

	if _, err := mutationcount.New(d); err != nil {
		t.Fatal(err)
	}
	_, raw := d.DDL()
	if raw != script {
		t.Fatal("original DDL changed")
	}
	for _, wrong := range []string{
		strings.Replace(script, "PARENT app.P", "PARENT P", 1),
		strings.Replace(script, "Seq), INTERLEAVE IN app.P", "Seq), INTERLEAVE IN P", 1),
		strings.Replace(script, "Seq), INTERLEAVE IN app.P", "Seq), INTERLEAVE IN other.P", 1),
		strings.Replace(script, "Seq), INTERLEAVE IN app.P", "Seq), INTERLEAVE IN app.P.foo", 1),
		script + "ALTER TABLE app.C GARBAGE;",
	} {
		if _, err := ddl.Parse("app.sql", wrong); err == nil {
			t.Errorf("accepted %s", wrong)
		}
	}
	quoted := strings.Replace(script, "Seq), INTERLEAVE IN app.P", "Seq), INTERLEAVE IN `app` /* note */ . `P`", 1)
	q, err := ddl.Parse("app.sql", quoted)
	if err != nil {
		t.Fatal(err)
	}
	if other, _ := q.Index("app.BySeq"); other.InterleaveIn != "app.P" {
		t.Errorf("quoted %s", other.InterleaveIn)
	}
}
