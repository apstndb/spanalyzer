package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type inspectionResult struct {
	Workload *struct {
		Source   string `json:"source"`
		Mode     string `json:"force_index_mode"`
		Complete bool   `json:"complete"`
		Queries  []struct {
			Ordinal, Line, Column int
			Start                 int                 `json:"start_byte"`
			End                   int                 `json:"end_byte"`
			Indexes               map[string][]string `json:"indexes"`
			Error                 string              `json:"error"`
		} `json:"queries"`
	} `json:"workload"`
	Tables []struct {
		Indexes []struct {
			Name     string
			Coverage *struct {
				Missing []string `json:"missing"`
			} `json:"coverage"`
			Candidates []string         `json:"storing_candidates"`
			Queries    map[string][]int `json:"storing_candidate_queries"`
		} `json:"regular_indexes"`
	} `json:"tables"`
}

func inspectScript(t *testing.T, ddl, sql string, wantCode int, args ...string) inspectionResult {
	t.Helper()
	path := filepath.Join(t.TempDir(), "queries.sql")
	if err := os.WriteFile(path, []byte(sql), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, diag := invoke(ddl, append([]string{"schema", "inspect", "--ddl", "-", "--table", "Ledger", "--sql-file", path}, args...)...)
	var result inspectionResult
	if code != wantCode || (code == 0 && diag != "") || json.Unmarshal([]byte(out), &result) != nil ||
		result.Workload == nil || result.Workload.Source != path || result.Workload.Complete != (code == 0) || len(result.Tables) != 1 {
		t.Fatalf("exit %d: %s %s", code, out, diag)
	}
	for i, r := range result.Workload.Queries {
		if r.Ordinal != i+1 || (r.Error == "") != (r.Indexes != nil) {
			t.Fatalf("query %d: %+v", i+1, r)
		}
	}
	return result
}

func TestSchemaInspectWorkload(t *testing.T) {
	const first = "SELECT COUNT(Amount), '雪;not a separator' FROM Ledger"
	const second = "SELECT SUM(Amount), MAX(Amount) FROM Ledger WHERE TenantId = @t"
	sql := "-- header;\r\n  " + first + "; /* ; */ " + second + ";\nSELECT COUNT(Amount) FROM Ledger;\nSELECT DISTINCT Amount FROM Ledger; -- end\n"
	r := inspectScript(t, ledgerDDL, sql, 0, "--param", "t=INT64", "--column", "Amount")
	w := r.Workload
	if w.Mode != "ignore" || len(w.Queries) != 4 {
		t.Fatalf("%+v", w)
	}
	q := w.Queries[1]
	if q.Line != 2 || q.Column != len("  "+first+"; /* ; */ ")+1 || sql[q.Start:q.End] != second {
		t.Fatalf("span %+v", q)
	}
	for i, want := range [][]string{{}, {"Amount"}, {}, {"Amount"}} {
		if !reflect.DeepEqual(w.Queries[i].Indexes, map[string][]string{"LedgerByBucket": want}) {
			t.Errorf("query %d: %+v", i+1, w.Queries[i])
		}
	}
	idx := r.Tables[0].Indexes[0]
	if idx.Coverage == nil || !reflect.DeepEqual(idx.Coverage.Missing, []string{"Amount"}) {
		t.Fatalf("missing physical coverage: %+v", idx)
	}
	if !reflect.DeepEqual(idx.Candidates, []string{"Amount"}) ||
		!reflect.DeepEqual(idx.Queries, map[string][]int{"Amount": {2, 4}}) {
		t.Errorf("union: %+v", idx)
	}
}

func TestSchemaInspectWorkloadForceIndex(t *testing.T) {
	const ddl = ledgerDDL + "CREATE INDEX BySeq ON Ledger(Seq);"
	const sql = `SELECT SUM(Amount) FROM Ledger@{force_index=ledgerbybucket};
SELECT Bucket FROM Ledger@{FORCE_INDEX=BySeq};
SELECT Amount FROM Ledger@{FORCE_INDEX=_BASE_TABLE};
SELECT SUM(l.Amount), MAX(r.Bucket) FROM Ledger@{FORCE_INDEX=LedgerByBucket} l
 JOIN Ledger@{FORCE_INDEX='BySeq'} r ON l.Seq=r.Seq;
@{FORCE_INDEX=_BASE_TABLE} SELECT SUM(l.Amount), MAX(r.Bucket) FROM Ledger l
 JOIN Ledger@{FORCE_INDEX=BySeq} r ON l.Seq=r.Seq;
SELECT COUNT(Amount) FROM Ledger;
SELECT MAX(Amount),SUM(Bucket) FROM Ledger;
@{FORCE_INDEX=_BASE_TABLE} SELECT Amount FROM Ledger;
SELECT COUNT(l.Amount), MAX(r.Amount) FROM Ledger@{FORCE_INDEX=LedgerByBucket} l
 JOIN Ledger@{FORCE_INDEX=BySeq} r ON l.Seq=r.Seq`
	for _, mode := range []string{"ignore", "respect"} {
		r := inspectScript(t, ddl, sql, 0, "--force-index-mode", mode)
		w := r.Workload
		if w.Mode != mode || len(w.Queries) != 9 {
			t.Fatalf("%+v", w)
		}
		bySeq, byBucket := r.Tables[0].Indexes[0], r.Tables[0].Indexes[1]
		seq := map[string][]int{"Bucket": {2, 4, 5, 7}, "Amount": {1, 3, 4, 5, 7, 8, 9}}
		bucket := map[string][]int{"Amount": {1, 3, 4, 5, 7, 8, 9}}
		if mode == "respect" {
			seq["Amount"] = []int{7, 9}
			bucket["Amount"] = []int{1, 4, 7}
			for i, want := range []map[string][]string{
				{"LedgerByBucket": {"Amount"}}, {"BySeq": {"Bucket"}}, {},
				{"LedgerByBucket": {"Amount"}, "BySeq": {"Bucket"}}, {"BySeq": {"Bucket"}},
				{"LedgerByBucket": {}, "BySeq": {}}, {"LedgerByBucket": {"Amount"}, "BySeq": {"Bucket", "Amount"}}, {},
				{"LedgerByBucket": {}, "BySeq": {"Amount"}},
			} {
				if !reflect.DeepEqual(w.Queries[i].Indexes, want) {
					t.Errorf("query %d: %+v, want %v", i+1, w.Queries[i], want)
				}
			}
		}
		if !reflect.DeepEqual(bySeq.Queries, seq) || !reflect.DeepEqual(byBucket.Queries, bucket) ||
			!reflect.DeepEqual(bySeq.Candidates, []string{"Bucket", "Amount"}) || !reflect.DeepEqual(byBucket.Candidates, []string{"Amount"}) {
			t.Errorf("%s: %+v", mode, r.Tables)
		}
	}
}

func TestSchemaInspectWorkloadContinues(t *testing.T) {
	const sql = `SELECT COUNT(Amount) FROM Ledger WHERE Seq=?;
SELECT NoSuchColumn FROM Ledger;
UPDATE Ledger SET Amount=0 WHERE TRUE;
SELECT FROM Ledger;
SELECT SUM(Amount) FROM Ledger WHERE Seq=?;
SELECT Amount FROM Ledger@{FORCE_INDEX=Missing};
@{FORCE_INDEX=LedgerByBucket} SELECT Amount FROM Ledger;
SELECT Amount FROM Ledger@{FORCE_INDEX=1};
SELECT Amount FROM Ledger@{FORCE_INDEX=LedgerByBucket,FORCE_INDEX=LedgerByBucket};
SELECT COUNT(Amount) FROM Ledger WHERE Seq=?;`
	r := inspectScript(t, ledgerDDL, sql, 1, "--force-index-mode", "respect", "--positional-param", "INT64")
	if len(r.Workload.Queries) != 10 {
		t.Fatalf("%+v", r.Workload)
	}
	for i, q := range r.Workload.Queries {
		ok := i == 0 || i == 4 || i == 9
		if ok != (q.Error == "") {
			t.Errorf("query %d: %+v", i+1, q)
		}
	}
	if !reflect.DeepEqual(r.Tables[0].Indexes[0].Queries, map[string][]int{"Amount": {5}}) {
		t.Errorf("partial: %+v", r.Tables)
	}
}

func TestSchemaInspectWorkloadTargetErrors(t *testing.T) {
	const ddl = ledgerDDL + "CREATE TABLE Other (Id INT64) PRIMARY KEY(Id);"
	const sql = `SELECT Amount FROM Ledger@{SpAnNeR.FORCE_INDEX=LedgerByBucket,SCAN_METHOD=ROW};
SELECT Amount FROM Ledger@{Other.FORCE_INDEX=LedgerByBucket};
SELECT Amount FROM Ledger@{FORCE_INDEX=NULL};
SELECT Amount FROM Ledger@{FORCE_INDEX=''};
SELECT Id FROM Other;
SELECT Amount FROM Ledger@{FORCE_INDEX=CONCAT('Ledger','ByBucket')};
SELECT COUNT(*) FROM Ledger@{FORCE_INDEX=LedgerByBucket};`
	r := inspectScript(t, ddl, sql, 1, "--force-index-mode", "respect")
	want := []string{
		"", "unsupported FORCE_INDEX qualifier", "non-null string", "empty FORCE_INDEX",
		`does not scan table "Ledger"`, "literal index name", "",
	}
	if len(r.Workload.Queries) != len(want) {
		t.Fatalf("queries: %+v", r.Workload)
	}
	for i, q := range r.Workload.Queries {
		if (want[i] == "") != (q.Error == "") || !strings.Contains(q.Error, want[i]) {
			t.Errorf("query %d error = %q, want %q", q.Ordinal, q.Error, want[i])
		}
	}
	if !reflect.DeepEqual(r.Tables[0].Indexes[0].Queries, map[string][]int{"Amount": {1}}) {
		t.Errorf("partial: %+v", r.Tables)
	}
}

func TestSchemaInspectWorkloadInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.sql")
	for _, sql := range []string{"", ";; -- only a comment", "SELECT 1; SELECT 'unfinished", "\xff", "\uFEFFSELECT Amount FROM Ledger"} {
		if err := os.WriteFile(path, []byte(sql), 0600); err != nil {
			t.Fatal(err)
		}
		if code, out, diag := invoke(ledgerDDL, "schema", "inspect", "--ddl", "-", "--table", "Ledger", "--sql-file", path); code != 1 || out != "" || diag == "" {
			t.Errorf("input %q: %d %s %s", sql, code, out, diag)
		}
	}
	for _, args := range [][]string{
		{"--sql", "SELECT 1"}, {"--table", "Ledger", "--sql-file", "-"},
		{"--table", "Ledger", "--sql-file", path, "--sql", "SELECT 1"},
		{"--table", "Ledger", "--sql-file", path, "--sql-file", path},
		{"--table", "Ledger", "--sql-file", ""},
		{"--table", "Ledger", "--force-index-mode", "respect"},
		{"--table", "Ledger", "--sql-file", path, "--force-index-mode", "sometimes"},
	} {
		if code, out, diag := invoke(ledgerDDL, append([]string{"schema", "inspect", "--ddl", "-"}, args...)...); code != 2 || out != "" || diag == "" {
			t.Errorf("%v: %d %s %s", args, code, out, diag)
		}
	}
}

