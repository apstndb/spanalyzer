// Package catalogmodel builds the mutable GoogleSQL DDL model without a SQL analyzer.
package catalogmodel

import (
	"fmt"
	"strconv"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/schema"
	"github.com/cloudspannerecosystem/memefish/ast"
)

type Catalog struct {
	Tables           map[string]*Table
	Indexes          map[string]*Index
	Views            map[string]*View
	ViewOrder        []string
	PropertyGraphs   map[string]*PropertyGraph
	Sequences        map[string]*Sequence
	Models           map[string]*Model
	Functions        map[string]*Function
	ProtoTypes       map[string]bool
	ProtoDescriptors *ProtoDescriptorSet
}

type ObjectName struct {
	Parts []string
}

func (n ObjectName) String() string {
	return strings.Join(n.Parts, ".")
}

type Table struct {
	Name              ObjectName
	Columns           []*Column
	PrimaryKey        []*KeyPart
	ForeignKeys       []ForeignKey
	Interleave        *schema.Interleave
	RowDeletionPolicy *schema.RowDeletionPolicy
	Synonyms          []string
}

type Index struct {
	Name          ObjectName
	TableName     ObjectName
	Keys          []*KeyPart
	StoredColumns []string
	InterleaveIn  string
	NullFiltered  bool
	Unique        bool
	PredicateSQL  string
}

func (t *Table) Column(name string) (*Column, int) {
	for i, c := range t.Columns {
		if strings.EqualFold(c.Name, name) {
			return c, i
		}
	}
	return nil, -1
}

type View struct {
	Name  ObjectName
	Query string
}

type PropertyGraph struct {
	Name       string
	RawSQL     string
	NodeTables []*GraphElement
	EdgeTables []*GraphElement
}

type Sequence struct {
	Name ObjectName
}

type Model struct {
	Name    string
	Inputs  []*ModelColumn
	Outputs []*ModelColumn
}

type ModelColumn struct {
	Name string
	Type *TypeSpec
}

// Function is a schema function: a Spanner remote function
// (LANGUAGE REMOTE) or a GoogleSQL SQL UDF.
type Function struct {
	Name       ObjectName
	Parameters []*FunctionParameter
	// ReturnType is the declared RETURNS type. It is nil for a SQL UDF that
	// omits RETURNS; the GoogleSQL catalog then infers the result type from
	// Definition.
	ReturnType *TypeSpec
	// Definition is the SQL UDF body expression as unparsed by the DDL
	// parser. An empty Definition is a signature-only Spanner remote function
	// (LANGUAGE REMOTE), the form Function had before SQL UDF support, so a
	// Function built with only Name, Parameters and ReturnType still
	// registers as a remote function.
	Definition string
}

type FunctionParameter struct {
	Name string
	Type *TypeSpec
	// Default is the SQL text of the parameter's DEFAULT expression, or
	// empty when it has none. Only SQL UDF parameters can have one.
	Default string
}

type GraphElement struct {
	Name              string
	Alias             string
	KeyColumns        []string
	Source            *GraphEndpoint
	Destination       *GraphEndpoint
	Labels            []*GraphLabelProperties
	Properties        *GraphProperties
	PropertiesSQL     string
	DynamicLabel      string
	DynamicProperties string
}

type GraphEndpoint struct {
	KeyColumns       []string
	ElementReference string
	ReferenceColumns []string
}

type GraphLabelProperties struct {
	Name          string
	Default       bool
	Properties    *GraphProperties
	PropertiesSQL string
}

type GraphProperties struct {
	NoProperties      bool
	AllColumns        bool
	ExceptColumns     []string
	DerivedProperties []*GraphDerivedProperty
}

type GraphDerivedProperty struct {
	Name string
	SQL  string
}

type Column struct {
	Name                 string
	Type                 *TypeSpec
	NotNull              bool
	Hidden               bool
	PrimaryKey           bool
	DefaultSQL           string
	GeneratedSQL         string
	OnUpdateSQL          string
	AllowCommitTimestamp bool
}

type KeyPart struct {
	Expression string
	Name       string
	Desc       bool
}

// TypeSpec is this package's internal schema type representation.
//
// It intentionally sits between Spanner DDL, the GoogleSQL frontend type
// system, and spannerpb.Type. Spanner DDL contains details that either are not
// representable in ResultSet Type metadata or are needed before descriptor
// resolution, such as TOKENLIST columns, STRING/BYTES length modifiers,
// STRING(MAX), and named proto or enum references from PROTO BUNDLE. Keeping
// those details here lets the catalog build GoogleSQL analyzer types first and
// convert only final analyzer results to spannerpb.Type.
type TypeSpec struct {
	Code         spannerpb.TypeCode
	Tokenlist    bool
	ArrayElement *TypeSpec
	StructFields []StructField
	ProtoTypeFQN string
	Length       *int64
	Max          bool
}

type StructField struct {
	Name string
	Type *TypeSpec
}

