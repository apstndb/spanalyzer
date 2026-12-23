package spanalyzer

import (
	"fmt"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	googlesql "github.com/goccy/go-googlesql"
)

func RowTypeFromAnalyzerOutput(out *googlesql.AnalyzerOutput, schema *Catalog) (*spannerpb.StructType, error) {
	stmt, err := out.ResolvedStatement()
	if err != nil {
		return nil, err
	}
	switch s := stmt.(type) {
	case *googlesql.ResolvedQueryStmt:
		return RowTypeFromResolvedQuery(s, schema)
	case *googlesql.ResolvedInsertStmt:
		returning, err := s.Returning()
		if err != nil {
			return nil, fmt.Errorf("insert returning clause: %w", err)
		}
		return rowTypeFromOptionalReturningClause("insert", returning, s, schema)
	case *googlesql.ResolvedUpdateStmt:
		returning, err := s.Returning()
		if err != nil {
			return nil, fmt.Errorf("update returning clause: %w", err)
		}
		return rowTypeFromOptionalReturningClause("update", returning, s, schema)
	case *googlesql.ResolvedDeleteStmt:
		returning, err := s.Returning()
		if err != nil {
			return nil, fmt.Errorf("delete returning clause: %w", err)
		}
		return rowTypeFromOptionalReturningClause("delete", returning, s, schema)
	default:
		return nil, ErrStatementHasNoRowType
	}
}

func rowTypeFromOptionalReturningClause(stmtKind string, returning *googlesql.ResolvedReturningClause, stmt googlesql.ResolvedNode, schema *Catalog) (*spannerpb.StructType, error) {
	if returning == nil {
		return nil, ErrStatementHasNoRowType
	}
	rowType, err := rowTypeFromOutputColumns(returning, stmt, schema)
	if err != nil {
		return nil, fmt.Errorf("%s returning clause: %w", stmtKind, err)
	}
	return rowType, nil
}

func RowTypeFromResolvedQuery(query *googlesql.ResolvedQueryStmt, schema *Catalog) (*spannerpb.StructType, error) {
	return rowTypeFromOutputColumns(query, query, schema)
}

type resolvedOutputColumns interface {
	OutputColumnListSize() (int32, error)
	OutputColumnList2(int32) (*googlesql.ResolvedOutputColumn, error)
}

func rowTypeFromOutputColumns(outputs resolvedOutputColumns, stmt googlesql.ResolvedNode, schema *Catalog) (*spannerpb.StructType, error) {
	n, err := outputs.OutputColumnListSize()
	if err != nil {
		return nil, err
	}
	enums, err := descriptorlessEnums(stmt, schema)
	if err != nil {
		return nil, err
	}
	fields := make([]*spannerpb.StructType_Field, 0, n)
	for i := int32(0); i < n; i++ {
		outCol, err := outputs.OutputColumnList2(i)
		if err != nil {
			return nil, err
		}
		name, err := outCol.Name()
		if err != nil {
			return nil, err
		}
		resolvedCol, err := outCol.Column()
		if err != nil {
			return nil, err
		}
		pbType, err := resolvedOutputType(resolvedCol, enums)
		if err != nil {
			return nil, err
		}
		fields = append(fields, &spannerpb.StructType_Field{Name: name, Type: pbType})
	}
	return &spannerpb.StructType{Fields: fields}, nil
}

func TypeFromAnalyzerOutput(out *googlesql.AnalyzerOutput) (*spannerpb.Type, error) {
	expr, err := out.ResolvedExpr()
	if err != nil {
		return nil, err
	}
	typ, err := expr.Type()
	if err != nil {
		return nil, err
	}
	return SpannerTypeFromGoogleSQLType(typ)
}

func resolvedOutputType(col *googlesql.ResolvedColumn, enums map[int32]*TypeSpec) (*spannerpb.Type, error) {
	gsType, err := col.Type()
	if err != nil {
		return nil, err
	}
	t, err := SpannerTypeFromGoogleSQLType(gsType)
	if err != nil || t.Code != spannerpb.TypeCode_INT64 || len(enums) == 0 {
		return t, err
	}
	id, err := col.ColumnId()
	if err != nil {
		return nil, err
	}
	if enum := enums[id]; enum != nil {
		return enum.SpannerPB()
	}
	return t, nil
}

// Only programmatic catalogs can supply ENUM columns without descriptors.
// In that case the frontend uses INT64. Avoid walking the resolved tree
// for ordinary catalogs, where the output type is already authoritative.
func descriptorlessEnums(stmt googlesql.ResolvedNode, schema *Catalog) (map[int32]*TypeSpec, error) {
	if schema == nil || schema.ProtoDescriptors != nil {
		return nil, nil
	}
	for _, table := range schema.Tables {
		for _, col := range table.Columns {
			if col.Type != nil && col.Type.Code == spannerpb.TypeCode_ENUM {
				enums := make(map[int32]*TypeSpec)
				err := collectScannedEnums(stmt, schema, enums)
				return enums, err
			}
		}
	}
	return nil, nil
}

// A CTE or derived table can reuse both names. Match the column ID from
// the scan and use the full table name to distinguish named schemas.
func collectScannedEnums(node googlesql.ResolvedNode, schema *Catalog, enums map[int32]*TypeSpec) error {
	if scan, ok := node.(*googlesql.ResolvedTableScan); ok {
		table, err := scan.Table()
		if err != nil {
			return err
		}
		name, err := table.FullName()
		if err != nil {
			return err
		}
		t := schema.Tables[name]
		if t == nil {
			return nil
		}
		columns, err := scan.ColumnList()
		if err != nil {
			return err
		}
		for _, col := range columns {
			columnName, err := col.Name()
			if err != nil {
				return err
			}
			c, _ := t.Column(columnName)
			if c == nil || c.Type == nil || c.Type.Code != spannerpb.TypeCode_ENUM {
				continue
			}
			id, err := col.ColumnId()
			if err != nil {
				return err
			}
			enums[id] = c.Type
		}
		return nil
	}
	children, err := node.GetChildNodes()
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := collectScannedEnums(child, schema, enums); err != nil {
			return err
		}
	}
	return nil
}

func TypeSpecFromSpannerPB(t *spannerpb.Type) (*TypeSpec, error) {
	if t == nil {
		return nil, fmt.Errorf("nil Spanner protobuf type")
	}
	switch t.Code {
	case spannerpb.TypeCode_ARRAY:
		elem, err := TypeSpecFromSpannerPB(t.ArrayElementType)
		if err != nil {
			return nil, err
		}
		return &TypeSpec{Code: spannerpb.TypeCode_ARRAY, ArrayElement: elem}, nil
	case spannerpb.TypeCode_STRUCT:
		fields := make([]StructField, 0, len(t.GetStructType().GetFields()))
		for i, field := range t.GetStructType().GetFields() {
			if field == nil {
				return nil, fmt.Errorf("struct field %d is nil", i)
			}
			spec, err := TypeSpecFromSpannerPB(field.Type)
			if err != nil {
				return nil, err
			}
			fields = append(fields, StructField{Name: field.Name, Type: spec})
		}
		return &TypeSpec{Code: spannerpb.TypeCode_STRUCT, StructFields: fields}, nil
	case spannerpb.TypeCode_PROTO, spannerpb.TypeCode_ENUM:
		return &TypeSpec{Code: t.Code, ProtoTypeFQN: t.ProtoTypeFqn}, nil
	default:
		return &TypeSpec{Code: t.Code}, nil
	}
}
