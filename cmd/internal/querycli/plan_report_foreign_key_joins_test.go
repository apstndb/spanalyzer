package querycli

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/plancontract"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

func foreignKeyJoinMessages(t *testing.T, ddl, sql string, plan *spannerpb.QueryPlan, indexes ...plancontract.ScanTarget) []string {
	t.Helper()
	catalog, err := spanalyzer.BuildSchemaCatalog("app", ddl)
	if err != nil {
		t.Fatal(err)
	}
	targets := append(catalogScanTargets(catalog), indexes...)
	paths := planReportAccessPaths(plan, targets)
	annotateScanRelationships(sql, plan, paths, targets)
	var got []string
	for _, w := range foreignKeyJoinWarnings("query/Q", sql, paths, catalog) {
		if w.ID != foreignKeyJoinRule {
			t.Errorf("id %s", w.ID)
		}
		got = append(got, w.Message)
	}
	return got
}

// scansPlan has one table scan for each name. It is synthetic and only
// controls which tables the PLAN reads.
func scansPlan(t *testing.T, tables ...string) *spannerpb.QueryPlan {
	t.Helper()
	root := &spannerpb.PlanNode{Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Union All"}
	plan := &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{root}}
	for i, table := range tables {
		metadata, err := structpb.NewStruct(map[string]any{"scan_target": table, "scan_type": "TableScan"})
		if err != nil {
			t.Fatal(err)
		}
		root.ChildLinks = append(root.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: int32(i + 1)})
		plan.PlanNodes = append(plan.PlanNodes, &spannerpb.PlanNode{Index: int32(i + 1), Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan", Metadata: metadata})
	}
	return plan
}

// These are the Omni captures described at joinEliminationCases.
func TestForeignKeyJoinWarningOnEliminatedJoin(t *testing.T) {
	const ddl = `CREATE TABLE Parent (Id INT64 NOT NULL) PRIMARY KEY (Id);
CREATE TABLE Child (Id INT64 NOT NULL, Pid INT64 NOT NULL, CONSTRAINT FK_ChildParent FOREIGN KEY (Pid) REFERENCES Parent (Id)) PRIMARY KEY (Id);
CREATE TABLE Events (Id INT64 NOT NULL, Seq INT64 NOT NULL, Payload STRING(MAX)) PRIMARY KEY (Id);
CREATE INDEX BySeq ON Events(Seq);
CREATE VIEW ParentView SQL SECURITY INVOKER AS SELECT Parent.Id FROM Parent;`
	backing := plancontract.ScanTarget{Name: "IDX_Child_Pid_D0132E55B77EEE0A", Kind: "secondary_index", BaseTable: "Child", KeyColumns: []string{"Pid"}}
	for _, tc := range joinEliminationCases {
		data, err := os.ReadFile("../../spanalyzer/testdata/scan_relationships/omni_join_elim_" + tc.name + "_r4lts3.json")
		if err != nil {
			t.Fatal(err)
		}
		plan := &spannerpb.QueryPlan{}
		if err := protojson.Unmarshal(data, plan); err != nil {
			t.Fatal(err)
		}
		want := 0
		if tc.name == "index" || tc.name == "self" {
			want = 1
		}
		got := foreignKeyJoinMessages(t, ddl, tc.sql, plan, backing)
		if len(got) != want || want == 1 && !strings.HasPrefix(got[0], "target query/Q: the SQL joins Child(Pid) to Parent(Id) on the columns of foreign key FK_ChildParent, but the plan has no scan of Parent.") {
			t.Errorf("%s: %q", tc.name, got)
		}
		// An unresolved backing index could read any table.
		if tc.name == "self" {
			if got := foreignKeyJoinMessages(t, ddl, tc.sql, plan); len(got) != 0 {
				t.Errorf("unresolved index: %q", got)
			}
		}
	}
}

func TestForeignKeyJoinWarningScope(t *testing.T) {
	// The four-cycle maps CA to B, CB to C, CC to D and CD to A.
	const ddl = `CREATE TABLE P (A INT64 NOT NULL, B INT64 NOT NULL, C INT64 NOT NULL, D INT64 NOT NULL) PRIMARY KEY (A, B, C, D);
CREATE TABLE T (Id INT64 NOT NULL, CA INT64 NOT NULL, CB INT64 NOT NULL, CC INT64 NOT NULL, CD INT64 NOT NULL,
  CONSTRAINT F %s) PRIMARY KEY (Id);
CREATE TABLE U (Id INT64 NOT NULL) PRIMARY KEY (Id);`
	const cycle = "FOREIGN KEY (CA, CB, CC, CD) REFERENCES P (B, C, D, A)"
	const reordered = "FOREIGN KEY (CD, CC, CA, CB) REFERENCES P (A, D, B, C)"
	const on = "t.CA = p.B AND t.CB = p.C AND t.CC = p.D AND t.CD = p.A"
	for _, tc := range []struct {
		name, sql string
		scans     []string
		want      bool
	}{
		{"inner", "SELECT t.Id FROM T t JOIN P p ON " + on, []string{"T"}, true},
		{"other term order", "SELECT t.Id FROM T t JOIN P p ON (p.A = t.CD AND t.CC = p.D) AND (p.C = t.CB AND t.CA = p.B)", []string{"T"}, true},
		{"names ignore case", "SELECT T.Id FROM t JOIN p ON " + strings.ToLower(on), []string{"T"}, true},
		{"orphan check", "SELECT t.Id FROM T t LEFT JOIN P p ON " + on + " WHERE p.A IS NULL", []string{"T"}, true},
		{"parent first", "SELECT t.Id FROM P p JOIN T t ON " + on, []string{"T"}, true},
		{"right join", "SELECT t.Id FROM P p RIGHT JOIN T t ON " + on, []string{"T"}, true},
		{"three tables", "SELECT t.Id FROM U u JOIN T t ON u.Id = t.Id JOIN P p ON " + on, []string{"T", "U"}, true},
		{"subquery", "SELECT Id FROM (SELECT t.Id FROM T t JOIN P p ON " + on + ")", []string{"T"}, true},

		{"parent scanned", "SELECT t.Id FROM T t JOIN P p ON " + on, []string{"T", "P"}, false},
		{"child not scanned", "SELECT t.Id FROM T t JOIN P p ON " + on + " WHERE FALSE", nil, false},
		{"unknown scan", "SELECT t.Id FROM T t JOIN P p ON " + on, []string{"T", "Hidden"}, false},
		// Pairs the columns by name order instead of by the constraint.
		{"wrong pairs", "SELECT t.Id FROM T t JOIN P p ON t.CA = p.A AND t.CB = p.B AND t.CC = p.C AND t.CD = p.D", []string{"T"}, false},
		{"missing pair", "SELECT t.Id FROM T t JOIN P p ON t.CA = p.B AND t.CB = p.C AND t.CC = p.D", []string{"T"}, false},
		{"repeated pair", "SELECT t.Id FROM T t JOIN P p ON t.CA = p.B AND t.CB = p.C AND t.CC = p.D AND t.CC = p.D", []string{"T"}, false},
		{"extra term", "SELECT t.Id FROM T t JOIN P p ON " + on + " AND p.A > 1", []string{"T"}, false},
		{"OR", "SELECT t.Id FROM T t JOIN P p ON " + strings.Replace(on, "AND", "OR", 1), []string{"T"}, false},
		{"unqualified", "SELECT Id FROM T JOIN P ON CA = B AND CB = C AND CC = D AND CD = A", []string{"T"}, false},
		{"outer join keeps parent", "SELECT p.A FROM P p LEFT JOIN T t ON " + on, []string{"T"}, false},
		{"full join", "SELECT p.A FROM P p FULL JOIN T t ON " + on, []string{"T"}, false},
		{"second parent reference", "SELECT t.Id FROM T t JOIN P p ON " + on + " JOIN P q ON q.A = t.Id", []string{"T"}, false},
		{"CTE shadows parent", "WITH P AS (SELECT * FROM P) SELECT t.Id FROM T t JOIN P p ON " + on, []string{"T"}, false},
		{"pruned branch", "SELECT Id FROM T UNION ALL SELECT t.Id FROM T t JOIN P p ON " + on + " WHERE FALSE", []string{"T"}, false},
		{"used CTE", "WITH q AS (SELECT t.Id FROM T t JOIN P p ON " + on + ") SELECT Id FROM q", []string{"T"}, true},
		{"unused CTE", "WITH q AS (SELECT t.Id FROM T t JOIN P p ON " + on + ") SELECT Id FROM T", []string{"T"}, false},
		{"unused CTE and no other reference", "WITH q AS (SELECT t.Id FROM T t JOIN P p ON " + on + ") SELECT Id FROM U", []string{"U"}, false},
		{"reused CTE", "WITH q AS (SELECT t.Id FROM T t JOIN P p ON " + on + ") SELECT a.Id FROM q a JOIN q b ON a.Id = b.Id", []string{"T", "T"}, false},
		{"pruned CTE", "WITH q AS (SELECT t.Id FROM T t JOIN P p ON " + on + " WHERE FALSE) SELECT Id FROM q UNION ALL SELECT Id FROM T", []string{"T"}, false},
		{"no join", "SELECT Id FROM T", []string{"T"}, false},
		{"unparsed", "SELECT FROM", []string{"T"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, fk := range []string{cycle, reordered} {
				got := foreignKeyJoinMessages(t, fmt.Sprintf(ddl, fk), tc.sql, scansPlan(t, tc.scans...))
				if (len(got) == 1) != tc.want || len(got) > 1 {
					t.Errorf("%s: %q", fk, got)
				}
			}
		})
	}

	sql := "SELECT t.Id FROM T t JOIN P p ON " + on
	got := foreignKeyJoinMessages(t, fmt.Sprintf(ddl, cycle+" NOT ENFORCED"), sql, scansPlan(t, "T"))
	if len(got) != 1 || !strings.Contains(got[0], "foreign key F (NOT ENFORCED)") {
		t.Errorf("informational constraint: %q", got)
	}
	got = foreignKeyJoinMessages(t, fmt.Sprintf(ddl, cycle+", CONSTRAINT G "+reordered), sql, scansPlan(t, "T"))
	if len(got) != 1 || !strings.Contains(got[0], "foreign key F and foreign key G,") {
		t.Errorf("two constraints on one relation: %q", got)
	}
}

func TestForeignKeyJoinWarningGroups(t *testing.T) {
	tables := []string{
		"CREATE TABLE P (Id INT64 NOT NULL) PRIMARY KEY (Id);",
		"CREATE TABLE H (Id INT64 NOT NULL) PRIMARY KEY (Id);",
		"CREATE TABLE U (Id INT64 NOT NULL, Pid INT64 NOT NULL, CONSTRAINT FK3 FOREIGN KEY (Pid) REFERENCES H (Id)) PRIMARY KEY (Id);",
		`CREATE TABLE T (Id INT64 NOT NULL, Pid1 INT64 NOT NULL, Pid2 INT64 NOT NULL,
  CONSTRAINT FK1 FOREIGN KEY (Pid1) REFERENCES P (Id),
  CONSTRAINT FK2 FOREIGN KEY (Pid2) REFERENCES P (Id),
  CONSTRAINT FK1Again FOREIGN KEY (Pid1) REFERENCES P (Id)) PRIMARY KEY (Id);`,
	}
	reordered := []string{tables[0], tables[1], tables[3], tables[2]}
	const first = "T(Pid1) to P(Id) on the columns of foreign key FK1 and foreign key FK1Again,"
	for _, tc := range []struct {
		name, sql   string
		scans, want []string
	}{
		{"one parent through two keys", "SELECT t.Id FROM T t JOIN P p ON t.Pid1 = p.Id JOIN T q ON q.Pid2 = p.Id",
			[]string{"T", "T"}, []string{first, "T(Pid2) to P(Id) on the columns of foreign key FK2,"}},
		{"two children", "SELECT t.Id FROM T t JOIN P p ON t.Pid1 = p.Id JOIN U u ON u.Id = t.Id JOIN H h ON u.Pid = h.Id",
			[]string{"T", "U"}, []string{first, "U(Pid) to H(Id) on the columns of foreign key FK3,"}},
	} {
		for _, ddl := range [][]string{tables, reordered} {
			// Map iteration order can change between calls, so repeat them.
			for range 20 {
				got := foreignKeyJoinMessages(t, strings.Join(ddl, "\n"), tc.sql, scansPlan(t, tc.scans...))
				if len(got) != len(tc.want) {
					t.Fatalf("%s: %q", tc.name, got)
				}
				for i, want := range tc.want {
					if !strings.Contains(got[i], want) {
						t.Fatalf("%s: message %d is %q, want %q", tc.name, i, got[i], want)
					}
				}
			}
		}
	}
}

// The warning must reach the report without changing the target's status.
func TestPlanReportForeignKeyJoinWarning(t *testing.T) {
	dir, config := planCompareFixture(t)
	writeTestFile(t, dir+"/base.sql", "CREATE TABLE Owners (Id INT64 NOT NULL) PRIMARY KEY (Id);\n"+
		"CREATE TABLE Samples (Id INT64 NOT NULL, Seq INT64, Payload STRING(MAX), FOREIGN KEY (Seq) REFERENCES Owners (Id)) PRIMARY KEY (Id);")
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	const plain = "SELECT Payload FROM Samples WHERE Seq = @seq"
	joined := strings.Replace(string(data), plain, "SELECT s.Payload FROM Samples s JOIN Owners o ON o.Id = s.Seq WHERE s.Seq = @seq", 1)
	for name, tc := range map[string]struct {
		config string
		want   int
	}{"joined": {joined, 1}, "plain": {string(data), 0}} {
		writeTestFile(t, config, tc.config)
		ddl, err := os.ReadFile(dir + "/base.sql")
		if err != nil {
			t.Fatal(err)
		}
		comparison, _, _, err := runPlanCompareFixture(t, dir, config, string(ddl), false)
		if err != nil {
			t.Fatal(err)
		}
		baseline, ok := comparison.Sides.Baseline.(planReport)
		if !ok {
			t.Fatalf("baseline is %T", comparison.Sides.Baseline)
		}
		got := slices.DeleteFunc(slices.Clone(baseline.Warnings), func(w planReportDiagnostic) bool { return w.ID != foreignKeyJoinRule })
		if len(got) != tc.want || baseline.TargetSummary.Errors != 0 {
			t.Errorf("%s: %v, %+v", name, got, baseline.TargetSummary)
		}
		if tc.want == 1 && (len(got) != 1 || !strings.Contains(got[0].Message, "an unnamed foreign key")) {
			t.Errorf("%s: %v", name, got)
		}
	}
}