// Build parses user declarations only. The SQL frontend adds its system schemas separately.
func Build(path, ddlSQL string) (*Catalog, error) {
	return build(path, ddlSQL, false)
}

// BuildForAnalysis records expression keys without assigning them a column
// name. They cannot change logical result types. Code generation by key and
// mutation accounting use Build, which fails closed on unnamed keys.
func BuildForAnalysis(path, ddlSQL string) (*Catalog, error) {
	return build(path, ddlSQL, true)
}

func build(path, ddlSQL string, expressions bool) (*Catalog, error) {
	ddls, err := ParseScript(path, ddlSQL)
	if err != nil {
		return nil, err
	}
	catalog := &Catalog{
		Tables:         map[string]*Table{},
		Indexes:        map[string]*Index{},
		Views:          map[string]*View{},
		PropertyGraphs: map[string]*PropertyGraph{},
		Sequences:      map[string]*Sequence{},
		Models:         map[string]*Model{},
		Functions:      map[string]*Function{},
		ProtoTypes:     map[string]bool{},
	}
	for _, ddl := range ddls {
		if err := catalog.applyDDL(ddl, expressions); err != nil {
			return nil, err
		}
	}
	return catalog, nil
}

func (c *Catalog) ApplyDDL(ddl ast.DDL) error {
	return c.applyDDL(ddl, false)
}
func (c *Catalog) applyDDL(ddl ast.DDL, expressions bool) error {
	switch ddl := ddl.(type) {
	case *ast.CreateTable:
		return c.applyCreateTable(ddl)
	case *ast.AlterTable:
		return c.applyAlterTable(ddl)
	case *ast.DropTable:
		delete(c.Tables, ObjectNameFromPath(ddl.Name).String())
		return nil
	case *ast.CreateView:
		name := ObjectNameFromPath(ddl.Name)
		return c.applyCreateView(ddl, name)
	case *ast.DropView:
		c.dropView(ObjectNameFromPath(ddl.Name).String())
		return nil
	case *ast.CreatePropertyGraph:
		return c.applyCreatePropertyGraph(ddl)
	case *ast.DropPropertyGraph:
		delete(c.PropertyGraphs, ddl.Name.Name)
		return nil
	case *ast.CreateSequence:
		return c.applyCreateSequence(ddl)
	case *ast.AlterSequence:
		// Sequence options do not affect query result row types. The sequence
		// object itself is enough for GET_NEXT_SEQUENCE_VALUE analysis.
		return nil
	case *ast.DropSequence:
		delete(c.Sequences, ObjectNameFromPath(ddl.Name).String())
		return nil
	case *ast.CreateModel:
		return c.applyCreateModel(ddl)
	case *ast.AlterModel:
		// Model options do not affect query row types. Keep the registered
		// model input/output schema unchanged.
		return nil
	case *ast.DropModel:
		delete(c.Models, ddl.Name.Name)
		return nil
	case *ast.CreateFunction:
		return c.applyCreateFunction(ddl)
	case *ast.DropFunction:
		delete(c.Functions, ObjectNameFromPath(ddl.Name).String())
		return nil
	case *ast.CreateProtoBundle:
		return c.applyCreateProtoBundle(ddl)
	case *ast.AlterProtoBundle:
		return c.applyAlterProtoBundle(ddl)
	case *ast.DropProtoBundle:
		clear(c.ProtoTypes)
		return nil
	case *ast.CreateIndex:
		return c.applyCreateIndex(ddl, expressions)
	case *ast.AlterIndex:
		return c.applyAlterIndex(ddl)
	case *ast.DropIndex:
		delete(c.Indexes, ObjectNameFromPath(ddl.Name).String())
		return nil
	case *ast.CreateVectorIndex, *ast.DropVectorIndex:
		// Vector indexes do not affect logical query result row types. Regular
		// index metadata is retained for query code generation.
		return nil
	case *ast.CreateSearchIndex, *ast.AlterSearchIndex, *ast.DropSearchIndex:
		// Search indexes accelerate full-text search execution and do not
		// affect logical query result row types.
		return nil
	case *ast.CreateSchema, *ast.DropSchema:
		// Schemas only scope object names; individual objects carry their full
		// paths in this catalog.
		return nil
	case *ast.CreateChangeStream, *ast.AlterChangeStream, *ast.DropChangeStream:
		// Change streams are not visible to ordinary queries.
		return nil
	case *ast.AlterDatabase:
		// Database options do not affect query row types.
		return nil
	case *ast.CreateRole, *ast.DropRole, *ast.Grant, *ast.Revoke:
		// IAM objects and permissions are out of scope for schema analysis.
		return nil
	case *ast.RenameTable:
		return c.applyRenameTable(ddl)
	default:
		return fmt.Errorf("unsupported DDL %T", ddl)
	}
}

