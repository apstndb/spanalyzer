package mutationcount

import (
	"encoding/json"
	"strings"

	spannerpb "cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/cloudspannerecosystem/memefish/ast"
	"google.golang.org/protobuf/types/known/structpb"
)

// mutationDMLPredicateKey collects mandatory unqualified column = literal
// predicates. It deliberately does not evaluate predicates, infer cardinality,
// use old-row assertions as keys, or search inside OR/NOT/subqueries. An AND's
// remaining terms can only narrow the rows selected by these equalities.
func mutationDMLPredicateKey(where *ast.Where) map[string]interface{} {
	key := map[string]interface{}{}
	var visit func(ast.Expr)
	visit = func(expr ast.Expr) {
		switch expr := expr.(type) {
		case *ast.ParenExpr:
			visit(expr.Expr)
		case *ast.BinaryExpr:
			if string(expr.Op) == "AND" {
				visit(expr.Left)
				visit(expr.Right)
			} else if string(expr.Op) == "=" {
				for _, pair := range [][2]ast.Expr{{expr.Left, expr.Right}, {expr.Right, expr.Left}} {
					column, ok := pair[0].(*ast.Ident)
					value, literal := mutationLiteralValue(pair[1])
					if ok && literal {
						// Any one equality is a necessary condition, even if
						// another term contradicts it and no row can match.
						key[strings.ToLower(column.Name)] = value
					}
				}
			}
		}
	}
	if where != nil {
		visit(where.Expr)
	}
	return key
}

func mutationIsolatedTables(s *mutationCountSchemaModel) map[string]bool {
	isolated := map[string]bool{}
	for name, table := range s.Tables {
		isolated[name] = !table.Queue && table.Parent == "" && len(table.Unknown) == 0
	}
	for _, table := range s.Tables {
		if table.Parent != "" {
			isolated[strings.ToLower(table.Parent)] = false
		}
	}
	for _, fk := range s.ForeignKeys {
		isolated[strings.ToLower(fk.Table)] = false
		isolated[strings.ToLower(fk.Referenced)] = false
	}
	return isolated
}

// mutationStageKeysDisjoint proves nonoverlap of the base-row keys across
// stages. FK/interleave effects, queues, and schema history remain
// outside this proof, even when the explicitly written row keys differ. The
// second result marks repeated DML keys on tables shared by the two stages.
func mutationStageKeysDisjoint(s *mutationCountSchemaModel, dml, buffered []mutationCountOperation, related, isolated map[string]bool) (disjoint, repeatedDML bool) {
	keys := map[string]map[string]bool{}
	for _, op := range buffered {
		name := strings.ToLower(op.Table)
		if related[name] {
			if !isolated[name] {
				return false, false
			}
			keys[name] = map[string]bool{}
		}
	}
	for _, op := range dml {
		if tableKeys, needed := keys[strings.ToLower(op.Table)]; needed {
			key, ok := mutationStagePrimaryKey(s, op)
			if !ok {
				return false, false
			}
			repeatedDML = repeatedDML || tableKeys[key]
			tableKeys[key] = true
		}
	}
	for _, op := range buffered {
		if tableKeys, needed := keys[strings.ToLower(op.Table)]; needed {
			key, ok := mutationStagePrimaryKey(s, op)
			if !ok || len(tableKeys) == 0 || tableKeys[key] {
				return false, false
			}
		}
	}
	return true, repeatedDML
}

