package sqlinspect

import (
	"strings"
	"testing"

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
			stmts, rewritten, err := ParseWithIntervalOperands("", tc.sql, memefish.ParseStatements)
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
			_, rewritten, err := ParseWithIntervalOperands("", tc.sql, memefish.ParseStatements)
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
	stmts, _, err := ParseWithIntervalOperands("", "SELECT DATE_ADD(d, INTERVAL Id DAY) FROM T; SELECT 1", memefish.ParseStatements)
	if err != nil || len(stmts) != 2 {
		t.Fatalf("statements = %d, err = %v", len(stmts), err)
	}
}
