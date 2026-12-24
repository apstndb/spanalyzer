package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/ddl"
)

type designKey struct {
	Name       string
	Expression string
	Desc       bool
}
type designCandidate struct {
	Advisories []struct {
		Code, Message string
		Columns       []string
	}
	Keys, Implicit []designKey
	Queries        []int
	Stored         []string         `json:"storing_candidates"`
	Columns        map[string][]int `json:"storing_candidate_queries"`
	Existing       []string         `json:"matching_indexes"`
	SQL            string           `json:"create_index_sql"`
}
type designReport struct {
	Queries []struct {
		Ordinal        int
		Skipped        string
		Equality       []designKey
		Ranges         []designKey `json:"range"`
		Order          []designKey `json:"order_by"`
		Groups         []designKey `json:"group_by"`
		Unhandled      int         `json:"unhandled_predicates"`
		UnhandledOrder bool        `json:"unhandled_order_by"`
		UnhandledGroup bool        `json:"unhandled_group_by"`
	}
	Candidates []designCandidate
}

const peopleDDL = `CREATE TABLE People (
  Id INT64 NOT NULL, TenantId INT64 NOT NULL, Email STRING(80),
  CreatedAt TIMESTAMP NOT NULL, Bucket INT64, DisplayName STRING(100)
) PRIMARY KEY (Id);`

func runDesign(t *testing.T, ddlSQL, sql string, file bool, args ...string) designReport {
	t.Helper()
	flags := []string{"schema", "inspect", "--ddl", "-", "--table", "People", "--suggest-indexes"}
	if file {
		path := filepath.Join(t.TempDir(), "workload.sql")
		if err := os.WriteFile(path, []byte(sql), 0600); err != nil {
			t.Fatal(err)
		}
		flags = append(flags, "--sql-file", path)
	} else {
		flags = append(flags, "--sql", sql)
	}
	code, out, diag := invoke(ddlSQL, append(flags, args...)...)
	var res struct {
		Tables []struct {
			Design *designReport `json:"index_design"`
		}
	}
	if code != 0 || diag != "" || json.Unmarshal([]byte(out), &res) != nil || len(res.Tables) != 1 || res.Tables[0].Design == nil {
		t.Fatalf("exit %d: %s %s", code, out, diag)
	}
	if strings.Contains(out, "PRIVATE_INPUT") {
		t.Fatalf("leaked input literal: %s", out)
	}
	report := *res.Tables[0].Design
	for _, c := range report.Candidates {
		if c.SQL != "" {
			if _, err := ddl.Parse("design.sql", ddlSQL+"\n"+c.SQL); err != nil {
				t.Fatalf("%s: %v", c.SQL, err)
			}
		}
	}
	return report
}

func TestSchemaSuggestIndexesPage(t *testing.T) {
	const page = "SELECT Id, CreatedAt FROM People p WHERE p.TenantId=@tenant AND LOWER(p.Email)=@email ORDER BY p.CreatedAt DESC, p.Id LIMIT 5"
	for _, tc := range []struct {
		pk       string
		order    string
		explicit bool
		implicit designKey
	}{
		{"Id", "p.Id", false, designKey{Name: "Id"}},
		{"Bucket, Id", "p.Id", true, designKey{Name: "Bucket"}},
		{"Id", "p.Id DESC", true, designKey{}},
		{"Id DESC", "p.Id DESC", false, designKey{Name: "Id", Desc: true}},
	} {
		sql := strings.Replace(page, "p.Id LIMIT", tc.order+" LIMIT", 1)
		r := runDesign(t, strings.Replace(peopleDDL, "PRIMARY KEY (Id)", "PRIMARY KEY ("+tc.pk+")", 1), sql, false, "--param", "tenant=INT64", "--param", "email=STRING")
		if len(r.Candidates) != 1 || len(r.Queries) != 1 {
			t.Fatalf("missing design: %+v", r)
		}
		c := r.Candidates[0]
		want := []designKey{{Name: "TenantId"}, {Expression: "LOWER(Email)"}, {Name: "CreatedAt", Desc: true}}
		if tc.explicit {
			want = append(want, designKey{Name: "Id", Desc: strings.HasSuffix(tc.order, " DESC")})
		}
		implicit := []designKey{}
		if tc.implicit.Name != "" {
			implicit = append(implicit, tc.implicit)
		}
		if !reflect.DeepEqual(c.Keys, want) || !reflect.DeepEqual(c.Implicit, implicit) || len(c.Stored) != 0 || c.SQL == "" || len(r.Queries[0].Equality) != 2 || len(r.Queries[0].Order) != 2 {
			t.Errorf("%s / %s: %+v", tc.pk, sql, r)
		}
	}
}

