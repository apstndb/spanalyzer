package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

func TestParseWithIntervalOperands(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		rewritten bool
		// idents lists identifiers that must appear in the AST at the
		// offsets where they occur in sql.
		idents []string
	}{
		{"literal", "SELECT TIMESTAMP_ADD(ts, INTERVAL 1 DAY) FROM T", false, []string{"ts"}},
		{"negative literal", "SELECT DATE_ADD(d, INTERVAL -1 DAY) FROM T", false, []string{"d"}},
		{"parameter", "SELECT TIMESTAMP_ADD(ts, INTERVAL @n HOUR) FROM T", false, []string{"ts"}},
		// memefish v0.9.0 reads this operand as a general CAST expression, so
		// it is rejected like any other expression.
		{"cast parameter", "SELECT DATE_ADD(d, INTERVAL CAST(@n AS INT64) DAY) FROM T", true, []string{"d"}},
		{"column", "SELECT TIMESTAMP_ADD(ts, INTERVAL Id DAY) FROM T", true, []string{"ts", "Id"}},
		{"date column", "SELECT DATE_ADD(d, INTERVAL Id MONTH) FROM T WHERE Id > 0", true, []string{"d", "Id"}},
		{"DIV", "SELECT DATE_ADD(d, INTERVAL DIV(Id, 5) DAY) FROM T", true, []string{"d", "Id"}},
		{"parenthesized arithmetic", "SELECT TIMESTAMP_ADD(ts, INTERVAL (Id + 1) * 2 MINUTE) FROM T", true, []string{"ts", "Id"}},
		{"lowercase and comments", "select timestamp_add(ts, interval /* n */ Id -- x\n day) from T", true, []string{"ts", "Id"}},
		{"nested", "SELECT DATE_ADD(d, INTERVAL DATE_DIFF(DATE_ADD(d, INTERVAL Id DAY), d, DAY) DAY) FROM T", true, []string{"Id"}},
		{"case with literal interval", "SELECT TIMESTAMP_ADD(ts, INTERVAL CASE WHEN TIMESTAMP_ADD(ts, INTERVAL 1 DAY) > ts THEN Id ELSE 0 END SECOND) FROM T", true, []string{"Id"}},
		{"two operands", "SELECT TIMESTAMP_ADD(ts, INTERVAL Id DAY), DATE_ADD(d, INTERVAL @n DAY), DATE_SUB(d, INTERVAL Id WEEK) FROM T", true, []string{"ts", "d"}},
		{"in DML", "UPDATE T SET ts = TIMESTAMP_ADD(ts, INTERVAL Id DAY) WHERE Id = @id", true, []string{"Id"}},
		{"in statement hint context", "@{OPTIMIZER_VERSION=9} SELECT TIMESTAMP_ADD(ts, INTERVAL Id DAY) FROM T@{FORCE_INDEX=ById}", true, []string{"ts", "Id"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmts, rewritten, err := parseWithIntervalOperands(tc.sql, memefish.ParseStatements)
			if err != nil {
				t.Fatal(err)
			}
			if rewritten != tc.rewritten || len(stmts) != 1 {
				t.Fatalf("rewritten = %v, statements = %d", rewritten, len(stmts))
			}
			seen := map[string]bool{}
			ast.Inspect(stmts[0], func(n ast.Node) bool {
				// A rewritten INTERVAL spans exactly its original text,
				// keyword through date part.
				if p, ok := n.(*ast.ParenExpr); ok {
					src := tc.sql[p.Pos():p.End()]
					fields := strings.Fields(src)
					if strings.EqualFold(fields[0], "INTERVAL") && !intervalSingleDatePart(fields[len(fields)-1]) {
						t.Errorf("rewritten INTERVAL spans %q", src)
					}
				}
				if id, ok := n.(*ast.Ident); ok {
					if got := tc.sql[id.Pos():id.End()]; got != id.Name {
						t.Errorf("ident %q at %d..%d indexes %q in the original SQL", id.Name, id.Pos(), id.End(), got)
					}
					seen[id.Name] = true
				}
				return true
			})
			for _, name := range tc.idents {
				if !seen[name] {
					t.Errorf("identifier %s missing from the AST", name)
				}
			}
		})
	}
}

func TestParseWithIntervalOperandsFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
	}{
		{"range with expression", "SELECT INTERVAL CONCAT('1', '') DAY TO SECOND"},
		{"unknown date part", "SELECT TIMESTAMP_ADD(ts, INTERVAL Id FORTNIGHT) FROM T"},
		{"missing date part", "SELECT TIMESTAMP_ADD(ts, INTERVAL Id) FROM T"},
		{"later syntax error", "SELECT TIMESTAMP_ADD(ts, INTERVAL Id DAY) FROM T WHERE"},
		{"unrelated error", "SELECT FROM T"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, original := memefish.ParseStatements("", tc.sql)
			if original == nil {
				t.Fatal("control SQL parsed")
			}
			_, rewritten, err := parseWithIntervalOperands(tc.sql, memefish.ParseStatements)
			if err == nil || rewritten {
				t.Fatalf("accepted: rewritten = %v", rewritten)
			}
			if err.Error() != original.Error() {
				t.Fatalf("error = %v, want the original %v", err, original)
			}
		})
	}
	// Several statements still parse as several; callers keep their
	// exactly-one-statement checks.
	stmts, _, err := parseWithIntervalOperands("SELECT DATE_ADD(d, INTERVAL Id DAY) FROM T; SELECT 1", memefish.ParseStatements)
	if err != nil || len(stmts) != 2 {
		t.Fatalf("statements = %d, err = %v", len(stmts), err)
	}
	if _, err := indexPlanVariants("SELECT DATE_ADD(d, INTERVAL Id DAY) FROM T; SELECT 1", "", 0, nil); err == nil || !strings.Contains(err.Error(), "one statement") {
		t.Fatalf("index comparison accepted two statements: %v", err)
	}
	if _, err := parseSeekComparisonSQL("SELECT DATE_ADD(d, INTERVAL Id DAY) FROM T@{FORCE_INDEX=I}; SELECT 1"); err == nil {
		t.Fatal("seek comparison accepted two statements")
	}
}

func TestScanRelationshipsWithIntervalOperands(t *testing.T) {
	visible := map[string]bool{"histtbl": true, "owners": true}
	for _, tc := range []struct {
		sql  string
		want map[string]int
	}{
		{"SELECT TIMESTAMP_ADD(h.Ts, INTERVAL h.SeqId DAY) FROM HistTbl h", map[string]int{"histtbl": 1}},
		{"SELECT DATE_ADD(h.D, INTERVAL DIV(h.SeqId, 5) DAY) FROM HistTbl h WHERE h.SeqId = @id", map[string]int{"histtbl": 1}},
		// A table read inside the operand is still a reference.
		{"SELECT TIMESTAMP_ADD(h.Ts, INTERVAL (SELECT MAX(o.Id) FROM Owners o) DAY) FROM HistTbl h", map[string]int{"histtbl": 1, "owners": 1}},
		{"SELECT TIMESTAMP_ADD(h.Ts, INTERVAL (SELECT COUNT(*) FROM HistTbl) HOUR) FROM HistTbl h", map[string]int{"histtbl": 2}},
		{"UPDATE HistTbl SET Ts = TIMESTAMP_ADD(Ts, INTERVAL (SeqId + 1) * 2 MINUTE) WHERE SeqId = @id", map[string]int{"histtbl": 1}},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			counts, _ := scanRelationshipOccurrences(tc.sql, visible)
			if !maps.Equal(counts, tc.want) {
				t.Fatalf("counts = %v, want %v", counts, tc.want)
			}
		})
	}
}

