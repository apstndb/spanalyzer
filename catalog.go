package spanalyzer

import "github.com/apstndb/spanalyzer/internal/catalogmodel"

// These aliases preserve the mutable catalog API for existing callers.
// Prefer ddl.Parse for a read-only snapshot of declared objects.
type (
	Catalog              = catalogmodel.Catalog
	ObjectName           = catalogmodel.ObjectName
	Table                = catalogmodel.Table
	ForeignKey           = catalogmodel.ForeignKey
	Index                = catalogmodel.Index
	View                 = catalogmodel.View
	PropertyGraph        = catalogmodel.PropertyGraph
	Sequence             = catalogmodel.Sequence
	Model                = catalogmodel.Model
	ModelColumn          = catalogmodel.ModelColumn
	Function             = catalogmodel.Function
	FunctionParameter    = catalogmodel.FunctionParameter
	GraphElement         = catalogmodel.GraphElement
	GraphEndpoint        = catalogmodel.GraphEndpoint
	GraphLabelProperties = catalogmodel.GraphLabelProperties
	GraphProperties      = catalogmodel.GraphProperties
	GraphDerivedProperty = catalogmodel.GraphDerivedProperty
	Column               = catalogmodel.Column
	KeyPart              = catalogmodel.KeyPart
	TypeSpec             = catalogmodel.TypeSpec
	StructField          = catalogmodel.StructField
	ProtoDescriptorSet   = catalogmodel.ProtoDescriptorSet
)

// BuildSchemaCatalog accepts Spanner GoogleSQL DDL and adds the system tables.
func BuildSchemaCatalog(path, ddlSQL string) (*Catalog, error) {
	c, err := catalogmodel.Build(path, ddlSQL)
	if err != nil {
		return nil, err
	}
	if err = addInformationSchemaTables(c); err != nil {
		return nil, err
	}
	if err = addSpannerSysTables(c); err != nil {
		return nil, err
	}
	return c, nil
}

// ParseTypeSpec parses a query parameter type or a Spanner schema type.
func ParseTypeSpec(path, typeSQL string) (*TypeSpec, error) {
	return catalogmodel.ParseTypeSpec(path, typeSQL)
}

// LoadProtoDescriptorSetFiles loads and merges the supplied descriptor sets.
func LoadProtoDescriptorSetFiles(paths []string) (*ProtoDescriptorSet, error) {
	return catalogmodel.LoadProtoDescriptorSetFiles(paths)
}