func TestSchemaSuggestIndexesWorkload(t *testing.T) {
	const sql = `SELECT DisplayName FROM People WHERE LOWER(Email)='PRIVATE_INPUT' AND TenantId=1 ORDER BY CreatedAt DESC,Id;
SELECT Email FROM People WHERE TenantId=2 AND LOWER(Email)='b' ORDER BY CreatedAt DESC, Id;
SELECT Bucket FROM People WHERE TenantId=2 AND LOWER(Email)='c' ORDER BY CreatedAt DESC, Id;
SELECT DisplayName FROM People WHERE Id=1;
SELECT * FROM People;`
	r := runDesign(t, peopleDDL, sql, true)
	if len(r.Candidates) != 1 || len(r.Queries) != 5 {
		t.Fatalf("%+v", r)
	}
	c := r.Candidates[0]
	if !reflect.DeepEqual(c.Queries, []int{1, 2, 3}) || !reflect.DeepEqual(c.Stored, []string{"Email", "Bucket", "DisplayName"}) ||
		!reflect.DeepEqual(c.Columns, map[string][]int{"Email": {2}, "Bucket": {3}, "DisplayName": {1}}) ||
		r.Queries[3].Skipped != "primary_key_prefix" || r.Queries[4].Skipped != "no_key" {
		t.Fatalf("%+v", r)
	}
}

func TestSchemaSuggestIndexesRangeAndGrouping(t *testing.T) {
	r := runDesign(t, peopleDDL, `SELECT DisplayName FROM People WHERE TenantId = 42 AND Bucket BETWEEN 2 AND 6 ORDER BY CreatedAt DESC, Id LIMIT 5`, false)
	if len(r.Candidates) != 2 || len(r.Queries[0].Ranges) != 1 {
		t.Fatalf("%+v", r)
	}
	if !reflect.DeepEqual(r.Candidates[0].Keys, []designKey{{Name: "TenantId"}, {Name: "Bucket"}}) ||
		!reflect.DeepEqual(r.Candidates[0].Stored, []string{"CreatedAt", "DisplayName"}) ||
		!reflect.DeepEqual(r.Candidates[1].Keys, []designKey{{Name: "TenantId"}, {Name: "CreatedAt", Desc: true}}) ||
		!reflect.DeepEqual(r.Candidates[1].Stored, []string{"Bucket", "DisplayName"}) {
		t.Fatalf("%+v", r)
	}
	r = runDesign(t, peopleDDL, `SELECT Bucket, COUNT(CreatedAt), COUNT(Email) FROM People WHERE TenantId=1 GROUP BY Bucket`, false)
	if len(r.Candidates) != 1 || len(r.Queries[0].Groups) != 1 ||
		!reflect.DeepEqual(r.Candidates[0].Stored, []string{"Email"}) || !reflect.DeepEqual(r.Candidates[0].Keys, []designKey{{Name: "TenantId"}, {Name: "Bucket"}}) {
		t.Fatalf("%+v", r)
	}
}

func TestSchemaSuggestIndexesHintsAndExisting(t *testing.T) {
	const ddlSQL = peopleDDL + `
CREATE INDEX ByFold ON People(TenantId, (lower(email)), CreatedAt DESC, Id);
CREATE INDEX IdxSuggested1 ON People(DisplayName);
CREATE NULL_FILTERED INDEX Filtered ON People(Bucket);`
	const workload = `SELECT DisplayName FROM People@{FORCE_INDEX=ByFold}
  WHERE TenantId=1 AND LOWER(Email)='a' ORDER BY CreatedAt DESC, Id;
SELECT Id FROM People@{FORCE_INDEX=_BASE_TABLE} WHERE Bucket=2;
SELECT Bucket FROM People WHERE Bucket IS NULL;`
	r := runDesign(t, ddlSQL, workload, true)
	if len(r.Candidates) != 2 {
		t.Fatalf("%+v", r)
	}
	if c := r.Candidates[0]; !reflect.DeepEqual(c.Existing, []string{"ByFold"}) || c.SQL != "" || !reflect.DeepEqual(c.Stored, []string{"DisplayName"}) {
		t.Errorf("existing expression layout: %+v", c)
	}
	if c := r.Candidates[1]; len(c.Existing) > 0 || c.SQL != "CREATE INDEX IdxSuggested2 ON People (Bucket);" || !reflect.DeepEqual(c.Queries, []int{2, 3}) {
		t.Errorf("partial or conflicting index: %+v", c)
	}
	r = runDesign(t, ddlSQL, workload, true, "--force-index-mode", "respect")
	if len(r.Candidates) != 1 || !reflect.DeepEqual(r.Candidates[0].Queries, []int{3}) || r.Queries[0].Skipped != "forced_index" || r.Queries[1].Skipped != "forced_index" {
		t.Fatalf("%+v", r)
	}
}

