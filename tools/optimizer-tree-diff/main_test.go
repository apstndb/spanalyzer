package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const leftPlan = `{"planNodes":[
 {"kind":"RELATIONAL","displayName":"Filter Scan","metadata":{"seekable_key_size":"0"},
  "childLinks":[{"childIndex":1},{"childIndex":2,"type":"Residual Condition"}]},
 {"index":1,"kind":"RELATIONAL","displayName":"Scan","metadata":{"scan_type":"IndexScan","scan_target":"ByA"},
  "executionStats":{"scanned_rows":{"total":"10000"},"deleted_rows":{"total":"0"}}},
 {"index":2,"kind":"SCALAR","displayName":"Function","shortRepresentation":{"description":"$Id > 0"}}
]}`

// The scalar and visible scan exchange IDs. A join on node index would
// attach the second scan's counters to a predicate.
const rightPlan = `{"planNodes":[
 {"kind":"RELATIONAL","displayName":"Filter Scan","metadata":{"seekable_key_size":"2"},
  "childLinks":[{"childIndex":2}]},
 {"index":1,"kind":"SCALAR","displayName":"Function","shortRepresentation":{"description":"$Id > 0"}},
 {"index":2,"kind":"RELATIONAL","displayName":"Scan","metadata":{"scan_type":"IndexScan","scan_target":"ByA"},
  "childLinks":[{"childIndex":1,"type":"Seek Condition"}],
  "executionStats":{"scanned_rows":{"total":"11"},"Seek Count":{"total":"0"},"deleted_rows":{"total":"0"}}}
]}`

func render(t *testing.T, left, right, mode, counters string) string {
	t.Helper()
	out, err := compare(nil, strings.NewReader("["+left+","+right+"]"), mode, counters)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPredicateMovement(t *testing.T) {
	got := render(t, leftPlan, rightPlan, "PROFILE", "")
	want := "#0 Filter Scan  k 0 -> 2\n" +
		"- Residual Condition  $Id > 0\n" +
		"`-- #1->#2 Index Scan on ByA  Read 10,000 -> 11  Seek absent -> 0  Deleted 0\n" +
		"    + Seek Condition  $Id > 0\n"
	if got != want {
		t.Errorf("diff:\n%swant:\n%s", got, want)
	}
	if plan := render(t, leftPlan, rightPlan, "PLAN", ""); plan != strings.Replace(want, "  Read 10,000 -> 11  Seek absent -> 0  Deleted 0", "", 1) {
		t.Errorf("PLAN should omit all counters:\n%s", plan)
	}
}

func TestCounterSelection(t *testing.T) {
	const profile = `{"planNodes":[{"kind":"RELATIONAL","displayName":"Hash Join",
	"executionStats":{"rows":{"total":"9007199254740993"},"execution_summary":{"num_executions":"3"},
	"HashJoin Extra Build Passes":{"total":"2"},"filtered_rows":{"total":"8"},"deleted_rows":{"total":"0"}}}]}`
	out := render(t, profile, profile, "profile", "passes, Exec,Rows,Filtered")
	if !strings.Contains(out, "Passes 2  Exec 3  Rows 9,007,199,254,740,993  Filtered 8") || strings.Contains(out, "Deleted") {
		t.Fatalf("unexpected selection or precision:\n%s", out)
	}
	// Even a PLAN root can carry executionStats on DML.
	if out := render(t, profile, profile, "PLAN", ""); strings.Contains(out, "Deleted") {
		t.Fatal(out)
	}
}

func TestSeparateTrees(t *testing.T) {
	const union = `{"planNodes":[
	{"kind":"RELATIONAL","displayName":"Union All","childLinks":[{"childIndex":1},{"childIndex":2}]},
	{"index":1,"kind":"RELATIONAL","displayName":"Scan","metadata":{"scan_type":"TableScan","scan_target":"T"}},
	{"index":2,"kind":"RELATIONAL","displayName":"Scan","metadata":{"scan_type":"TableScan","scan_target":"T"}}]}`
	shared := strings.Replace(union, `{"childIndex":1},{"childIndex":2}`, `{"childIndex":1,"type":"Input"},{"childIndex":1,"type":"Map"}`, 1)
	for _, tc := range []struct{ name, left, right string }{
		{"new target", leftPlan, strings.Replace(rightPlan, "ByA", "ByB", 1)},
		{"new role", leftPlan, strings.Replace(leftPlan, `"childIndex":1`, `"childIndex":1,"type":"Map"`, 1)},
		{"new topology", leftPlan, union},
		{"unrecognized metadata", leftPlan, strings.Replace(leftPlan, `"scan_target":"ByA"`, `"scan_target":"ByA","extra":"X"`, 1)},
		{"unexpected attribute type", leftPlan, strings.Replace(leftPlan, `"scan_target":"ByA"`, `"scan_target":"ByA","Full scan":true`, 1)},
		{"ambiguous siblings", union, union},
		{"shared node", shared, shared},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := render(t, tc.left, tc.right, "PROFILE", "")
			if !strings.HasPrefix(out, "Before\n") || !strings.Contains(out, "\nAfter\n") || strings.Contains(out, "->") {
				t.Fatalf("unexpected pairing:\n%s", out)
			}
		})
	}
}