func (c *Catalog) applyCreateIndex(ddl *ast.CreateIndex, expressions bool) error {
	name := ObjectNameFromPath(ddl.Name)
	key := name.String()
	if _, ok := c.Indexes[key]; ok {
		if ddl.IfNotExists {
			return nil
		}
		return fmt.Errorf("index %s already exists", name)
	}
	index := &Index{
		Name:         name,
		TableName:    ObjectNameFromPath(ddl.TableName),
		Keys:         make([]*KeyPart, 0, len(ddl.Keys)),
		NullFiltered: ddl.NullFiltered, Unique: ddl.Unique,
	}
	if ddl.InterleaveIn != nil {
		index.InterleaveIn = ddl.InterleaveIn.TableName.Name
		if err := checkParentSchema(index.TableName, index.InterleaveIn); err != nil {
			return err
		}
	}
	if ddl.Where != nil {
		index.PredicateSQL = ddl.Where.Expr.SQL()
	}
	for _, key := range ddl.Keys {
		if key.Expr != nil && expressions {
			index.Keys = append(index.Keys, &KeyPart{Expression: key.Expr.SQL(), Desc: strings.EqualFold(string(key.Dir), "DESC")})
			continue
		}
		if key.Expr != nil {
			return fmt.Errorf("index %s: expression keys are unsupported: %s", name, key.Expr.SQL())
		}
		index.Keys = append(index.Keys, keyPartFromIndexKey(key))
	}
	if ddl.Storing != nil {
		index.StoredColumns = identNames(ddl.Storing.Columns)
	}
	c.Indexes[key] = index
	return nil
}

func (c *Catalog) applyAlterIndex(ddl *ast.AlterIndex) error {
	name := ObjectNameFromPath(ddl.Name)
	index, ok := c.Indexes[name.String()]
	if !ok {
		return fmt.Errorf("index %s does not exist", name)
	}
	switch alt := ddl.IndexAlteration.(type) {
	case *ast.AddStoredColumn:
		if !containsName(index.StoredColumns, alt.Name.Name) {
			index.StoredColumns = append(index.StoredColumns, alt.Name.Name)
		}
		return nil
	case *ast.DropStoredColumn:
		index.StoredColumns = filterNames(index.StoredColumns, alt.Name.Name)
		return nil
	default:
		return fmt.Errorf("unsupported ALTER INDEX %s alteration %T", name, alt)
	}
}

func (c *Catalog) applyCreateModel(ddl *ast.CreateModel) error {
	name := ddl.Name.Name
	if _, ok := c.Models[name]; ok {
		if ddl.IfNotExists {
			return nil
		}
		if !ddl.OrReplace {
			return fmt.Errorf("model %s already exists", name)
		}
	}
	model := &Model{Name: name}
	if ddl.InputOutput != nil {
		inputs, err := modelColumnsFromDDL(ddl.InputOutput.InputColumns)
		if err != nil {
			return err
		}
		outputs, err := modelColumnsFromDDL(ddl.InputOutput.OutputColumns)
		if err != nil {
			return err
		}
		model.Inputs = inputs
		model.Outputs = outputs
	}
	c.Models[name] = model
	return nil
}

func (c *Catalog) applyCreateFunction(ddl *ast.CreateFunction) error {
	name := ObjectNameFromPath(ddl.Name)
	key := name.String()
	if _, ok := c.Functions[key]; ok && !ddl.OrReplace {
		return fmt.Errorf("function %s already exists", name)
	}
	remote := strings.EqualFold(ddl.Language, "REMOTE")
	if !remote && ddl.Language != "" {
		return fmt.Errorf("function %s uses unsupported language %q; only SQL functions and Spanner remote functions are supported", name, ddl.Language)
	}
	function := &Function{Name: name}
	if remote {
		if ddl.ReturnType == nil {
			return fmt.Errorf("function %s has no return type", name)
		}
	} else {
		if ddl.Definition == nil {
			return fmt.Errorf("function %s has no AS (expression) body", name)
		}
		// Spanner requires a SQL function to live in a named schema; only
		// the Emulator accepts one in the default schema.
		if len(name.Parts) < 2 {
			return fmt.Errorf("SQL function %s must be created in a named schema, for example app.%s", name, name)
		}
		if ddl.SqlSecurity != "" && ddl.SqlSecurity != ast.SecurityTypeInvoker {
			return fmt.Errorf("function %s uses SQL SECURITY %s; SQL functions support only SQL SECURITY INVOKER", name, ddl.SqlSecurity)
		}
		if ddl.Determinism != "" || ddl.Options != nil {
			return fmt.Errorf("function %s: determinism and OPTIONS are supported only for remote functions", name)
		}
		function.Definition = ddl.Definition.SQL()
	}
	if ddl.ReturnType != nil {
		if err := checkFunctionSignatureType(ddl.ReturnType); err != nil {
			return fmt.Errorf("function %s return type %s: %w", name, ddl.ReturnType.SQL(), err)
		}
		returnType, err := schemaTypeToTypeSpec(ddl.ReturnType)
		if err != nil {
			return fmt.Errorf("function %s return type: %w", name, err)
		}
		function.ReturnType = returnType
	}
	for _, parameter := range ddl.Params {
		if err := checkFunctionSignatureType(parameter.Type); err != nil {
			return fmt.Errorf("function %s parameter %s type %s: %w", name, parameter.Name.Name, parameter.Type.SQL(), err)
		}
		typ, err := schemaTypeToTypeSpec(parameter.Type)
		if err != nil {
			return fmt.Errorf("function %s parameter %s: %w", name, parameter.Name.Name, err)
		}
		out := &FunctionParameter{Name: parameter.Name.Name, Type: typ}
		if parameter.DefaultExpr != nil {
			if remote {
				return fmt.Errorf("function %s parameter %s has an unsupported default expression", name, parameter.Name.Name)
			}
			out.Default = parameter.DefaultExpr.SQL()
		}
		function.Parameters = append(function.Parameters, out)
	}
	c.Functions[key] = function
	return nil
}