func TestSchemaInspectForceIndexSingle(t *testing.T) {
	const ddl = ledgerDDL + "CREATE INDEX BySeq ON Ledger(Seq);"
	for _, mode := range []string{"ignore", "respect"} {
		code, out, diag := invoke(ddl, "schema", "inspect", "--ddl", "-", "--table", "Ledger", "--sql", "SELECT Amount FROM Ledger@{FORCE_INDEX=LedgerByBucket}", "--force-index-mode", mode)
		var r inspectionResult
		if code != 0 || diag != "" || json.Unmarshal([]byte(out), &r) != nil || r.Workload != nil || len(r.Tables) != 1 || strings.Contains(out, "storing_candidate_queries") {
			t.Fatalf("%d %s %s", code, out, diag)
		}
		idx := r.Tables[0].Indexes
		if (idx[0].Candidates == nil) != (mode == "respect") || !reflect.DeepEqual(idx[1].Candidates, []string{"Amount"}) {
			t.Fatalf("%s %+v", mode, idx)
		}
	}
}

func TestSchemaInspectWorkloadIndexScope(t *testing.T) {
	const ddl = ledgerDDL + "CREATE INDEX BySeq ON Ledger(Seq); CREATE TABLE Other (Id INT64) PRIMARY KEY(Id); CREATE INDEX OtherById ON Other(Id);"
	r := inspectScript(t, ddl, `SELECT COUNT(*) FROM Ledger@{FORCE_INDEX=LedgerByBucket};
SELECT Amount FROM Ledger@{FORCE_INDEX=_BASE_TABLE};
SELECT Amount FROM Ledger@{FORCE_INDEX=OtherById};`, 1, "--force-index-mode", "respect", "--column", "Amount")
	idx := r.Tables[0].Indexes
	if len(idx) != 2 || idx[0].Name != "BySeq" || idx[0].Candidates != nil || idx[0].Queries != nil ||
		!reflect.DeepEqual(idx[1].Candidates, []string{}) || !reflect.DeepEqual(idx[1].Queries, map[string][]int{}) {
		t.Fatalf("unexamined vs covered indexes: %+v", idx)
	}
	if got := r.Workload.Queries[2].Error; !strings.Contains(got, "OtherById") {
		t.Errorf("wrong table: %q", got)
	}

	// Unforced reads apply to every index. Directives on other tables, SQL
	// comments and literals must not bind these scans.
	r = inspectScript(t, ddl, `SELECT 'FORCE_INDEX=_BASE_TABLE', l.Amount FROM Ledger /*@{FORCE_INDEX=Nope}*/ l JOIN Other@{FORCE_INDEX=OtherById} o ON l.Seq=o.Id;
SELECT COUNT(l.Amount), SUM(r.Amount) FROM Ledger l JOIN Ledger@{FORCE_INDEX=BySeq} r ON l.Seq=r.Seq;
SELECT SUM(l.Amount), COUNT(r.Amount) FROM Ledger l JOIN Ledger@{FORCE_INDEX=BySeq} r ON l.Seq=r.Seq;
SELECT l.Amount FROM Ledger@{FORCE_INDEX=_BASE_TABLE} l JOIN Ledger r ON l.Seq=r.Seq;`, 0, "--force-index-mode", "respect")
	idx = r.Tables[0].Indexes
	if !reflect.DeepEqual(idx[0].Queries, map[string][]int{"Amount": {1, 2, 3}}) || !reflect.DeepEqual(idx[1].Queries, map[string][]int{"Amount": {1, 3}}) {
		t.Errorf("scan scope: %+v", idx)
	}
}

