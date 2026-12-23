package optparam

import (
	"fmt"
	"strings"

	"github.com/cloudspannerecosystem/memefish"
	"github.com/cloudspannerecosystem/memefish/ast"
)

// ValidateNullComparisons checks caller-written SQL after marker expansion.
// A marker elsewhere in the template cannot make an ordinary equality
// null-safe. Check each use in each rendered variant, including choices.
func ValidateNullComparisons(variants []Variant, params []Param) error {
	names := make(map[string]string)
	for _, p := range params {
		if p.Mode == ModeNullIsNull {
			names[strings.ToLower(p.Name)] = p.Name
		}
	}
	if len(names) == 0 {
		return nil
	}
	for _, v := range variants {
		// ParseStatements accepts a trailing terminator and comments.
		stmts, err := memefish.ParseStatements("query.sql", v.SQL)
		if err != nil {
			return fmt.Errorf("variant %s: cannot verify null_is_null comparisons: %w", v.Key(), err)
		}
		if len(stmts) != 1 {
			return fmt.Errorf("variant %s: expected one statement for null_is_null comparisons, got %d", v.Key(), len(stmts))
		}
		// Preorder visits each comparison before its operands. Match the
		// parameter node itself so an outer comparison cannot bless a use
		// nested in another expression or a subquery.
		safe := make(map[*ast.Param]bool)
		seen := make(map[string]bool)
		for n := range ast.Preorder(stmts[0]) {
			switch x := n.(type) {
			case *ast.IsDistinctFromExpr:
				if x.Not {
					for _, side := range []ast.Expr{x.Left, x.Right} {
						if p := directParam(side); p != nil {
							safe[p] = true
						}
					}
				}
			case *ast.Param:
				if name, ok := names[strings.ToLower(x.Name)]; ok {
					if !safe[x] {
						return nullComparisonError(v, name, "must be a direct operand of IS NOT DISTINCT FROM in every use")
					}
					seen[name] = true
				}
			}
		}
		for _, p := range params {
			if p.Mode == ModeNullIsNull && !seen[p.Name] {
				return nullComparisonError(v, p.Name, "is missing and must appear in every variant")
			}
		}
	}
	return nil
}

func directParam(expr ast.Expr) *ast.Param {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.Expr
		case *ast.Param:
			return e
		default:
			return nil
		}
	}
}

func nullComparisonError(v Variant, name, reason string) error {
	return fmt.Errorf("variant %s: param %q (null_is_null) %s. "+
		"Write column IS NOT DISTINCT FROM @%s or use /*?null_is_null:%s*/ column = @%s /*?end*/", v.Key(), name, reason, name, name, name)
}