// checkFunctionSignatureType rejects a type parameter in a function parameter
// or RETURNS type: a sized STRING or BYTES, or an ARRAY named argument such as
// vector_length. Spanner function signatures accept only unparameterized
// types, while table columns may carry these parameters, so the same spelling
// is valid in one place and invalid in the other. The check runs on the parsed
// type, before conversion, so the error quotes the parameter as written and
// fires before the function is registered or its return type is inferred.
func checkFunctionSignatureType(t ast.SchemaType) error {
	switch t := parameterizedSchemaType(t).(type) {
	case *ast.SizedSchemaType:
		return fmt.Errorf("%s is not allowed in a function signature; use %s", t.SQL(), t.Name)
	case *ast.ArraySchemaType:
		return fmt.Errorf("%s is not allowed in a function signature; use ARRAY<%s>", t.SQL(), t.Item.SQL())
	}
	return nil
}

// parameterizedSchemaType returns the first type in t that carries a type
// parameter: a sized STRING or BYTES, or an ARRAY with named arguments.
// memefish admits a size directly and as an ARRAY element. STRUCT fields are
// ast.Type values, which have neither form, so the parser already rejects
// STRUCT<a STRING(16)> and no STRUCT case is needed here.
func parameterizedSchemaType(t ast.SchemaType) ast.SchemaType {
	switch t := t.(type) {
	case *ast.SizedSchemaType:
		return t
	case *ast.ArraySchemaType:
		if len(t.NamedArgs) > 0 {
			return t
		}
		return parameterizedSchemaType(t.Item)
	default:
		return nil
	}
}

func modelColumnsFromDDL(columns []*ast.CreateModelColumn) ([]*ModelColumn, error) {
	out := make([]*ModelColumn, 0, len(columns))
	for _, column := range columns {
		spec, err := schemaTypeToTypeSpec(column.DataType)
		if err != nil {
			return nil, fmt.Errorf("model column %s: %w", column.Name.Name, err)
		}
		out = append(out, &ModelColumn{Name: column.Name.Name, Type: spec})
	}
	return out, nil
}

func (c *Catalog) applyCreateSequence(ddl *ast.CreateSequence) error {
	name := ObjectNameFromPath(ddl.Name)
	key := name.String()
	if _, ok := c.Sequences[key]; ok {
		if ddl.IfNotExists {
			return nil
		}
		return fmt.Errorf("sequence %s already exists", name)
	}
	c.Sequences[key] = &Sequence{Name: name}
	return nil
}

func (c *Catalog) applyCreateProtoBundle(ddl *ast.CreateProtoBundle) error {
	clear(c.ProtoTypes)
	c.addProtoBundleTypes(ddl.Types)
	return nil
}

func (c *Catalog) applyAlterProtoBundle(ddl *ast.AlterProtoBundle) error {
	if ddl.Insert != nil {
		c.addProtoBundleTypes(ddl.Insert.Types)
	}
	if ddl.Update != nil {
		c.addProtoBundleTypes(ddl.Update.Types)
	}
	if ddl.Delete != nil {
		for _, name := range protoBundleTypeNames(ddl.Delete.Types) {
			delete(c.ProtoTypes, name)
		}
	}
	return nil
}

func (c *Catalog) addProtoBundleTypes(types *ast.ProtoBundleTypes) {
	for _, name := range protoBundleTypeNames(types) {
		c.ProtoTypes[name] = true
	}
}

func protoBundleTypeNames(types *ast.ProtoBundleTypes) []string {
	if types == nil {
		return nil
	}
	names := make([]string, 0, len(types.Types))
	for _, typ := range types.Types {
		names = append(names, NormalizeProtoTypeName(identPathString(typ.Path)))
	}
	return names
}

func (c *Catalog) applyCreateView(ddl *ast.CreateView, name ObjectName) error {
	key := name.String()
	if _, ok := c.Tables[key]; ok {
		return fmt.Errorf("view %s conflicts with an existing table", name)
	}
	if _, ok := c.Views[key]; ok && !ddl.OrReplace {
		return fmt.Errorf("view %s already exists", name)
	}
	if _, ok := c.Views[key]; !ok {
		c.ViewOrder = append(c.ViewOrder, key)
	}
	c.Views[key] = &View{Name: name, Query: ddl.Query.SQL()}
	return nil
}