func TestSchemaInspectWorkloadHintPlacement(t *testing.T) {
	// A hint on a CTE reference, JOIN or SELECT has no single table scan
	// to bind it to. An explicit hint inside the CTE is still actionable.
	const sql = `WITH q AS (SELECT Amount FROM Ledger) SELECT * FROM q@{FORCE_INDEX=_BASE_TABLE};
SELECT l.Amount FROM Ledger l JOIN@{FORCE_INDEX=LedgerByBucket} Ledger r ON r.Seq=l.Seq;
SELECT @{FORCE_INDEX=LedgerByBucket} Amount FROM Ledger;
WITH q AS (SELECT Amount FROM Ledger@{FORCE_INDEX=LedgerByBucket}) SELECT * FROM q;
WITH q AS (SELECT Amount FROM Ledger@{FORCE_INDEX=_BASE_TABLE}) SELECT * FROM q;`
	r := inspectScript(t, ledgerDDL, sql, 1, "--force-index-mode", "respect")
	if len(r.Workload.Queries) != 5 {
		t.Fatalf("queries: %+v", r.Workload)
	}
	for _, q := range r.Workload.Queries[:3] {
		if !strings.Contains(q.Error, "FORCE_INDEX") {
			t.Errorf("expected an unsupported placement: %+v", q)
		}
	}
	if !reflect.DeepEqual(r.Tables[0].Indexes[0].Queries, map[string][]int{"Amount": {4}}) ||
		len(r.Workload.Queries[4].Indexes) != 0 || r.Workload.Queries[4].Error != "" {
		t.Errorf("CTE scans: %+v", r.Workload)
	}
	r = inspectScript(t, ledgerDDL, sql, 0)
	if !reflect.DeepEqual(r.Tables[0].Indexes[0].Queries, map[string][]int{"Amount": {1, 2, 3, 4, 5}}) {
		t.Errorf("ignored placement: %+v", r.Workload)
	}
}

