// Package gocode generates Go source from Spanner result metadata.
// It accepts decoded protobufs and does not parse SQL or open a database.
package gocode

import (
	"fmt"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/gorow"
)

// Options names the emitted package and exported row type. The zero value
// uses package main and type QueryRow.
type Options struct {
	Package string
	Name    string
}

// Row renders a Go source file with Spanner field tags. Use the row type
// from a regular GoogleSQL result with a distinct name for every field.
// Row rejects type annotations, including PostgreSQL annotations in
// nested fields and array elements.
// Metadata alone cannot establish nullability, whether a statement runs,
// or whether a client can decode every value.
//
// The client can decode into zero-valued fields for PROTO ([]byte),
// ENUM (spanner.NullInt64), and INTERVAL (spanner.NullInterval). Arrays
// preserve nullable elements and distinguish nil from empty slices.
//
// Row never writes a file. It returns no source on invalid metadata or names.
func Row(row *spannerpb.StructType, opts Options) ([]byte, error) {
	if opts.Package != "" && gorow.PackageIdentifier(opts.Package) != opts.Package {
		return nil, fmt.Errorf("invalid output package %q, use a lowercase Go identifier", opts.Package)
	}
	if opts.Name != "" && gorow.ExportedIdentifier(opts.Name, "QueryRow") != opts.Name {
		return nil, fmt.Errorf("invalid row name %q, use an exported Go name without underscores", opts.Name)
	}
	if err := checkFields(row, make(map[*spannerpb.StructType]bool)); err != nil {
		return nil, err
	}
	src, err := gorow.GenerateGoStructFromSpannerStructType(row, gorow.Options{
		PackageName: opts.Package, StructName: opts.Name, Target: gorow.TargetSpanner,
	})
	if err != nil {
		return nil, err
	}
	return []byte(src), nil
}

func checkFields(row *spannerpb.StructType, visiting map[*spannerpb.StructType]bool) error {
	if len(row.GetFields()) == 0 {
		return fmt.Errorf("expected at least one result field")
	}
	if visiting[row] {
		return fmt.Errorf("recursive struct type")
	}
	visiting[row] = true
	defer delete(visiting, row)
	names := make(map[string]bool, len(row.Fields))
	for i, field := range row.Fields {
		name := field.GetName()
		if strings.TrimSpace(name) == "" || strings.HasPrefix(name, "$") || name == "-" {
			return fmt.Errorf("field %d needs an explicit alias", i+1)
		}
		key := strings.ToLower(name)
		if names[key] {
			return fmt.Errorf("field %d repeats the name %q", i+1, name)
		}
		names[key] = true
		if err := checkType(field.GetType(), visiting); err != nil {
			return fmt.Errorf("field %d (%s): %w", i+1, name, err)
		}
	}
	return nil
}

func checkType(t *spannerpb.Type, visiting map[*spannerpb.StructType]bool) error {
	// An annotated wire type can require a different Go representation.
	// Reject it before the renderer discards the annotation.
	if a := t.GetTypeAnnotation(); a != spannerpb.TypeAnnotationCode_TYPE_ANNOTATION_CODE_UNSPECIFIED {
		return fmt.Errorf("unsupported Spanner type annotation %s", a)
	}
	if t.GetCode() != spannerpb.TypeCode_ARRAY && t.GetArrayElementType() != nil {
		return fmt.Errorf("unexpected array element metadata")
	}
	if t.GetCode() != spannerpb.TypeCode_STRUCT && t.GetStructType() != nil {
		return fmt.Errorf("unexpected struct metadata")
	}
	switch t.GetCode() {
	case spannerpb.TypeCode_ARRAY:
		if t.GetArrayElementType().GetCode() == spannerpb.TypeCode_ARRAY {
			return fmt.Errorf("nested arrays need an intervening struct")
		}
		return checkType(t.GetArrayElementType(), visiting)
	case spannerpb.TypeCode_STRUCT:
		return checkFields(t.GetStructType(), visiting)
	case spannerpb.TypeCode_ENUM, spannerpb.TypeCode_PROTO:
		if t.GetProtoTypeFqn() == "" {
			return fmt.Errorf("missing proto type name")
		}
	case spannerpb.TypeCode_BOOL, spannerpb.TypeCode_INT64, spannerpb.TypeCode_FLOAT32, spannerpb.TypeCode_FLOAT64,
		spannerpb.TypeCode_TIMESTAMP, spannerpb.TypeCode_DATE, spannerpb.TypeCode_STRING, spannerpb.TypeCode_BYTES,
		spannerpb.TypeCode_NUMERIC, spannerpb.TypeCode_JSON, spannerpb.TypeCode_UUID, spannerpb.TypeCode_INTERVAL:
	default:
		return fmt.Errorf("unsupported Spanner type %s", t.GetCode())
	}
	return nil
}