func (c *Catalog) dropView(name string) {
	delete(c.Views, name)
	for i, viewName := range c.ViewOrder {
		if viewName == name {
			c.ViewOrder = append(c.ViewOrder[:i], c.ViewOrder[i+1:]...)
			return
		}
	}
}

func (c *Catalog) applyCreateTable(ddl *ast.CreateTable) error {
	name := ObjectNameFromPath(ddl.Name)
	if _, ok := c.Tables[name.String()]; ok && !ddl.IfNotExists {
		return fmt.Errorf("table %s already exists", name)
	}
	if _, ok := c.Tables[name.String()]; ok && ddl.IfNotExists {
		return nil
	}
	table := &Table{Name: name}
	for _, syn := range ddl.Synonyms {
		table.Synonyms = append(table.Synonyms, syn.Name.Name)
	}
	for _, def := range ddl.Columns {
		col, err := columnFromDef(def)
		if err != nil {
			return fmt.Errorf("table %s column %s: %w", name, def.Name.Name, err)
		}
		table.Columns = append(table.Columns, col)
	}
	if err := table.bindPrimaryKey(ddl); err != nil {
		return fmt.Errorf("table %s: %w", name, err)
	}
	for _, tc := range ddl.TableConstraints {
		if fk, ok := tc.Constraint.(*ast.ForeignKey); ok {
			if err := table.addForeignKey(tc, fk); err != nil {
				return err
			}
		}
	}
	if cluster := ddl.Cluster; cluster != nil {
		parent := ObjectNameFromPath(cluster.TableName).String()
		if err := checkParentSchema(name, parent); err != nil {
			return err
		}
		table.Interleave = &schema.Interleave{
			Parent: parent, Enforced: cluster.Enforced, DeleteAction: string(cluster.OnDelete),
		}
	}
	if policy := ddl.RowDeletionPolicy; policy != nil {
		if err := table.setRowDeletionPolicy(policy.RowDeletionPolicy, false); err != nil {
			return err
		}
	}
	c.Tables[name.String()] = table
	return nil
}

// bindPrimaryKey distinguishes an omitted key (generated rowid) from an
// explicit zero-column key. A table can declare its key in only one place.
func (table *Table) bindPrimaryKey(ddl *ast.CreateTable) error {
	keys := ddl.PrimaryKeys
	declared := keys != nil
	for _, tc := range ddl.TableConstraints {
		if pk, ok := tc.Constraint.(*ast.TablePrimaryKey); ok {
			if declared {
				return fmt.Errorf("multiple PRIMARY KEY declarations")
			}
			keys, declared = pk.Columns, true
		}
	}
	for _, col := range table.Columns {
		if col.PrimaryKey {
			if declared {
				return fmt.Errorf("multiple PRIMARY KEY declarations")
			}
			if _, err := table.keyColumn(col.Name); err != nil {
				return err
			}
			table.PrimaryKey = []*KeyPart{{Name: col.Name}}
			declared = true
		}
	}
	for _, key := range keys {
		if key.Name == nil {
			return fmt.Errorf("PRIMARY KEY requires column names")
		}
		name := key.Name.Name
		col, err := table.keyColumn(name)
		if err != nil {
			return err
		}
		if col.PrimaryKey {
			return fmt.Errorf("PRIMARY KEY repeats column %s", name)
		}
		col.PrimaryKey = true
		table.PrimaryKey = append(table.PrimaryKey, keyPartFromIndexKey(key))
	}
	if !declared {
		if existing, _ := table.Column("rowid"); existing != nil {
			return fmt.Errorf("defines rowid without a primary key; Spanner reserves rowid for the generated hidden primary key")
		}
		table.Columns = append(table.Columns, &Column{
			Name:         "rowid",
			Type:         &TypeSpec{Code: spannerpb.TypeCode_INT64},
			NotNull:      true,
			Hidden:       true,
			PrimaryKey:   true,
			GeneratedSQL: "GENERATED BY DEFAULT AS IDENTITY (BIT_REVERSED_POSITIVE)",
		})
		table.PrimaryKey = append(table.PrimaryKey, &KeyPart{Name: "rowid"})
	}
	return nil
}

// Key references in Spanner DDL must preserve the declared spelling. Check
// ambiguity only for key columns. External dataset registration has its own
// diagnostics for duplicate names in the rest of the projection.
func (table *Table) keyColumn(name string) (*Column, error) {
	var found *Column
	for _, col := range table.Columns {
		if !strings.EqualFold(col.Name, name) {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("ambiguous PRIMARY KEY column %s", name)
		}
		found = col
	}
	if found == nil || found.Name != name {
		return nil, fmt.Errorf("PRIMARY KEY references unknown column %s", name)
	}
	return found, nil
}

