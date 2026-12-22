package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const ledgerDDL = `CREATE TABLE Ledger (
 TenantId INT64 NOT NULL, ShardId INT64 NOT NULL, Seq INT64 NOT NULL,
 Bucket INT64 NOT NULL, Amount INT64 NOT NULL
) PRIMARY KEY (TenantId, ShardId DESC, Seq);
CREATE INDEX LedgerByBucket ON Ledger(TenantId, Bucket);
`

func TestSchemaInspectLedgerStoring(t *testing.T) {
	const grouped = "SELECT TenantId, Bucket, COUNT(Amount) FROM Ledger GROUP BY TenantId, Bucket"
	nullable := strings.Replace(ledgerDDL, "Amount INT64 NOT NULL", "Amount INT64", 1)
	for _, tc := range []struct {
		name, ddl, sql string
		want           []string
	}{
		{"not null", ledgerDDL, grouped, nil},
		{"nullable", nullable, grouped, []string{"Amount"}},
		{"already stored", nullable + "ALTER INDEX LedgerByBucket ADD STORED COLUMN Amount;", grouped, nil},
		{"stored then dropped", nullable + "ALTER INDEX LedgerByBucket ADD STORED COLUMN Amount; ALTER INDEX LedgerByBucket DROP STORED COLUMN Amount;", grouped, []string{"Amount"}},
		{"not null no other inputs", ledgerDDL, "SELECT COUNT(Amount) FROM Ledger", nil},
		{"count star", nullable, "SELECT COUNT(*) FROM Ledger", nil},
		{"repeated alias", ledgerDDL, "SELECT COUNT(l.amount),COUNT((l.Amount)) FROM Ledger AS l HAVING COUNT(l.Amount)>0", nil},
		{"forced Ledger index", ledgerDDL, strings.Replace(grouped, "FROM Ledger", "FROM Ledger@{FORCE_INDEX=LedgerByBucket}", 1), nil},
		{"table reference case", ledgerDDL, "SELECT COUNT(amount) FROM ledger", nil},
		{"null extended subquery", ledgerDDL, "SELECT COUNT(r.Amount) FROM Ledger l LEFT JOIN (SELECT Seq, Amount FROM Ledger) r ON l.Seq=r.Seq", []string{"Amount"}},
		{"window", ledgerDDL, "SELECT COUNT(Amount) OVER() FROM Ledger", []string{"Amount"}},
		{"having modifier", ledgerDDL, "SELECT COUNT(Amount HAVING MAX Bucket) FROM Ledger", []string{"Amount"}},
		{"countif value", ledgerDDL, "SELECT COUNTIF(Amount>0) FROM Ledger", []string{"Amount"}},
		{"star expansion", ledgerDDL, "SELECT * FROM Ledger", []string{"Amount"}},
		{"distinct", ledgerDDL, "SELECT COUNT(DISTINCT Amount) FROM Ledger", []string{"Amount"}},
		{"expression", ledgerDDL, "SELECT COUNT(NULLIF(Amount,0)) FROM Ledger", []string{"Amount"}},
		{"other aggregate", ledgerDDL, "SELECT COUNT(Amount),SUM(Amount) FROM Ledger", []string{"Amount"}},
		{"filter", ledgerDDL, "SELECT COUNT(Amount) FROM Ledger WHERE Amount>0", []string{"Amount"}},
		{"group", ledgerDDL, "SELECT COUNT(Amount) FROM Ledger GROUP BY Amount", []string{"Amount"}},
		{"order", ledgerDDL, "SELECT Bucket, COUNT(Amount) FROM Ledger GROUP BY Bucket ORDER BY MAX(Amount)", []string{"Amount"}},
		{"implicit key", nullable, "SELECT COUNT(ShardId),SUM(Seq) FROM Ledger", nil},
		{"outer join", ledgerDDL, "SELECT COUNT(r.Amount) FROM Ledger l LEFT JOIN Ledger r ON l.Seq=r.Seq", []string{"Amount"}},
		{"preserved side", ledgerDDL, "SELECT COUNT(l.Amount) FROM Ledger l LEFT JOIN Ledger r ON l.Seq=r.Seq", nil},
		{"right join", ledgerDDL, "SELECT COUNT(l.Amount) FROM Ledger l RIGHT JOIN Ledger r ON l.Seq=r.Seq", []string{"Amount"}},
		{"preserved right", ledgerDDL, "SELECT COUNT(r.Amount) FROM Ledger l RIGHT JOIN Ledger r ON l.Seq=r.Seq", nil},
		{"aggregate before outer join", ledgerDDL, "SELECT c FROM Ledger l LEFT JOIN (SELECT Seq, COUNT(Amount) c FROM Ledger GROUP BY Seq) r ON l.Seq=r.Seq", nil},
		{"full join", ledgerDDL, "SELECT COUNT(l.Amount) FROM Ledger l FULL JOIN Ledger r ON l.Seq=r.Seq", []string{"Amount"}},
		{"other table", ledgerDDL + "CREATE TABLE More(Seq INT64, Amount INT64) PRIMARY KEY(Seq);", "SELECT COUNT(l.Amount), SUM(m.Amount) FROM Ledger l JOIN More m ON l.Seq=m.Seq", nil},
		{"self join", ledgerDDL, "SELECT SUM(l.Amount),COUNT(r.Amount) FROM Ledger l JOIN Ledger r ON l.Seq=r.Seq", []string{"Amount"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, diag := invoke(tc.ddl, "schema", "inspect", "--ddl", "-", "--table", "Ledger", "--sql", tc.sql)
			if code != 0 || diag != "" {
				t.Fatalf("exit %d: %s", code, diag)
			}
			var got struct {
				Tables []struct {
					Indexes []struct {
						Name    string   `json:"name"`
						Storing []string `json:"storing_candidates"`
					} `json:"regular_indexes"`
				} `json:"tables"`
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil || len(got.Tables) != 1 || len(got.Tables[0].Indexes) != 1 {
				t.Fatalf("unexpected report %s: %v", out, err)
			}
			idx := got.Tables[0].Indexes[0]
			if idx.Name != "LedgerByBucket" || idx.Storing == nil || !slices.Equal(idx.Storing, tc.want) {
				t.Errorf("got %+v, want candidates %v", idx, tc.want)
			}
		})
	}
}

func TestSchemaInspectStoringQualifiedName(t *testing.T) {
	ddl := "CREATE SCHEMA app;" + strings.ReplaceAll(ledgerDDL, "Ledger", "app.Ledger") + ledgerDDL
	code, out, diag := invoke(ddl, "schema", "inspect", "--ddl", "-", "--table", "app.Ledger",
		"--sql", "SELECT COUNT(l.Amount), SUM(r.Amount) FROM app.Ledger l JOIN Ledger r ON l.Seq=r.Seq")
	if code != 0 || diag != "" || !strings.Contains(out, `"storing_candidates":[]`) {
		t.Fatalf("qualified table: %d %s %s", code, out, diag)
	}
}

func TestSchemaInspectStoringIndirectScans(t *testing.T) {
	const ddl = ledgerDDL + `
CREATE VIEW Totals SQL SECURITY INVOKER AS
 SELECT l.TenantId, SUM(l.Amount) AS Total FROM Ledger AS l GROUP BY l.TenantId;
CREATE PROPERTY GRAPH Finance NODE TABLES (Ledger LABEL Entry PROPERTIES (Amount));`
	inspect := func(sql string) (int, string, string) {
		return invoke(ddl, "schema", "inspect", "--ddl", "-", "--table", "Ledger", "--sql", sql)
	}
	// A declaration alone cannot change the COUNT result for a direct scan.
	if code, out, diag := inspect("SELECT COUNT(Amount) FROM Ledger"); code != 0 || diag != "" || !strings.Contains(out, `"storing_candidates":[]`) {
		t.Fatalf("direct scan: %d %s %s", code, out, diag)
	}
	for _, tc := range []struct{ query, reason string }{
		{"SELECT MAX(Total) FROM Totals", "view"},
		{"SELECT COUNT(l.Amount), MAX(t.Total) FROM Ledger l JOIN Totals t ON l.TenantId=t.TenantId", "view"},
		{"SELECT COUNT(l.Amount), MAX(t.Total) FROM Ledger l CROSS JOIN GRAPH_TABLE(Finance MATCH (g:Entry) RETURN g.Amount AS Total) AS t", "graph"},
	} {
		if code, out, diag := inspect(tc.query); code != 1 || out != "" || !strings.Contains(diag, tc.reason) {
			t.Errorf("%s: exit %d, stdout=%q, stderr=%q", tc.query, code, out, diag)
		}
	}
}

func TestSchemaInspectStoringAndCoverage(t *testing.T) {
	const ddl = "CREATE TABLE T (Id INT64 NOT NULL, A INT64 NOT NULL, B INT64, C INT64) PRIMARY KEY (Id); CREATE INDEX ById ON T (Id); CREATE INDEX ByB ON T (B) STORING (C);"
	args := []string{"schema", "inspect", "--ddl", "-", "--table", "T", "--column", "A"}
	code, out, diag := invoke(ddl, args...)
	if code != 0 || diag != "" || strings.Contains(out, `"storing_candidates"`) {
		t.Fatalf("no query: %d %s %s", code, out, diag)
	}
	// Query-derived columns are in declaration order and physical coverage
	// still flags A, even though neither index needs it for COUNT(A).
	for _, params := range [][]string{
		{"--sql", "SELECT SUM(C), COUNT(A), COUNT(B) FROM T WHERE Id=@id", "--param", "id=INT64"},
		{"--sql", "SELECT SUM(C), COUNT(A), COUNT(B) FROM T WHERE Id=?", "--positional-param", "INT64"},
	} {
		code, out, diag := invoke(ddl, append(args, params...)...)
		if code != 0 || diag != "" || strings.Count(out, `"missing":["A"]`) != 2 ||
			!strings.Contains(out, `"storing_candidates":["B","C"]`) || !strings.Contains(out, `"storing_candidates":[]`) {
			t.Errorf("query: %d %s %s", code, out, diag)
		}
	}
}

func TestSchemaInspectStoringProto(t *testing.T) {
	data := filepath.Join("..", "..", "testdata")
	ddl, err := os.ReadFile(filepath.Join(data, "order-proto-schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	code, out, diag := invoke(string(ddl)+"\nCREATE INDEX OrdersById ON Orders(Id);",
		"schema", "inspect", "--ddl", "-", "--table", "Orders",
		"--proto-descriptors-file", filepath.Join(data, "protos", "order_descriptors.pb"),
		"--sql", "SELECT COUNT(OrderInfo.order_number) FROM Orders")
	if code != 0 || diag != "" || !strings.Contains(out, `"storing_candidates":["OrderInfo"]`) {
		t.Fatalf("proto field: %d %s %s", code, out, diag)
	}
}

func TestSchemaInspectRejectsInvalidStoringInputs(t *testing.T) {
	for _, args := range [][]string{
		{"--sql", "SELECT COUNT(Amount) FROM Ledger"},
		{"--table", "Ledger", "--param", "id=INT64"},
		{"--table", "Ledger", "--sql", ""},
		{"--table", "Ledger", "--sql", "  \t  "},
		{"--table", "Ledger", "--sql", "SELECT Amount FROM Ledger", "--param", "malformed"},
		{"--table", "Ledger", "--sql", "SELECT SUM(Amount) FROM Ledger", "--sql", "SELECT COUNT(Amount) FROM Ledger"},
		{"--table", "Ledger", "--sql", "SELECT 1"},
		{"--table", "Ledger", "--sql", "SELECT COUNT(Unknown) FROM Ledger"},
		{"--table", "Ledger", "--sql", "DELETE FROM Ledger WHERE TRUE"},
		{"--table", "Ledger", "--sql", "SELECT Amount FROM Ledger", "--param", "x=INT64", "--positional-param", "INT64"},
	} {
		code, out, diag := invoke(ledgerDDL, append([]string{"schema", "inspect", "--ddl", "-"}, args...)...)
		if code == 0 || out != "" || diag == "" {
			t.Errorf("%v: exit %d, stdout=%q, stderr=%q", args, code, out, diag)
		}
	}
}