func mutationStagePrimaryKey(s *mutationCountSchemaModel, op mutationCountOperation) (string, bool) {
	values := op.Values
	if op.Channel == "dml" && (op.Kind == "update" || op.Kind == "delete") {
		values = op.PredicateKey
	} else if op.Kind == "delete" && !op.DeleteKey {
		return "", false
	}
	table := s.Tables[strings.ToLower(op.Table)]
	pks := mutationPrimaryKeys(table.Table)
	if len(pks) == 0 {
		return "", false
	}
	key := make([]interface{}, 0, len(pks))
	for _, name := range pks {
		column, _ := table.Table.Column(name)
		value, known := values[strings.ToLower(name)]
		if !known || column == nil || column.Type == nil || table.Generated[strings.ToLower(name)] != "" {
			return "", false
		}
		// Limit equality to scalar encodings whose SQL literals and wire
		// values have matching semantics. In particular, do not compare raw
		// float JSON (-0/NaN), timestamp precision, or SQL bytes as base64.
		switch column.Type.Code {
		case spannerpb.TypeCode_INT64, spannerpb.TypeCode_STRING, spannerpb.TypeCode_BOOL, spannerpb.TypeCode_DATE:
		default:
			return "", false
		}
		wire, err := structpb.NewValue(value)
		if err != nil {
			return "", false
		}
		normalized, err := mutationProtoValue(column.Type, wire, column.NotNull, false)
		if err != nil {
			return "", false
		}
		key = append(key, normalized)
	}
	encoded, err := json.Marshal(key)
	return string(encoded), err == nil
}

// mutationSameRowUpdates checks the narrower case in which every statement
// and buffered write updates one existing row. Verify the primary key from
// the operations themselves, independently of the supplied old images.
func mutationSameRowUpdates(s *mutationCountSchemaModel, dml, buffered []mutationCountOperation, isolated map[string]bool) bool {
	name := strings.ToLower(dml[0].Table)
	t := s.Tables[name]
	if !isolated[name] || s.IndexSource != "ddl_declared_only" || len(t.Expressions) != 0 || len(t.OnUpdate) != 0 {
		return false
	}
	for _, index := range s.Indexes[name] {
		unique, known := s.DeclaredIndexUnique[index.Name]
		if !known || unique || index.Managed || index.PredicateUnknown || index.Origin != "ddl" {
			return false
		}
	}
	key, ok := mutationStagePrimaryKey(s, dml[0])
	if !ok {
		return false
	}
	// Limit this refinement to literal assignments with comparable wire
	// values. A missing old column differs from an explicitly supplied NULL.
	image := mutationLowerMap(dml[0].Facts.Old)
	for _, c := range t.Table.Columns {
		k := strings.ToLower(c.Name)
		if c.PrimaryKey {
			// PredicateKey comes from "=". A NULL operand cannot prove
			// that a DML statement matched a particular row.
			value, known := buffered[0].Values[k]
			if !known || value == nil {
				return false
			}
			image[k] = value
			continue
		}
		if c.Type == nil {
			return false
		}
		switch c.Type.Code {
		case spannerpb.TypeCode_INT64, spannerpb.TypeCode_STRING, spannerpb.TypeCode_BOOL:
		default:
			return false
		}
	}
	for _, stage := range [][]mutationCountOperation{dml, buffered} {
		for _, op := range stage {
			if op.Kind != "update" || strings.ToLower(op.Table) != name || op.Facts.Exists == nil || !*op.Facts.Exists {
				return false
			}
			if id, known := mutationStagePrimaryKey(s, op); !known || id != key {
				return false
			}
			for _, c := range t.Table.Columns {
				k := strings.ToLower(c.Name)
				v, exists := op.Facts.Old[k]
				if (!exists && !c.PrimaryKey) || (exists && v != image[k]) {
					return false
				}
			}
			// The old image advances after each DML statement. Every
			// buffered fact describes the same post-DML, pre-commit row.
			if op.Channel != "dml" {
				if _, ok := mutationRowIdentity(s, op); !ok {
					return false
				}
				continue
			}
			if op.Facts.Rows == nil || *op.Facts.Rows != 1 {
				return false
			}
			for _, col := range op.Columns {
				k := strings.ToLower(col)
				v, known := op.Values[k]
				if !known {
					return false
				}
				image[k] = v
			}
		}
	}
	return true
}