func (c *Catalog) applyAlterTable(ddl *ast.AlterTable) error {
	name := ObjectNameFromPath(ddl.Name)
	table, ok := c.Tables[name.String()]
	if !ok {
		return fmt.Errorf("table %s does not exist", name)
	}
	switch alt := ddl.TableAlteration.(type) {
	case *ast.AddRowDeletionPolicy:
		return table.setRowDeletionPolicy(alt.RowDeletionPolicy, false)
	case *ast.ReplaceRowDeletionPolicy:
		return table.setRowDeletionPolicy(alt.RowDeletionPolicy, true)
	case *ast.DropRowDeletionPolicy:
		if table.RowDeletionPolicy == nil {
			return fmt.Errorf("table %s has no row deletion policy to drop", name)
		}
		table.RowDeletionPolicy = nil
		return nil
	case *ast.SetInterleaveIn:
		return table.setInterleave(alt)
	case *ast.SetOnDelete:
		if table.Interleave == nil || !table.Interleave.Enforced {
			return fmt.Errorf("table %s: SET ON DELETE requires INTERLEAVE IN PARENT", name)
		}
		table.Interleave.DeleteAction = string(alt.OnDelete)
		return nil
	case *ast.AddTableConstraint:
		if fk, ok := alt.TableConstraint.Constraint.(*ast.ForeignKey); ok {
			return table.addForeignKey(alt.TableConstraint, fk)
		}
		return fmt.Errorf("unsupported ALTER TABLE %s constraint %T", name, alt.TableConstraint.Constraint)
	case *ast.DropConstraint:
		return table.dropForeignKey(alt.Name.Name)
	case *ast.AddColumn:
		if alt.Column.PrimaryKey {
			return fmt.Errorf("table %s: ADD COLUMN cannot declare a PRIMARY KEY", name)
		}
		if existing, _ := table.Column(alt.Column.Name.Name); existing != nil {
			if alt.IfNotExists {
				return nil
			}
			return fmt.Errorf("column %s.%s already exists", name, alt.Column.Name.Name)
		}
		col, err := columnFromDef(alt.Column)
		if err != nil {
			return fmt.Errorf("table %s column %s: %w", name, alt.Column.Name.Name, err)
		}
		table.Columns = append(table.Columns, col)
		return nil
	case *ast.DropColumn:
		col, idx := table.Column(alt.Name.Name)
		if col == nil || col.Name != alt.Name.Name {
			return fmt.Errorf("column %s.%s does not exist", name, alt.Name.Name)
		}
		if col.PrimaryKey {
			return fmt.Errorf("cannot drop PRIMARY KEY column %s.%s", name, col.Name)
		}
		if policy := table.RowDeletionPolicy; policy != nil && strings.EqualFold(col.Name, policy.Column) {
			return fmt.Errorf("cannot drop row deletion policy column %s.%s", name, col.Name)
		}
		table.Columns = append(table.Columns[:idx], table.Columns[idx+1:]...)
		return nil
	case *ast.AlterColumn:
		col, _ := table.Column(alt.Name.Name)
		if col == nil {
			return fmt.Errorf("column %s.%s does not exist", name, alt.Name.Name)
		}
		if policy := table.RowDeletionPolicy; policy != nil && col.Name == policy.Column {
			// Apply the alteration to a copy so a rejected type change
			// also leaves a directly edited Catalog intact.
			next := *col
			if err := applyColumnAlteration(&next, alt.Alteration); err != nil {
				return err
			}
			if next.Type.Code != spannerpb.TypeCode_TIMESTAMP {
				return fmt.Errorf("table %s: row deletion policy requires %s to remain TIMESTAMP", name, col.Name)
			}
			*col = next
			return nil
		}
		return applyColumnAlteration(col, alt.Alteration)
	case *ast.AddSynonym:
		return table.addSynonym(alt.Name.Name)
	case *ast.DropSynonym:
		return table.dropSynonym(alt.Name.Name)
	case *ast.RenameTo:
		return c.renameTable(name.String(), renamedObjectName(name, alt.Name.Name), alt.AddSynonym)
	default:
		return fmt.Errorf("unsupported ALTER TABLE %s alteration %T", name, alt)
	}
}