func TestSchemaInspectWorkloadNamedSchema(t *testing.T) {
	ddl := "CREATE SCHEMA app;" + strings.ReplaceAll(ledgerDDL, "Ledger", "app.Ledger")
	path := filepath.Join(t.TempDir(), "ledger.sql")
	if err := os.WriteFile(path, []byte(ddl), 0600); err != nil {
		t.Fatal(err)
	}
	const sql = "SELECT Amount FROM app.Ledger@{FORCE_INDEX=\"`app`.`LedgerByBucket`\"};\n" +
		"SELECT COUNT(*) FROM app.Ledger@{FORCE_INDEX='APP.LEDGERBYBUCKET'}"
	code, out, diag := invoke(sql, "schema", "inspect", "--ddl", path, "--table", "app.Ledger", "--sql-file", "-", "--force-index-mode", "respect")
	var r inspectionResult
	if code != 0 || diag != "" || json.Unmarshal([]byte(out), &r) != nil || r.Workload == nil || r.Workload.Source != "-" || !r.Workload.Complete || len(r.Workload.Queries) != 2 {
		t.Fatalf("%d: %s %s", code, out, diag)
	}
	for i, want := range []map[string][]string{{"app.LedgerByBucket": {"Amount"}}, {"app.LedgerByBucket": {}}} {
		if !reflect.DeepEqual(r.Workload.Queries[i].Indexes, want) {
			t.Errorf("query %d: %+v", i+1, r.Workload.Queries[i])
		}
	}
}

