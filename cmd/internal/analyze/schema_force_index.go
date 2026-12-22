package analyze

import (
	"fmt"
	"strings"

	googlesql "github.com/goccy/go-googlesql"
)

const baseTableIndex = "_BASE_TABLE"

// Some placements accepted by the frontend, including a directive on a
// CTE reference, cannot be assigned to a specific base table scan. Failing
// the statement avoids silently comparing indexes the caller excluded.
func checkForceIndexScope(n googlesql.ResolvedNode) error {
	switch v := n.(type) {
	case *googlesql.ResolvedQueryStmt, *googlesql.ResolvedTableScan:
		// These directives are applied by analyze and recordScan.
	case interface {
		HintList() ([]*googlesql.ResolvedOption, error)
	}:
		name, err := forceIndex(v.HintList())
		if err != nil {
			return err
		}
		if name != "" {
			return fmt.Errorf("cannot apply FORCE_INDEX %q outside a statement or a direct table scan", name)
		}
	}
	return nil
}

// Read resolved hints on the statement and the actual table scan. Other
// tables, comments and strings containing FORCE_INDEX have no effect here.
func forceIndex(hints []*googlesql.ResolvedOption, err error) (string, error) {
	if err != nil {
		return "", err
	}
	var result string
	for _, hint := range hints {
		name, err := hint.Name()
		if err != nil {
			return "", err
		}
		if !strings.EqualFold(name, "FORCE_INDEX") {
			continue
		}
		qualifier, err := hint.Qualifier()
		if err != nil {
			return "", err
		}
		if qualifier != "" && !strings.EqualFold(qualifier, "spanner") {
			return "", fmt.Errorf("unsupported FORCE_INDEX qualifier %q", qualifier)
		}
		if result != "" {
			return "", fmt.Errorf("duplicate FORCE_INDEX directive")
		}
		expr, err := hint.Value()
		if err != nil {
			return "", err
		}
		lit, ok := expr.(*googlesql.ResolvedLiteral)
		if !ok {
			return "", fmt.Errorf("FORCE_INDEX requires a literal index name")
		}
		value, err := lit.Value()
		if err != nil {
			return "", err
		}
		kind, err := value.TypeKind()
		if err != nil {
			return "", err
		}
		isNull, err := value.IsNull()
		if err != nil {
			return "", err
		}
		// The native StringValue accessor requires a non-null string.
		if kind != googlesql.TypeKindTypeString || isNull {
			return "", fmt.Errorf("FORCE_INDEX requires a non-null string")
		}
		result, err = value.StringValue()
		if err != nil {
			return "", err
		}
		if result == "" {
			return "", fmt.Errorf("empty FORCE_INDEX directive")
		}
	}
	return result, nil
}

func (a *queryInspector) indexName(hint string) (string, error) {
	if hint == "" {
		return "", nil
	}
	if strings.EqualFold(hint, baseTableIndex) {
		return baseTableIndex, nil
	}
	for _, idx := range a.indexes {
		// The documented string form for named schemas quotes each part.
		if strings.EqualFold(hint, idx.Name) || strings.EqualFold(hint, "`"+strings.ReplaceAll(idx.Name, ".", "`.`")+"`") {
			return idx.Name, nil
		}
	}
	return "", fmt.Errorf("FORCE_INDEX %q does not name a declared regular index of %q", hint, a.table.Name)
}