func TestSchemaSuggestIndexesConservative(t *testing.T) {
	const sql = `SELECT Id FROM People WHERE Bucket=Id;
SELECT Id FROM People WHERE TenantId=5 OR Bucket>9;
SELECT Id FROM People WHERE COALESCE(Email,'PRIVATE_INPUT')='test';
SELECT p.Id FROM People p JOIN People other ON p.Id=other.Id WHERE other.Bucket=2;
SELECT Id FROM People WHERE EXISTS (SELECT 1 FROM People WHERE Bucket=4);
SELECT Id FROM (SELECT Id, Bucket FROM People LIMIT 1) WHERE Bucket=10;
SELECT Id FROM People WHERE TenantId=3 AND (Bucket=1 OR DisplayName='test');`
	r := runDesign(t, peopleDDL, sql, true)
	if len(r.Queries) != 7 || len(r.Candidates) != 1 || !reflect.DeepEqual(r.Candidates[0].Queries, []int{7}) || !reflect.DeepEqual(r.Candidates[0].Stored, []string{"Bucket", "DisplayName"}) {
		t.Fatalf("%+v", r)
	}
	for i, want := range []string{"no_key", "no_key", "no_key", "unsupported_query", "unsupported_query", "unsupported_query", ""} {
		if r.Queries[i].Skipped != want {
			t.Errorf("statement %d: %+v", i+1, r.Queries[i])
		}
	}
}

func TestSchemaSuggestIndexesAliasAndDirection(t *testing.T) {
	const sql = `SELECT Id, UPPER(Email) AS folded FROM People WHERE 7=TenantId AND 5<Bucket AND Bucket<9 ORDER BY Bucket DESC, folded, 1;
SELECT Id, UPPER(Email) FROM People WHERE TenantId=1 AND Bucket>=4 ORDER BY Bucket DESC, 2, 1;`
	r := runDesign(t, peopleDDL, sql, true)
	if len(r.Candidates) != 1 || len(r.Queries[0].Ranges) != 1 || len(r.Queries[0].Order) != 3 {
		t.Fatalf("%+v", r)
	}
	c := r.Candidates[0]
	if !reflect.DeepEqual(c.Keys, []designKey{{Name: "TenantId"}, {Name: "Bucket", Desc: true}, {Expression: "UPPER(Email)"}}) ||
		len(c.Stored) != 0 || !reflect.DeepEqual(c.Queries, []int{1, 2}) {
		t.Errorf("%+v", c)
	}
}

func TestSchemaSuggestIndexesLimitsAndFlags(t *testing.T) {
	code, out, diag := invoke(peopleDDL, "schema", "inspect", "--ddl", "-", "--table", "People", "--suggest-indexes")
	if code != 2 || out != "" || !strings.Contains(diag, "--sql or --sql-file") {
		t.Fatalf("%d %s %s", code, out, diag)
	}
	code, out, diag = invoke(peopleDDL, "schema", "inspect", "--ddl", "-", "--table", "People", "--sql", "SELECT Id FROM People WHERE Bucket=2")
	if code != 0 || strings.Contains(out, "index_design") {
		t.Fatalf("%d %s %s", code, out, diag)
	}
	var columns, terms []string
	for _, name := range strings.Fields("C1 C2 C3 C4 C5 C6 C7 C8 C9 C10 C11 C12 C13 C14 C15 C16") {
		columns = append(columns, name+" INT64")
		terms = append(terms, name+"=1")
	}
	d := "CREATE TABLE People(Id INT64 NOT NULL," + strings.Join(columns, ",") + ") PRIMARY KEY (Id);"
	r := runDesign(t, d, "SELECT Id FROM People WHERE "+strings.Join(terms, " AND "), false)
	if len(r.Candidates) != 0 || r.Queries[0].Skipped != "key_column_limit" {
		t.Fatal(r)
	}
	r = runDesign(t, d, "SELECT Id FROM People WHERE "+strings.Join(terms[:15], " AND "), false)
	if len(r.Candidates) != 1 || len(r.Candidates[0].Keys) != 15 || len(r.Candidates[0].Implicit) != 1 {
		t.Fatal(r)
	}
}

func TestSchemaSuggestIndexesGroupRangeAndPK(t *testing.T) {
	sql := `SELECT Bucket, COUNT(*) FROM People WHERE TenantId=1 GROUP BY Bucket ORDER BY Bucket DESC;`
	r := runDesign(t, peopleDDL, sql, false)
	want := []designKey{{Name: "TenantId"}, {Name: "Bucket", Desc: true}}
	if len(r.Candidates) != 1 || !reflect.DeepEqual(r.Candidates[0].Keys, want) {
		t.Errorf("should share grouping and ordering: %+v", r)
	}
	d := strings.Replace(peopleDDL, "PRIMARY KEY (Id)", "PRIMARY KEY (Bucket DESC, TenantId, Id DESC)", 1)
	r = runDesign(t, d, `SELECT Id FROM People WHERE Bucket>=10;
	SELECT Id FROM People WHERE TenantId=1 AND Bucket=4 ORDER BY Id DESC;
	SELECT Bucket, COUNT(*) FROM People GROUP BY Bucket;
	SELECT Bucket FROM People WHERE CreatedAt IS NULL;
	SELECT Id FROM People WHERE Bucket IS NULL;`, true)
	for i, want := range []string{"primary_key_prefix", "primary_key_prefix", "primary_key_prefix", "null_test_on_not_null", "primary_key_prefix"} {
		if r.Queries[i].Skipped != want {
			t.Errorf("#%d: %+v", i+1, r.Queries[i])
		}
	}
	if len(r.Candidates) != 0 {
		t.Errorf("unexpected secondary index %+v", r.Candidates)
	}
}