func TestIndexCompareSplicesHintsWithIntervalOperands(t *testing.T) {
	targets := []plancontract.ScanTarget{{Name: "T", Kind: "table", BaseTable: "T"}, {Name: "Idx", Kind: "secondary_index", BaseTable: "T"}}
	for _, tc := range []struct {
		name, before, hint, after string
		want                      []string
	}{
		{
			name:   "no hint",
			before: "/* keep INTERVAL x DAY */ SELECT TIMESTAMP_ADD(t.Ts, INTERVAL t.Id DAY), 'INTERVAL Id DAY' FROM T",
			after:  " AS t WHERE DATE_ADD(t.D, INTERVAL DIV(t.Id, 5) DAY) > @d",
			want:   []string{"", "@{FORCE_INDEX=_BASE_TABLE}", "@{FORCE_INDEX=Idx}"},
		},
		{
			name:   "kept records",
			before: "SELECT TIMESTAMP_ADD(t.Ts, INTERVAL (t.Id + 1) * 2 HOUR) FROM T",
			hint:   "@{ scan_method = batch , FORCE_INDEX=Idx}",
			after:  " t",
			want:   []string{"@{scan_method = batch}", "@{scan_method = batch, FORCE_INDEX=_BASE_TABLE}", "@{scan_method = batch, FORCE_INDEX=Idx}"},
		},
		{
			name:   "update target",
			before: "UPDATE T",
			hint:   "@{FORCE_INDEX=_BASE_TABLE}",
			after:  " SET Ts = TIMESTAMP_ADD(Ts, INTERVAL Id DAY) WHERE Id = @id",
			want:   []string{"", "@{FORCE_INDEX=_BASE_TABLE}", "@{FORCE_INDEX=Idx}"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			variants, err := indexPlanVariants(tc.before+tc.hint+tc.after, "T", 0, targets)
			if err != nil {
				t.Fatal(err)
			}
			if len(variants) != len(tc.want) {
				t.Fatalf("variants = %v", variants)
			}
			for i, v := range variants {
				if want := tc.before + tc.want[i] + tc.after; v.sql != want {
					t.Errorf("variant %s:\n got %q\nwant %q", v.label, v.sql, want)
				}
			}
		})
	}
	// Removing the only hint keeps adjacent tokens apart; an index name is
	// printed like the canonical path, quoted when reserved.
	reserved := []plancontract.ScanTarget{{Name: "T", Kind: "table", BaseTable: "T"}, {Name: "Group", Kind: "secondary_index", BaseTable: "T"}}
	for _, tc := range []struct{ sql, optimizer, forced string }{
		{
			"SELECT TIMESTAMP_ADD(t.Ts, INTERVAL t.Id MINUTE) FROM T@{FORCE_INDEX=_BASE_TABLE}AS t",
			"SELECT TIMESTAMP_ADD(t.Ts, INTERVAL t.Id MINUTE) FROM T AS t",
			"SELECT TIMESTAMP_ADD(t.Ts, INTERVAL t.Id MINUTE) FROM T@{FORCE_INDEX=`Group`}AS t",
		},
		{
			"SELECT 1 FROM T@{FORCE_INDEX=`Group`}WHERE DATE_ADD(D, INTERVAL Id DAY) > @d",
			"SELECT 1 FROM T WHERE DATE_ADD(D, INTERVAL Id DAY) > @d",
			"SELECT 1 FROM T@{FORCE_INDEX=`Group`}WHERE DATE_ADD(D, INTERVAL Id DAY) > @d",
		},
		{
			"UPDATE T@{FORCE_INDEX=_BASE_TABLE}SET Ts = TIMESTAMP_ADD(Ts, INTERVAL Id DAY) WHERE TRUE",
			"UPDATE T SET Ts = TIMESTAMP_ADD(Ts, INTERVAL Id DAY) WHERE TRUE",
			"UPDATE T@{FORCE_INDEX=`Group`}SET Ts = TIMESTAMP_ADD(Ts, INTERVAL Id DAY) WHERE TRUE",
		},
		{
			"SELECT * FROM (SELECT DATE_ADD(D, INTERVAL Id DAY) FROM T@{FORCE_INDEX=_BASE_TABLE})",
			"SELECT * FROM (SELECT DATE_ADD(D, INTERVAL Id DAY) FROM T)",
			"SELECT * FROM (SELECT DATE_ADD(D, INTERVAL Id DAY) FROM T@{FORCE_INDEX=`Group`})",
		},
		{
			// Hint records keep their original text, including an operand
			// rewritten for inspection only.
			"SELECT 1 FROM T@{X=INTERVAL Id DAY /* d */, FORCE_INDEX=_BASE_TABLE} t",
			"SELECT 1 FROM T@{X=INTERVAL Id DAY} t",
			"SELECT 1 FROM T@{X=INTERVAL Id DAY, FORCE_INDEX=`Group`} t",
		},
	} {
		variants, err := indexPlanVariants(tc.sql, "T", 0, reserved)
		if err != nil || len(variants) != 3 || variants[0].sql != tc.optimizer || variants[2].sql != tc.forced {
			t.Errorf("%s:\n got %v, %v\nwant %q and %q", tc.sql, variants, err, tc.optimizer, tc.forced)
		}
	}
	canonical, err := indexPlanVariants("SELECT Id FROM T", "T", 0, reserved)
	if err != nil || canonical[2].sql != "SELECT Id FROM T @{FORCE_INDEX=`Group`}" {
		t.Fatalf("canonical variants = %v, %v", canonical, err)
	}

	// Ordinary SQL keeps the canonical printing.
	variants, err := indexPlanVariants("SELECT  Id FROM T WHERE Id = @id", "T", 0, targets)
	if err != nil || variants[2].sql != "SELECT Id FROM T @{FORCE_INDEX=Idx} WHERE Id = @id" {
		t.Fatalf("variants = %v, %v", variants, err)
	}
}

func TestSeekComparisonWithIntervalOperands(t *testing.T) {
	// A hint record ending in a rewritten INTERVAL keeps its full span.
	hinted := "SELECT 1 FROM T@{FORCE_INDEX=ById, X=INTERVAL Id DAY} WHERE Id > 0"
	h, err := parseSeekComparisonSQL(hinted)
	if err != nil || h.beforeSize+"0"+h.afterSize != "SELECT 1 FROM T@{FORCE_INDEX=ById, X=INTERVAL Id DAY, SEEKABLE_KEY_SIZE=0} WHERE Id > 0" {
		t.Fatalf("got %+v, %v", h, err)
	}

	const prefix = "SELECT TIMESTAMP_ADD(s.Ts, INTERVAL DIV(s.Id, 5) DAY) AS t FROM T@{"
	const suffix = "} AS s WHERE DATE_ADD(s.D, INTERVAL s.Id DAY) > @d"
	got, err := parseSeekComparisonSQL(prefix + "FORCE_INDEX=ById, SEEKABLE_KEY_SIZE=1" + suffix)
	if err != nil {
		t.Fatal(err)
	}
	if got.forceIndex != "ById" || got.baseline != prefix+"FORCE_INDEX=ById "+suffix ||
		got.beforeSize+"0"+got.afterSize != prefix+"FORCE_INDEX=ById, SEEKABLE_KEY_SIZE=0"+suffix {
		t.Fatalf("got %+v", got)
	}
}
