package catalogmodel

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cloudspannerecosystem/memefish/ast"
)

// ForeignKey preserves the declared positional mapping. Name is empty for
// an unnamed constraint. No generated constraint or index name is inferred.
type ForeignKey struct {
	Name, Referenced          string
	Columns, ReferenceColumns []string
	Enforced                  bool
	DeleteAction              string
}

func (t *Table) addForeignKey(tc *ast.TableConstraint, fk *ast.ForeignKey) error {
	key := ForeignKey{
		Columns: identNames(fk.Columns), Referenced: ObjectNameFromPath(fk.ReferenceTable).String(),
		ReferenceColumns: identNames(fk.ReferenceColumns), Enforced: fk.Enforcement != ast.NotEnforced,
		DeleteAction: string(fk.OnDelete),
	}
	if tc.Name != nil {
		key.Name = tc.Name.Name
		for _, prior := range t.ForeignKeys {
			if strings.EqualFold(prior.Name, key.Name) {
				return fmt.Errorf("table %s already has foreign key %s", t.Name, key.Name)
			}
		}
	}
	t.ForeignKeys = append(t.ForeignKeys, key)
	return nil
}

func (t *Table) dropForeignKey(name string) error {
	for i, fk := range t.ForeignKeys {
		if name != "" && strings.EqualFold(fk.Name, name) {
			t.ForeignKeys = slices.Delete(t.ForeignKeys, i, i+1)
			return nil
		}
	}
	return fmt.Errorf("table %s: DROP CONSTRAINT requires a known foreign key, got %s", t.Name, name)
}