func (c *Catalog) applyRenameTable(ddl *ast.RenameTable) error {
	for _, rename := range ddl.Tos {
		if err := c.renameTable(rename.Old.Name, ObjectName{Parts: []string{rename.New.Name}}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (c *Catalog) renameTable(oldKey string, newName ObjectName, addSynonym *ast.AddSynonym) error {
	table, ok := c.Tables[oldKey]
	if !ok {
		return fmt.Errorf("table %s does not exist", oldKey)
	}
	oldName := table.Name
	newKey := newName.String()
	if oldKey != newKey {
		if _, exists := c.Tables[newKey]; exists {
			return fmt.Errorf("table %s already exists", newName)
		}
		delete(c.Tables, oldKey)
		table.Name = newName
		c.Tables[newKey] = table
		for _, t := range c.Tables {
			if t.Interleave != nil && strings.EqualFold(t.Interleave.Parent, oldKey) {
				t.Interleave.Parent = newKey
			}
			for i, fk := range t.ForeignKeys {
				if strings.EqualFold(fk.Referenced, oldKey) {
					t.ForeignKeys[i].Referenced = newKey
				}
			}
		}
		for _, index := range c.Indexes {
			if strings.EqualFold(index.InterleaveIn, oldKey) {
				index.InterleaveIn = newKey
			}
			if strings.EqualFold(index.TableName.String(), oldName.String()) {
				index.TableName = newName
			}
		}
	}
	if addSynonym != nil {
		table.Synonyms = []string{addSynonym.Name.Name}
	}
	return nil
}

func (t *Table) addSynonym(name string) error {
	for _, syn := range t.Synonyms {
		if strings.EqualFold(syn, name) {
			return nil
		}
	}
	if len(t.Synonyms) > 0 {
		return fmt.Errorf("table %s already has synonym %s", t.Name, t.Synonyms[0])
	}
	t.Synonyms = append(t.Synonyms, name)
	return nil
}

func (t *Table) dropSynonym(name string) error {
	for i, syn := range t.Synonyms {
		if strings.EqualFold(syn, name) {
			t.Synonyms = append(t.Synonyms[:i], t.Synonyms[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("table %s synonym %s does not exist", t.Name, name)
}

func renamedObjectName(old ObjectName, newLeaf string) ObjectName {
	if len(old.Parts) == 0 {
		return ObjectName{Parts: []string{newLeaf}}
	}
	parts := append([]string(nil), old.Parts...)
	parts[len(parts)-1] = newLeaf
	return ObjectName{Parts: parts}
}

func columnFromDef(def *ast.ColumnDef) (*Column, error) {
	spec, err := schemaTypeToTypeSpec(def.Type)
	if err != nil {
		return nil, err
	}
	col := &Column{
		Name:       def.Name.Name,
		Type:       spec,
		NotNull:    def.NotNull,
		Hidden:     !def.Hidden.Invalid(),
		PrimaryKey: def.PrimaryKey,
	}
	switch sem := def.DefaultSemantics.(type) {
	case nil:
	case *ast.ColumnDefaultExpr:
		col.DefaultSQL = sem.Expr.SQL()
		if sem.OnUpdate != nil {
			col.OnUpdateSQL = sem.OnUpdate.Expr.SQL()
		}
	case *ast.GeneratedColumnExpr:
		col.GeneratedSQL = sem.Expr.SQL()
	case *ast.IdentityColumn:
		col.GeneratedSQL = sem.SQL()
	default:
		return nil, fmt.Errorf("unsupported column default semantics %T", sem)
	}
	applyColumnOptions(col, def.Options)
	return col, nil
}

func applyColumnAlteration(col *Column, alt ast.ColumnAlteration) error {
	switch alt := alt.(type) {
	case *ast.AlterColumnType:
		spec, err := schemaTypeToTypeSpec(alt.Type)
		if err != nil {
			return err
		}
		col.Type = spec
		col.NotNull = alt.NotNull
		if alt.DefaultExpr != nil {
			col.DefaultSQL = alt.DefaultExpr.Expr.SQL()
			if alt.DefaultExpr.OnUpdate != nil {
				col.OnUpdateSQL = alt.DefaultExpr.OnUpdate.Expr.SQL()
			}
		}
		return nil
	case *ast.AlterColumnSetDefault:
		col.DefaultSQL = alt.DefaultExpr.Expr.SQL()
		if alt.DefaultExpr.OnUpdate != nil {
			col.OnUpdateSQL = alt.DefaultExpr.OnUpdate.Expr.SQL()
		}
		return nil
	case *ast.AlterColumnDropDefault:
		col.DefaultSQL = ""
		return nil
	case *ast.AlterColumnSetOnUpdate:
		col.OnUpdateSQL = alt.OnUpdate.Expr.SQL()
		return nil
	case *ast.AlterColumnDropOnUpdate:
		col.OnUpdateSQL = ""
		return nil
	case *ast.AlterColumnSetOptions:
		applyColumnOptions(col, alt.Options)
		return nil
	default:
		return fmt.Errorf("unsupported ALTER COLUMN alteration %T", alt)
	}
}

func applyColumnOptions(col *Column, options *ast.Options) {
	if options == nil {
		return
	}
	for _, opt := range options.Records {
		if strings.EqualFold(opt.Name.Name, "allow_commit_timestamp") {
			col.AllowCommitTimestamp = strings.EqualFold(opt.Value.SQL(), "TRUE")
		}
	}
}

func schemaTypeToTypeSpec(t ast.SchemaType) (*TypeSpec, error) {
	switch t := t.(type) {
	case *ast.ScalarSchemaType:
		return scalarTypeToTypeSpec(t.Name, nil, false)
	case *ast.SizedSchemaType:
		var length *int64
		if !t.Max {
			v, err := intValue(t.Size)
			if err != nil {
				return nil, err
			}
			length = &v
		}
		return scalarTypeToTypeSpec(t.Name, length, t.Max)
	case *ast.ArraySchemaType:
		elem, err := schemaTypeToTypeSpec(t.Item)
		if err != nil {
			return nil, err
		}
		return &TypeSpec{Code: spannerpb.TypeCode_ARRAY, ArrayElement: elem}, nil
	case *ast.StructType:
		fields := make([]StructField, 0, len(t.Fields))
		for _, field := range t.Fields {
			spec, err := astTypeToTypeSpec(field.Type)
			if err != nil {
				return nil, err
			}
			name := ""
			if field.Ident != nil {
				name = field.Ident.Name
			}
			fields = append(fields, StructField{Name: name, Type: spec})
		}
		return &TypeSpec{Code: spannerpb.TypeCode_STRUCT, StructFields: fields}, nil
	case *ast.NamedType:
		return namedTypeToTypeSpec(t.Path), nil
	default:
		return nil, fmt.Errorf("unsupported schema type %T", t)
	}
}

func astTypeToTypeSpec(t any) (*TypeSpec, error) {
	switch t := t.(type) {
	case ast.SchemaType:
		return schemaTypeToTypeSpec(t)
	case ast.Type:
		return typeToTypeSpec(t)
	default:
		return nil, fmt.Errorf("unsupported schema type %T", t)
	}
}

func scalarTypeToTypeSpec(name ast.ScalarTypeName, length *int64, max bool) (*TypeSpec, error) {
	if name == ast.TokenListTypeName {
		return &TypeSpec{Tokenlist: true}, nil
	}
	code, err := scalarTypeCode(name)
	if err != nil {
		return nil, err
	}
	return &TypeSpec{Code: code, Length: length, Max: max}, nil
}

func scalarTypeCode(name ast.ScalarTypeName) (spannerpb.TypeCode, error) {
	switch name {
	case ast.BoolTypeName:
		return spannerpb.TypeCode_BOOL, nil
	case ast.Int64TypeName:
		return spannerpb.TypeCode_INT64, nil
	case ast.Float32TypeName:
		return spannerpb.TypeCode_FLOAT32, nil
	case ast.Float64TypeName:
		return spannerpb.TypeCode_FLOAT64, nil
	case ast.StringTypeName:
		return spannerpb.TypeCode_STRING, nil
	case ast.BytesTypeName:
		return spannerpb.TypeCode_BYTES, nil
	case ast.DateTypeName:
		return spannerpb.TypeCode_DATE, nil
	case ast.TimestampTypeName:
		return spannerpb.TypeCode_TIMESTAMP, nil
	case ast.NumericTypeName:
		return spannerpb.TypeCode_NUMERIC, nil
	case ast.JSONTypeName:
		return spannerpb.TypeCode_JSON, nil
	case ast.IntervalTypeName:
		return spannerpb.TypeCode_INTERVAL, nil
	default:
		return spannerpb.TypeCode_TYPE_CODE_UNSPECIFIED, fmt.Errorf("unsupported scalar type %s", name)
	}
}

func intValue(v ast.IntValue) (int64, error) {
	switch v := v.(type) {
	case *ast.IntLiteral:
		return strconv.ParseInt(v.Value, v.Base, 64)
	default:
		return 0, fmt.Errorf("unsupported size expression %T", v)
	}
}

func filterNames(names []string, name string) []string {
	out := names[:0]
	for _, value := range names {
		if !strings.EqualFold(value, name) {
			out = append(out, value)
		}
	}
	return out
}

func containsName(names []string, name string) bool {
	for _, value := range names {
		if strings.EqualFold(value, name) {
			return true
		}
	}
	return false
}

func identNames(idents []*ast.Ident) []string {
	names := make([]string, 0, len(idents))
	for _, ident := range idents {
		names = append(names, ident.Name)
	}
	return names
}

func keyPartFromIndexKey(key *ast.IndexKey) *KeyPart {
	return &KeyPart{
		Name: key.Name.Name,
		Desc: strings.EqualFold(string(key.Dir), "DESC"),
	}
}

func ObjectNameFromPath(path *ast.Path) ObjectName {
	parts := make([]string, 0, len(path.Idents))
	for _, ident := range path.Idents {
		parts = append(parts, ident.Name)
	}
	return ObjectName{Parts: parts}
}

func identPathString(path []*ast.Ident) string {
	parts := make([]string, 0, len(path))
	for _, ident := range path {
		parts = append(parts, ident.Name)
	}
	return strings.Join(parts, ".")
}

func namedTypeToTypeSpec(path []*ast.Ident) *TypeSpec {
	if len(path) == 1 && strings.EqualFold(path[0].Name, "UUID") {
		return &TypeSpec{Code: spannerpb.TypeCode_UUID}
	}
	return &TypeSpec{Code: spannerpb.TypeCode_PROTO, ProtoTypeFQN: NormalizeProtoTypeName(identPathString(path))}
}