func TestSchemaSuggestIndexesPartial(t *testing.T) {
	file := filepath.Join(t.TempDir(), "partial.sql")
	const sql = `SELECT Email FROM People WHERE Bucket=1;
SELECT BadColumn FROM People;
SELECT DisplayName FROM People WHERE Bucket=2;`
	if err := os.WriteFile(file, []byte(sql), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, diag := invoke(peopleDDL, "schema", "inspect", "--ddl", "-", "--table", "People", "--suggest-indexes", "--sql-file", file)
	var result struct {
		Tables []struct {
			Design designReport `json:"index_design"`
		}
		Workload struct{ Complete bool }
	}
	if code != 1 || diag == "" || json.Unmarshal([]byte(out), &result) != nil || result.Workload.Complete || len(result.Tables) != 1 {
		t.Fatalf("%d %s %s", code, out, diag)
	}
	r := result.Tables[0].Design
	if len(r.Queries) != 2 || r.Queries[1].Ordinal != 3 || len(r.Candidates) != 1 || !reflect.DeepEqual(r.Candidates[0].Columns, map[string][]int{"Email": {1}, "DisplayName": {3}}) {
		t.Fatalf("lost original statement ordinals: %+v", r)
	}
}

func TestSchemaSuggestIndexesQuotedNames(t *testing.T) {
	d := "CREATE TABLE People (Id INT64, `Group` STRING(20), `Order` STRING(50)) PRIMARY KEY (Id);"
	sql := "SELECT `Order` FROM People WHERE UPPER(`Group`)='PRIVATE_INPUT'"
	r := runDesign(t, d, sql, false)
	if len(r.Candidates) != 1 || r.Candidates[0].SQL != "CREATE INDEX IdxSuggested1 ON People ((UPPER(`Group`))) STORING (`Order`);" || !reflect.DeepEqual(r.Candidates[0].Columns, map[string][]int{"Order": {1}}) {
		t.Fatalf("%+v", r)
	}
	r = runDesign(t, d+r.Candidates[0].SQL, sql, false)
	if len(r.Candidates) != 1 || len(r.Candidates[0].Existing) != 1 || r.Candidates[0].SQL != "" {
		t.Fatalf("repeated suggestion after applying draft to DDL: %+v", r)
	}
}

func TestSchemaSuggestIndexesTypeEligibility(t *testing.T) {
	const sql = "SELECT Id FROM People WHERE Id=@id AND Bucket=1; SELECT Id FROM People WHERE Id=@id;"
	d := strings.Replace(peopleDDL, "Id INT64", "Id UUID", 1)
	r := runDesign(t, d, sql, true, "--param", "id=UUID")
	if len(r.Candidates) != 0 || len(r.Queries) != 2 ||
		r.Queries[0].Skipped != "primary_key_prefix" || r.Queries[1].Skipped != "primary_key_prefix" ||
		!reflect.DeepEqual(r.Queries[0].Equality, []designKey{{Name: "Id"}, {Name: "Bucket"}}) {
		t.Fatalf("missed UUID key: %+v", r)
	}
	const enum = "`examples.user.User.UserType`"
	d = "CREATE PROTO BUNDLE (" + enum + "); " + strings.Replace(peopleDDL, "Id INT64", "Id "+enum, 1)
	desc := filepath.Join("..", "..", "testdata", "protos", "complex", "complex_descriptors.pb")
	r = runDesign(t, d, "SELECT Id FROM People WHERE Id='ADMIN' AND Bucket=1", false, "--proto-descriptors-file", desc)
	if len(r.Candidates) != 0 || r.Queries[0].Skipped != "primary_key_prefix" || len(r.Queries[0].Equality) != 2 {
		t.Fatalf("missed enum key: %+v", r)
	}
	d = strings.Replace(peopleDDL, "Bucket INT64", "Bucket FLOAT32", 1)
	r = runDesign(t, d, "SELECT Id FROM People ORDER BY Bucket", false)
	if len(r.Candidates) != 0 || !r.Queries[0].UnhandledOrder {
		t.Fatalf("invalid FLOAT32 key: %+v", r)
	}
}

func TestSchemaSuggestIndexesCompleteKey(t *testing.T) {
	r := runDesign(t, peopleDDL, `SELECT Id FROM People ORDER BY Id, CreatedAt;
SELECT Id, DisplayName, COUNT(*) FROM People GROUP BY Id, DisplayName;
SELECT Id, DisplayName, COUNT(*) FROM People GROUP BY DisplayName, Id;
SELECT Id, CreatedAt FROM People WHERE TenantId=1 ORDER BY Id, CreatedAt;`, true)
	if len(r.Candidates) != 1 || len(r.Queries) != 4 {
		t.Fatalf("%+v", r)
	}
	for i := 0; i < 3; i++ {
		if r.Queries[i].Skipped != "primary_key_prefix" {
			t.Errorf("query %d: %+v", i+1, r.Queries[i])
		}
	}
	c := r.Candidates[0]
	if !reflect.DeepEqual(c.Keys, []designKey{{Name: "TenantId"}}) || !reflect.DeepEqual(c.Implicit, []designKey{{Name: "Id"}}) ||
		!reflect.DeepEqual(c.Stored, []string{"CreatedAt"}) || !reflect.DeepEqual(c.Queries, []int{4}) || len(r.Queries[3].Order) != 2 {
		t.Fatalf("terms after unique key: %+v", r)
	}
	composite := strings.Replace(peopleDDL, "PRIMARY KEY (Id)", "PRIMARY KEY (TenantId, Id DESC)", 1)
	r = runDesign(t, composite, `SELECT Id FROM People WHERE TenantId=2 ORDER BY Id DESC, DisplayName;
SELECT Id FROM People ORDER BY TenantId, DisplayName, Id DESC, CreatedAt;`, true)
	if len(r.Candidates) != 1 || r.Queries[0].Skipped != "primary_key_prefix" ||
		!reflect.DeepEqual(r.Candidates[0].Keys, []designKey{{Name: "TenantId"}, {Name: "DisplayName"}}) ||
		!reflect.DeepEqual(r.Candidates[0].Implicit, []designKey{{Name: "Id", Desc: true}}) {
		t.Fatalf("composite: %+v", r)
	}
}

func TestSchemaSuggestIndexesUnhandledPredicates(t *testing.T) {
	d := strings.Replace(peopleDDL, "Bucket INT64", "IsActive BOOL, Bucket INT64", 1)
	r := runDesign(t, d, `SELECT Id FROM People WHERE Id IN UNNEST(@ids) AND Bucket=1;
SELECT Id FROM People WHERE (Id=4 OR Id=9) AND TenantId=3;
SELECT Id FROM People WHERE Bucket=3 AND CreatedAt>=TIMESTAMP_SUB(CURRENT_TIMESTAMP(), INTERVAL 1 DAY);
SELECT Id FROM People WHERE Bucket=1 AND IsActive AND STARTS_WITH(DisplayName,'PRIVATE_INPUT');
SELECT Id FROM People WHERE Bucket=1 AND (DisplayName='PRIVATE_INPUT' OR IsActive);
SELECT * FROM (SELECT Id+1 AS expr, Bucket FROM People) WHERE Bucket=1 AND expr=2;`, true, "--param", "ids=ARRAY<INT64>")
	if len(r.Candidates) != 1 || !reflect.DeepEqual(r.Candidates[0].Queries, []int{3, 4, 5, 6}) ||
		!reflect.DeepEqual(r.Candidates[0].Stored, []string{"CreatedAt", "IsActive", "DisplayName"}) {
		t.Fatalf("%+v", r)
	}
	for i, want := range []int{1, 1, 1, 2, 1, 1} {
		q := r.Queries[i]
		if q.Unhandled != want || (q.Skipped == "unresolved_primary_key_filter") != (i == 0 || i == 1) {
			t.Errorf("query %d: %+v", i+1, q)
		}
	}
}

func TestSchemaSuggestIndexesOuterClauses(t *testing.T) {
	r := runDesign(t, peopleDDL, `SELECT * FROM (SELECT DisplayName FROM People ORDER BY DisplayName) ORDER BY LENGTH(DisplayName);
SELECT Id, COUNT(*) FROM People GROUP BY Id HAVING Id=3;
SELECT Id, COUNT(*) FROM People GROUP BY ROLLUP(Id) HAVING Id IS NULL;
SELECT Id, COUNT(*) FROM People GROUP BY GROUPING SETS ((Id),()) HAVING Id IS NULL;
SELECT LENGTH(Email), COUNT(*) FROM People GROUP BY LENGTH(Email);`, true)
	if len(r.Candidates) != 0 || len(r.Queries) != 5 || !r.Queries[0].UnhandledOrder || len(r.Queries[0].Order) != 0 ||
		len(r.Queries[1].Equality) != 0 || r.Queries[1].Unhandled != 1 ||
		r.Queries[2].Skipped != "unsupported_query" || r.Queries[3].Skipped != "unsupported_query" || !r.Queries[4].UnhandledGroup {
		t.Fatalf("leaked inner order or post-aggregate predicate: %+v", r)
	}
}

func TestSchemaSuggestIndexesPrimaryPointAlternatives(t *testing.T) {
	const sql = `SELECT Id FROM People WHERE TenantId=@t
  AND (CreatedAt < @c OR (CreatedAt = @c AND Id > @id))
  ORDER BY CreatedAt DESC, Id LIMIT 10;
SELECT Id FROM People WHERE LOWER(Email)=@e AND Id!=@self;
SELECT Id FROM People WHERE Id IN (3,9) AND Bucket=1;
SELECT Id FROM People WHERE (Id=1 OR TenantId=3) AND Bucket=1;
SELECT Id FROM People WHERE (Id=1 OR (Id=2 AND TenantId=4)) AND Bucket=1;`
	r := runDesign(t, peopleDDL, sql, true, "--param", "t=INT64", "--param", "c=TIMESTAMP", "--param", "id=INT64", "--param", "e=STRING", "--param", "self=INT64")
	if len(r.Candidates) != 3 || len(r.Queries) != 5 ||
		!reflect.DeepEqual(r.Candidates[0].Keys, []designKey{{Name: "TenantId"}, {Name: "CreatedAt", Desc: true}}) ||
		!reflect.DeepEqual(r.Candidates[1].Keys, []designKey{{Expression: "LOWER(Email)"}}) ||
		!reflect.DeepEqual(r.Candidates[2].Queries, []int{4}) {
		t.Fatalf("lost useful sort, expression or mixed OR: %+v", r)
	}
	for i, q := range r.Queries {
		if q.Unhandled != 1 || (q.Skipped == "unresolved_primary_key_filter") != (i == 2 || i == 4) {
			t.Errorf("query %d: %+v", i+1, q)
		}
	}
	composite := strings.Replace(peopleDDL, "PRIMARY KEY (Id)", "PRIMARY KEY (TenantId, Id)", 1)
	r = runDesign(t, composite, `SELECT Id FROM People WHERE Id IN UNNEST(@ids) AND Bucket=1 AND TenantId=@t;
SELECT Id FROM People WHERE TenantId=@t AND Id IN UNNEST(@ids) AND Bucket=1;
SELECT Id FROM People WHERE Id IN UNNEST(@ids) AND Bucket=1;`, true, "--param", "ids=ARRAY<INT64>", "--param", "t=INT64")
	if len(r.Candidates) != 1 || !reflect.DeepEqual(r.Candidates[0].Queries, []int{3}) ||
		r.Queries[0].Skipped != "unresolved_primary_key_filter" || r.Queries[1].Skipped != "unresolved_primary_key_filter" {
		t.Fatalf("conditional key prefix: %+v", r)
	}
}

func TestSchemaSuggestIndexesOrderingScope(t *testing.T) {
	r := runDesign(t, peopleDDL, `SELECT DisplayName FROM (SELECT DisplayName FROM People ORDER BY DisplayName);
SELECT DisplayName FROM (SELECT DisplayName,TenantId FROM People ORDER BY DisplayName) WHERE TenantId=1;
SELECT DisplayName FROM (SELECT DisplayName FROM People ORDER BY DisplayName LIMIT 8);
SELECT DisplayName FROM People ORDER BY DisplayName;
SELECT DisplayName FROM People ORDER BY DisplayName LIMIT 7;`, true)
	if len(r.Queries) != 5 || r.Queries[0].Skipped != "no_key" || len(r.Queries[0].Order) != 0 || len(r.Queries[1].Order) != 0 ||
		len(r.Candidates) != 2 || !reflect.DeepEqual(r.Candidates[0].Keys, []designKey{{Name: "TenantId"}}) ||
		!reflect.DeepEqual(r.Candidates[1].Keys, []designKey{{Name: "DisplayName"}}) ||
		!reflect.DeepEqual(r.Candidates[1].Queries, []int{3, 4, 5}) {
		t.Fatalf("order scope: %+v", r)
	}
}

func TestSchemaSuggestIndexesComputedBounds(t *testing.T) {
	ddlSQL := strings.Replace(peopleDDL, "Id INT64", "Id UUID", 1)
	r := runDesign(t, ddlSQL, `SELECT Id FROM People WHERE Id = CAST(@id AS UUID) AND Bucket=1;
SELECT Id FROM People WHERE CAST(@id AS UUID) = Id ORDER BY CreatedAt;
SELECT Id FROM People WHERE (Id=CAST(@id AS UUID) OR Id=CAST(@other AS UUID)) AND Bucket=1;
SELECT Id FROM People WHERE Id IN (CAST(@id AS UUID), CAST(@other AS UUID)) AND Bucket=1;`,
		true, "--param", "id=STRING", "--param", "other=STRING")
	if len(r.Candidates) != 0 || len(r.Queries) != 4 {
		t.Errorf("unexpected proposals for primary key casts: %+v", r)
	}
	for _, q := range r.Queries {
		if q.Skipped != "unresolved_primary_key_filter" || q.Unhandled != 1 {
			t.Errorf("expected a primary key guard, got %+v", q)
		}
	}
	r = runDesign(t, peopleDDL, `SELECT Id FROM People WHERE Id=@id+1 AND Bucket=2;
SELECT Id FROM People WHERE Id IS NOT DISTINCT FROM @id AND Bucket=2;
SELECT Id FROM People WHERE Id=TenantId AND Bucket=2;
SELECT Id FROM People WHERE Id=TenantId+1 AND Bucket=2;
SELECT Id FROM People WHERE Id=CAST(RAND() AS INT64) AND Bucket=2;
SELECT Id FROM People WHERE Id=CAST(DisplayName AS INT64) AND Bucket=2;`,
		true, "--param", "id=INT64")
	if len(r.Queries) != 6 || len(r.Candidates) != 1 || !reflect.DeepEqual(r.Candidates[0].Queries, []int{3, 4, 5, 6}) {
		t.Errorf("unexpected proposals for computed predicates: %+v", r)
	}
	for i, q := range r.Queries {
		if (q.Skipped == "unresolved_primary_key_filter") != (i < 2) {
			t.Errorf("query %d: %+v", i+1, q)
		}
	}
}

func TestSchemaSuggestIndexesKnownNullPropagation(t *testing.T) {
	d := strings.Replace(peopleDDL, "Email STRING(80)", "Email STRING(80) NOT NULL", 1)
	r := runDesign(t, d, `SELECT Id FROM People WHERE LOWER(Email) IS NULL AND Bucket=2;
SELECT Id FROM People WHERE UPPER(Email) IS NULL AND Bucket=2;
SELECT Id FROM People WHERE LOWER(DisplayName) IS NULL AND Bucket=2;`, true)
	if len(r.Queries) != 3 || len(r.Candidates) != 1 || !reflect.DeepEqual(r.Candidates[0].Queries, []int{3}) ||
		r.Queries[0].Skipped != "null_test_on_not_null" || r.Queries[1].Skipped != "null_test_on_not_null" {
		t.Errorf("unexpected proposals for null tests: %+v", r)
	}
}

func TestSchemaSuggestIndexesConstructedBounds(t *testing.T) {
	for _, tc := range []struct {
		typ, param, fixed, varying string
	}{
		{"INT64", "id=INT64", "Id IN UNNEST([@id, @id+1])", "Id IN UNNEST([@id, TenantId])"},
		{"BYTES(16)", "id=STRING", "Id=FROM_HEX(@id)", "Id=FROM_HEX(DisplayName)"},
	} {
		d := strings.Replace(peopleDDL, "Id INT64", "Id "+tc.typ, 1)
		stmt := func(predicate string) string {
			return "SELECT Id FROM People WHERE " + predicate + " AND Bucket=1;"
		}
		r := runDesign(t, d, stmt(tc.fixed)+stmt(tc.varying), true, "--param", tc.param)
		if len(r.Queries) != 2 || r.Queries[0].Skipped != "unresolved_primary_key_filter" ||
			len(r.Candidates) != 1 || !reflect.DeepEqual(r.Candidates[0].Queries, []int{2}) {
			t.Errorf("%s: unexpected proposals: %+v", tc.typ, r)
		}
	}
}

func TestSchemaSuggestIndexAdvisories(t *testing.T) {
	const ddlSQL = `CREATE TABLE People (
        Id INT64 NOT NULL,
        TenantId INT64 NOT NULL,
        active BOOL,
        FlagA STRING(12),
        status_flag INT64,
        Done STRING(1),
        deleted_at TIMESTAMP OPTIONS (allow_commit_timestamp=true),
        CreatedAt TIMESTAMP NOT NULL OPTIONS (allow_commit_timestamp=true),
        EventAt TIMESTAMP,
        Email STRING(128),
        Label STRING(40)
    ) PRIMARY KEY (Id);`
	for _, tc := range []struct {
		clause        string
		want, columns []string
	}{
		{"WHERE active = TRUE", []string{"low_cardinality_key"}, []string{"active"}},
		{"WHERE FlagA = 'on'", []string{"low_cardinality_key"}, []string{"FlagA"}},
		{"WHERE status_flag = 1", []string{"low_cardinality_key"}, []string{"status_flag"}},
		{"WHERE Done = '0' ORDER BY Id", []string{"low_cardinality_key"}, []string{"Done"}},
		{"WHERE deleted_at IS NULL", []string{"soft_delete_time", "commit_timestamp_leading"}, []string{"deleted_at"}},
		{"ORDER BY CreatedAt DESC LIMIT 1", []string{"commit_timestamp_leading"}, []string{"CreatedAt"}},
		{"WHERE active = TRUE AND Done = '0' ORDER BY CreatedAt DESC", []string{"flag_time_prefix"}, []string{"active", "Done", "CreatedAt"}},
		{"WHERE TenantId = 2 ORDER BY CreatedAt DESC", nil, nil},
		{"WHERE TenantId = 2 ORDER BY deleted_at", nil, nil},
		{"ORDER BY EventAt", nil, nil},
		{"WHERE LOWER(Email)='a' ORDER BY CreatedAt DESC", nil, nil},
		{"WHERE active = FALSE ORDER BY Label, CreatedAt", nil, nil},
	} {
		t.Run(tc.clause, func(t *testing.T) {
			r := runDesign(t, ddlSQL, "SELECT Label FROM People "+tc.clause, false)
			if len(r.Candidates) != 1 || r.Candidates[0].SQL == "" {
				t.Fatalf("missing draft: %+v", r)
			}
			var codes []string
			for _, a := range r.Candidates[0].Advisories {
				codes = append(codes, a.Code)
				if !reflect.DeepEqual(a.Columns, tc.columns) || a.Message == "" {
					t.Errorf("unexpected advisory %+v", a)
				}
			}
			if !reflect.DeepEqual(codes, tc.want) {
				t.Errorf("advisories = %v, want %v", codes, tc.want)
			}
		})
	}
}

func TestSchemaSuggestIndexMatchedAdvisories(t *testing.T) {
	const ddlSQL = `CREATE TABLE People (Id INT64 NOT NULL, DeletedAt TIMESTAMP, Label STRING(64)) PRIMARY KEY (Id);
    CREATE INDEX ByDeletedAt ON People (DeletedAt);`
	r := runDesign(t, ddlSQL, "SELECT Label FROM People WHERE DeletedAt IS NULL; SELECT Id FROM People WHERE DeletedAt IS NULL;", true)
	if len(r.Candidates) != 1 {
		t.Fatalf("candidates: %+v", r)
	}
	c := r.Candidates[0]
	if len(c.Advisories) != 1 || c.Advisories[0].Code != "soft_delete_time" || c.SQL != "" || !reflect.DeepEqual(c.Existing, []string{"ByDeletedAt"}) || !reflect.DeepEqual(c.Queries, []int{1, 2}) || !reflect.DeepEqual(c.Stored, []string{"Label"}) {
		t.Fatalf("expected one shared advisory with unchanged match and coverage: %+v", c)
	}
}

func TestSchemaSuggestIndexImplicitAdvisories(t *testing.T) {
	const ddl = `CREATE TABLE People (CreatedAt TIMESTAMP NOT NULL, Id INT64 NOT NULL, Active BOOL, Label STRING(40)) PRIMARY KEY (CreatedAt DESC, Id);`
	for _, matched := range []bool{false, true} {
		input := ddl
		if matched {
			input += "CREATE INDEX ActivePeople ON People (Active);"
		}
		r := runDesign(t, input, "SELECT Label FROM People WHERE Active=TRUE ORDER BY CreatedAt DESC", false)
		if len(r.Candidates) != 1 {
			t.Fatalf("matched=%v: %+v", matched, r)
		}
		c := r.Candidates[0]
		if len(c.Keys) != 1 || len(c.Implicit) != 2 || !c.Implicit[0].Desc || (c.SQL == "") != matched || (len(c.Existing) > 0) != matched {
			t.Fatalf("unexpected physical layout: %+v", c)
		}
		if len(c.Advisories) != 2 || c.Advisories[0].Code != "low_cardinality_key" || !reflect.DeepEqual(c.Advisories[0].Columns, []string{"Active"}) || c.Advisories[1].Code != "flag_time_prefix" || !reflect.DeepEqual(c.Advisories[1].Columns, []string{"Active", "CreatedAt"}) {
			t.Errorf("matched=%v: %+v", matched, c)
		}
	}
}

func TestSchemaSuggestIndexAdvisoryBoundaries(t *testing.T) {
	const ddl = `CREATE TABLE People (Id INT64 NOT NULL, Flags INT64, DeletedAt TIMESTAMP NOT NULL) PRIMARY KEY (Id);`
	r := runDesign(t, ddl, "SELECT Id FROM People WHERE Flags=17", false)
	if len(r.Candidates) != 1 || len(r.Candidates[0].Advisories) != 0 {
		t.Errorf("unexpected bitmask advisory: %+v", r)
	}
	r = runDesign(t, ddl, "SELECT Id FROM People ORDER BY DeletedAt", false)
	if len(r.Candidates) != 1 || len(r.Candidates[0].Advisories) != 1 || r.Candidates[0].Advisories[0].Code != "soft_delete_time" || !strings.Contains(strings.ToLower(r.Candidates[0].Advisories[0].Message), "sentinel") {
		t.Errorf("unexpected NOT NULL advisory: %+v", r)
	}
}