func TestSchemaInspectWorkloadSkill(t *testing.T) {
	const sql = `SELECT Active, COUNT(*) FROM Events GROUP BY Active;
SELECT Active, COUNT(Extra) FROM Events@{FORCE_INDEX=ByActive} GROUP BY Active;
SELECT Extra FROM Events@{FORCE_INDEX=_BASE_TABLE} WHERE Shard=1;
`
	const schemaFile = "testdata/mutation-count/schema.sql"
	const example = "spanalyzer schema inspect --ddl " + schemaFile + " --table Events --sql-file - --force-index-mode respect <<'SQL'\n" + sql + "SQL"
	doc, err := os.ReadFile(filepath.Join("..", "..", "skills", "spanalyzer-schema", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ReplaceAll(string(doc), "\\\n  ", ""), example) {
		t.Fatal("workload example missing from the schema skill")
	}

	for _, tc := range []struct {
		mode string
		want []int
	}{
		{"respect", []int{2}},
		{"ignore", []int{2, 3}},
	} {
		code, out, diag := invoke(sql, "schema", "inspect", "--ddl", filepath.Join("..", "..", schemaFile), "--table", "Events", "--sql-file", "-", "--force-index-mode", tc.mode)
		var r inspectionResult
		if code != 0 || diag != "" || json.Unmarshal([]byte(out), &r) != nil || r.Workload == nil ||
			r.Workload.Source != "-" || !r.Workload.Complete || len(r.Workload.Queries) != 3 || len(r.Tables) != 1 || len(r.Tables[0].Indexes) != 1 {
			t.Fatalf("%d %s %s", code, out, diag)
		}
		idx := r.Tables[0].Indexes[0]
		if idx.Name != "ByActive" || !reflect.DeepEqual(idx.Queries, map[string][]int{"Extra": tc.want}) {
			t.Fatalf("%s %+v", tc.mode, idx)
		}
	}
}
