package catalogmodel

import (
	"fmt"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/schema"
	"github.com/cloudspannerecosystem/memefish/ast"
)

func (t *Table) setRowDeletionPolicy(p *ast.RowDeletionPolicy, replace bool) error {
	if replace && t.RowDeletionPolicy == nil {
		return fmt.Errorf("table %s has no row deletion policy to replace", t.Name)
	}
	if !replace && t.RowDeletionPolicy != nil {
		return fmt.Errorf("table %s already has a row deletion policy", t.Name)
	}
	col, _ := t.Column(p.ColumnName.Name)
	if col == nil || col.Name != p.ColumnName.Name || col.Type.Code != spannerpb.TypeCode_TIMESTAMP {
		return fmt.Errorf("table %s: row deletion policy requires a TIMESTAMP column, got %s", t.Name, p.ColumnName.Name)
	}
	days, err := intValue(p.NumDays)
	if err != nil {
		return fmt.Errorf("table %s: row deletion policy interval: %w", t.Name, err)
	}
	t.RowDeletionPolicy = &schema.RowDeletionPolicy{Column: col.Name, Days: days}
	return nil
}

// SET INTERLEAVE changes enforcement without moving the table. Migrating
// to CASCADE requires an enforced parent first.
// https://docs.cloud.google.com/spanner/docs/reference/standard-sql/data-definition-language#alter_table
func (t *Table) setInterleave(alt *ast.SetInterleaveIn) error {
	parent := ObjectNameFromPath(alt.TableName).String()
	if t.Interleave == nil || t.Interleave.Parent != parent {
		return fmt.Errorf("table %s is not interleaved in %s", t.Name, parent)
	}
	if !alt.Enforced && alt.OnDelete != "" {
		return fmt.Errorf("table %s: ON DELETE requires INTERLEAVE IN PARENT", t.Name)
	}
	if !t.Interleave.Enforced && alt.OnDelete == ast.OnDeleteCascade {
		return fmt.Errorf("table %s: enforce the parent before enabling ON DELETE CASCADE", t.Name)
	}
	t.Interleave.Enforced = alt.Enforced
	t.Interleave.DeleteAction = string(alt.OnDelete)
	return nil
}

// An unqualified name refers to the default schema even when the
// child is qualified. Inferring the child's schema can invent a parent.
func checkParentSchema(child ObjectName, parent string) error {
	prefix := func(s string) string {
		if i := strings.LastIndexByte(s, '.'); i >= 0 {
			return s[:i]
		}
		return ""
	}
	if prefix(child.String()) != prefix(parent) {
		return fmt.Errorf("table %s and its interleave parent %s must share a schema", child, parent)
	}
	return nil
}