func TestASCIIBranchesPreserveSQL(t *testing.T) {
	const plan = `{"planNodes":[
	{"kind":"RELATIONAL","displayName":"Union All","childLinks":[{"childIndex":1},{"childIndex":3}]},
	{"index":1,"kind":"RELATIONAL","displayName":"Filter Scan","childLinks":[{"childIndex":2}]},
	{"index":2,"kind":"RELATIONAL","displayName":"Scan","metadata":{"scan_type":"TableScan","scan_target":"Left"}},
	{"index":3,"kind":"RELATIONAL","displayName":"Scan","metadata":{"scan_type":"TableScan","scan_target":"Right"}}]}`
	want := "#0 Union All\n|-- ... #2 Table Scan on Left\n`-- #3 Table Scan on Right\n"
	if got := render(t, plan, plan, "PLAN", ""); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	const expression = "$Id = '東京→大阪…'"
	after := strings.Replace(rightPlan, "$Id > 0", expression, 1)
	if got := render(t, leftPlan, after, "PLAN", ""); !strings.Contains(got, "+ Seek Condition  "+expression) {
		t.Fatalf("lost original SQL in %q", got)
	}
}

func TestScanAttributesAndSeparatePredicates(t *testing.T) {
	left := strings.Replace(leftPlan, `"scan_target":"ByA"`, `"scan_target":"ByA","scan_method":"Row","Full scan":"true"`, 1)
	paired := render(t, left, rightPlan, "PLAN", "")
	if !strings.Contains(paired, "Index Scan on ByA  method Row -> absent  full true -> absent\n") {
		t.Fatalf("missing attribute changes:\n%s", paired)
	}

	right := strings.Replace(rightPlan, "ByA", "ByB", 1)
	want := "Before\n#0 Filter Scan  k 0\n" +
		"  Residual Condition  $Id > 0\n" +
		"`-- #1 Index Scan on ByA  method Row  full true\n" +
		"After\n#0 Filter Scan  k 2\n" +
		"`-- #2 Index Scan on ByB\n" +
		"      Seek Condition  $Id > 0\n"
	if got := render(t, left, right, "PLAN", ""); got != want {
		t.Errorf("separate trees:\n%swant:\n%s", got, want)
	}
}

func TestFilePair(t *testing.T) {
	p := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(p, []byte(leftPlan), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := compare([]string{p, p}, nil, "PROFILE", "Read")
	if err != nil || got != "... #1 Index Scan on ByA  Read 10,000\n" {
		t.Fatalf("unexpected result %q, %v", got, err)
	}
}

func TestPredicateMultiplicity(t *testing.T) {
	got := difference([]string{"A", "B", "A"}, []string{"B", "A"})
	if len(got) != 1 || got[0] != "A" {
		t.Fatalf("difference = %q", got)
	}
}

func TestInvalidInputs(t *testing.T) {
	pair := "[" + leftPlan + "," + rightPlan + "]"
	for _, tc := range []struct{ mode, counters, input string }{
		{"PLAN", "Read", pair},
		{"bogus", "", pair},
		{"PROFILE", "Time", pair},
		{"PROFILE", "Read,read", pair},
		{"PROFILE", "", "[" + rightPlan + "]"},
		{"PROFILE", "", "[" + leftPlan + ",{}]"},
		{"PROFILE", "", `[{"planNodes":[]},{}]`},
		{"PROFILE", "", `[{"planNodes":[{"kind":"RELATIONAL","childLinks":[{"childIndex":99}]}]},{}]`},
	} {
		if out, err := compare(nil, strings.NewReader(tc.input), tc.mode, tc.counters); err == nil || out != "" {
			t.Fatalf("accepted invalid input %+v, got %q", tc, out)
		}
	}
}
