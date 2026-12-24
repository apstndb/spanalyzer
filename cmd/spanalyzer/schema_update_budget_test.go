package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/mutationcount"
)

func TestSchemaInspectUpdateBudget(t *testing.T) {
	const ddl = `CREATE TABLE Parents(Id INT64 NOT NULL) PRIMARY KEY(Id);
CREATE TABLE Items(Id INT64 NOT NULL, Pid INT64 NOT NULL, RefKey INT64,
 A STRING(50), B STRING(50), DeletedAt TIMESTAMP,
 IsActive BOOL AS (IF(DeletedAt IS NULL,TRUE,NULL)) STORED,
 CONSTRAINT ParentFK FOREIGN KEY (Pid) REFERENCES Parents(Id)) PRIMARY KEY(Id);
CREATE INDEX ByRef ON Items(RefKey) STORING(A,B);
CREATE NULL_FILTERED INDEX ByActive ON Items(IsActive,RefKey);`
	args := []string{"schema", "inspect", "--ddl", "-"}
	call := func(flags ...string) string {
		t.Helper()
		code, out, diag := invoke(ddl, append(slices.Clone(args), flags...)...)
		if code != 0 || !json.Valid([]byte(out)) || diag != "" {
			t.Fatalf("%v: %d %q %s", flags, code, diag, out)
		}
		return out
	}
	if out := call(); strings.Contains(out, "update_budget") {
		t.Fatalf("budget was not requested: %s", out)
	}
	type report struct {
		Tables []struct {
			Budget  *mutationcount.UpdateBudgetReport `json:"update_budget"`
			Indexes []struct {
				Coverage struct {
					Requested []string `json:"requested"`
				} `json:"coverage"`
			} `json:"regular_indexes"`
		} `json:"tables"`
	}
	read := func(flags ...string) map[string]*mutationcount.UpdateBudgetReport {
		t.Helper()
		out := call(append([]string{"--update-budget"}, flags...)...)
		var raw report
		if err := json.Unmarshal([]byte(out), &raw); err != nil {
			t.Fatal(err)
		}
		byTable := map[string]*mutationcount.UpdateBudgetReport{}
		for _, row := range raw.Tables {
			if row.Budget == nil {
				t.Fatal(out)
			}
			if slices.Contains(flags, "--column") {
				if len(row.Indexes) != 2 {
					t.Fatal(out)
				}
				for _, idx := range row.Indexes {
					if !slices.Equal(idx.Coverage.Requested, []string{"A"}) {
						t.Fatalf("--update-column leaked into index coverage: %s", out)
					}
				}
			}
			byTable[row.Budget.Table] = row.Budget
		}
		return byTable
	}
	reports := read()
	if len(reports) != 2 || len(reports["Parents"].Updates) != 0 || len(reports["Items"].Updates) != 5 {
		t.Fatalf("budget coverage %+v", reports)
	}
	item := reports["Items"]
	if item.MutationLimit != 80000 || len(item.Excluded) != 2 || *item.Updates[0].DML.PerRow.Upper != 4 || !item.Updates[0].Indexes[0].Managed {
		t.Fatal(item)
	}
	if b := item.Updates[4]; b.DML.PerRow.Upper != nil || b.Mutation.RowsAtUpperCost != nil || b.DML.IfStoredWritten.PerRow.Lower != 3 || b.Mutation.IfStoredWritten.PerRow.Lower != 4 {
		t.Fatal(b)
	}
	both := read("--table", "Items", "--update-column", "b", "--update-column", "A", "--mutation-limit", "60000", "--check-overlaps", "--predict-backing-indexes", "--column", "A")
	b := both["Items"]
	if len(both) != 1 || len(b.Updates) != 1 || !slices.Equal(b.Updates[0].Columns, []string{"A", "B"}) || *b.Updates[0].DML.RowsAtUpperCost != 10000 || b.Updates[0].DML.PerRow.Lower != 6 {
		t.Fatal(both)
	}
	if out := call("--update-budget", "--predict-backing-indexes", "--table", "Items"); !strings.Contains(out, "backing_index_prediction") || strings.Contains(out, "IF(DeletedAt") {
		t.Fatalf("wrong projection %s", out)
	}

	for _, tc := range [][]string{
		{"--update-column", "A"}, {"--mutation-limit", "80000"}, {"--update-budget", "--update-column", "A"},
		{"--update-budget", "--mutation-limit", "0"}, {"--update-budget", "--mutation-limit", "80001"},
		{"--update-budget", "--table", "Items", "--update-column", "IsActive"},
		{"--update-budget", "--table", "Items", "--update-column", "A", "--update-column", "a"},
		{"--update-budget", "--table", "Items", "--update-column", "Id"},
		{"--update-budget", "--table", "Items", "--update-column", "Missing"},
	} {
		if code, out, diag := invoke(ddl, append(slices.Clone(args), tc...)...); code == 0 || out != "" || diag == "" {
			t.Errorf("accepted %v: %d %q %s", tc, code, diag, out)
		}
	}
}
