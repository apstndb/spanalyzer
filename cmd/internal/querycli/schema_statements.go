package querycli

import (
	"fmt"
	"strings"

	"github.com/apstndb/spanalyzer/internal/catalogmodel"
	"github.com/cloudspannerecosystem/memefish/ast"
)

// schemaStatements keeps PLAN and PROFILE on the same parser as offline
// inspection. Keep normal serialization except when a qualified index
// parent was restored into a single Ident. Calling SQL on that node would
// quote the dot and change its meaning.
func schemaStatements(path, sql string) ([]string, error) {
	ddls, err := catalogmodel.ParseScript(path, sql)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ddls))
	for _, stmt := range ddls {
		if idx, ok := stmt.(*ast.CreateIndex); ok && idx.InterleaveIn != nil && strings.Contains(idx.InterleaveIn.TableName.Name, ".") {
			lo, hi := int(idx.Pos()), int(idx.End())
			if lo < 0 || hi <= lo || hi > len(sql) {
				return nil, fmt.Errorf("invalid index statement range in %s", path)
			}
			out = append(out, sql[lo:hi])
		} else {
			out = append(out, stmt.SQL())
		}
	}
	return out, nil
}
