// Package gorow renders the Go declarations shared by row and workload generation.
package gorow

import (
	"bytes"
	"fmt"
	"go/format"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

type Target string

const (
	TargetBigQuery Target = "bigquery"
	TargetSpanner  Target = "spanner"
	TargetBoth     Target = "both"
)

type Options struct {
	PackageName string
	StructName  string
	Target      Target
}

// GenerateGoStructFromSpannerStructType emits a DTO for a Spanner row type.
// Spanner and shared targets preserve nullable ARRAY elements, independently of
// the array's nullability. A nil slice represents a NULL array; a non-nil empty
// slice represents an empty array. Shared scalar arrays use NullValueList[T],
// and nullable STRUCT elements use pointers.
func GenerateGoStructFromSpannerStructType(rowType *spannerpb.StructType, options Options) (string, error) {
	if rowType == nil {
		return "", fmt.Errorf("nil Spanner struct type")
	}
	fields := make([]Field, 0, len(rowType.Fields))
	for _, field := range rowType.Fields {
		fields = append(fields, FromSpanner(field.Name, field.Type))
	}
	return Generate(fields, NormalizeOptions(options, TargetSpanner))
}

type Field struct {
	// SpannerResult identifies fields that a shared DTO must be able to
	// decode from a Spanner row, including fields inside ARRAY<STRUCT>.
	SpannerResult bool
	Name          string
	Kind          string
	Repeated      bool
	Nullable      bool // Element nullability when Repeated is true; field nullability otherwise.
	Fields        []Field
}

type generatedStruct struct {
	Name   string
	Fields []generatedField
}

type Struct struct {
	Name                  string
	Fields                []Field
	ReservedReceiverNames map[string]bool
}

type Constant struct {
	Name  string
	Value string
}

type generatedField struct {
	Name       string
	Type       string
	Tags       map[string]string
	SourceName string
	LoadKind   string
	Repeated   bool
}

type goType struct {
	Expr    string
	Imports map[string]string
}

func NormalizeOptions(options Options, defaultTarget Target) Options {
	if options.PackageName == "" {
		options.PackageName = "main"
	}
	if options.StructName == "" {
		options.StructName = "QueryRow"
	}
	if options.Target == "" {
		options.Target = defaultTarget
	}
	return options
}

func FromSpanner(name string, typ *spannerpb.Type) Field {
	if typ == nil {
		return Field{Name: name, Kind: "UNKNOWN", Nullable: true}
	}
	field := Field{Name: name, Nullable: true, SpannerResult: true}
	switch typ.Code {
	case spannerpb.TypeCode_BOOL:
		field.Kind = "BOOL"
	case spannerpb.TypeCode_INT64:
		field.Kind = "INT64"
	case spannerpb.TypeCode_FLOAT32:
		field.Kind = "FLOAT32"
	case spannerpb.TypeCode_FLOAT64:
		field.Kind = "FLOAT64"
	case spannerpb.TypeCode_TIMESTAMP:
		field.Kind = "TIMESTAMP"
	case spannerpb.TypeCode_DATE:
		field.Kind = "DATE"
	case spannerpb.TypeCode_STRING:
		field.Kind = "STRING"
	case spannerpb.TypeCode_BYTES:
		field.Kind = "BYTES"
	case spannerpb.TypeCode_NUMERIC:
		field.Kind = "NUMERIC"
	case spannerpb.TypeCode_JSON:
		field.Kind = "JSON"
	case spannerpb.TypeCode_UUID:
		field.Kind = "UUID"
	case spannerpb.TypeCode_PROTO:
		field.Kind = "PROTO"
	case spannerpb.TypeCode_ENUM:
		field.Kind = "ENUM"
	case spannerpb.TypeCode_ARRAY:
		elem := FromSpanner(name, typ.ArrayElementType)
		elem.Repeated = true
		// Nullable stays the element nullability. Spanner array elements can
		// be NULL independently of the array value itself, which a nil slice
		// already represents.
		return elem
	case spannerpb.TypeCode_STRUCT:
		field.Kind = "STRUCT"
		for _, nested := range typ.GetStructType().GetFields() {
			field.Fields = append(field.Fields, FromSpanner(nested.Name, nested.Type))
		}
	default:
		field.Kind = typ.Code.String()
	}
	return field
}

func Generate(fields []Field, options Options) (string, error) {
	return GenerateFile([]Struct{{
		Name:   options.StructName,
		Fields: fields,
	}}, options, nil, nil, "")
}

func GenerateFile(structs []Struct, options Options, constants []Constant, extraImports []string, extraCode string) (string, error) {
	if err := ValidateOptions(options); err != nil {
		return "", err
	}
	gen := &goStructGenerator{
		target:      options.Target,
		imports:     map[string]string{},
		usedOrigins: map[string]string{},
	}
	roots := make([]generatedStruct, 0, len(structs))
	for _, st := range structs {
		name := st.Name
		if name == "" {
			name = options.StructName
		}
		exported := ExportedIdentifier(name, "QueryRow")
		gen.reservedReceiverNames = st.ReservedReceiverNames
		roots = append(roots, gen.buildStruct(exported, "generated struct "+exported, st.Fields))
	}
	if gen.err != nil {
		return "", gen.err
	}
	if gen.needsBigQueryLoad {
		gen.imports["cloud.google.com/go/bigquery"] = ""
		gen.imports["strings"] = ""
		gen.imports["fmt"] = ""
	}
	if gen.needsNullValue {
		// DecodeSpanner receives Spanner wire values, not the Go values
		// LoadBigQuery sees. The helper references these packages even when
		// the current struct uses only one of the nullable kinds.
		for _, path := range []string{
			"cloud.google.com/go/civil",
			"encoding/base64",
			"fmt",
			"math",
			"math/big",
			"strconv",
			"time",
		} {
			gen.imports[path] = ""
		}
	}
	if gen.needsNullValueList {
		gen.imports["fmt"] = ""
		gen.imports["google.golang.org/protobuf/types/known/structpb"] = ""
	}
	for _, path := range extraImports {
		gen.imports[path] = ""
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "package %s\n\n", PackageIdentifier(options.PackageName))
	if len(gen.imports) > 0 {
		paths := make([]string, 0, len(gen.imports))
		for path := range gen.imports {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		b.WriteString("import (\n")
		for _, path := range paths {
			fmt.Fprintf(&b, "\t%q\n", path)
		}
		b.WriteString(")\n\n")
	}
	if len(constants) > 0 {
		writeGoConstants(&b, constants)
		b.WriteByte('\n')
	}
	for i, root := range roots {
		if i > 0 {
			b.WriteByte('\n')
		}
		writeGeneratedStruct(&b, root)
	}
	for _, nested := range gen.structs {
		b.WriteByte('\n')
		writeGeneratedStruct(&b, nested)
	}
	if gen.needsBigQueryLoad {
		allStructs := append(roots, gen.structs...)
		for _, st := range allStructs {
			b.WriteByte('\n')
			writeBigQueryLoadMethod(&b, st)
		}
	}
	if gen.needsNullValue {
		b.WriteByte('\n')
		writeNullValueSupport(&b)
	}
	if gen.needsNullValueList {
		b.WriteByte('\n')
		writeNullValueListSupport(&b)
	}
	if gen.needsAssignValue && !gen.needsNullValue {
		b.WriteByte('\n')
		writeAssignBigQueryValueSupport(&b)
	}
	if gen.needsValueSlice {
		b.WriteByte('\n')
		writeBigQueryValueSliceSupport(&b)
	}
	if extraCode != "" {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n\n") {
			b.WriteByte('\n')
		}
		b.WriteString(extraCode)
		if !strings.HasSuffix(extraCode, "\n") {
			b.WriteByte('\n')
		}
	}
	formatted, err := format.Source(b.Bytes())
	if err != nil {
		return b.String(), fmt.Errorf("gofmt generated source: %w\n%s", err, b.String())
	}
	return string(formatted), nil
}

func writeGoConstants(b *bytes.Buffer, constants []Constant) {
	b.WriteString("const (\n")
	for i, constant := range constants {
		name := SQLConstantName(constant.Name, fmt.Sprintf("Query%dSQL", i+1))
		fmt.Fprintf(b, "\t%s = %s\n", name, strconv.Quote(constant.Value))
	}
	b.WriteString(")\n")
}

type goStructGenerator struct {
	target                Target
	imports               map[string]string
	structs               []generatedStruct
	usedOrigins           map[string]string
	err                   error
	needsBigQueryLoad     bool
	needsNullValue        bool
	needsNullValueList    bool
	needsAssignValue      bool
	needsValueSlice       bool
	reservedReceiverNames map[string]bool
}

func (g *goStructGenerator) buildStruct(name, origin string, fields []Field) generatedStruct {
	exported := ExportedIdentifier(name, "GeneratedStruct")
	if origin == "" {
		origin = "generated struct " + exported
	}
	st := generatedStruct{Name: g.uniqueTypeName(exported, origin)}
	// Reservations belong to this receiver only; nested structs reserve their
	// own generated Load method but do not inherit root write methods.
	usedFields := ReceiverFieldReservations(g.target, g.reservedReceiverNames)
	g.reservedReceiverNames = nil
	// Load and shared result merging both key fields by their lower-case
	// source name. Direct callers can bypass querygen's schema validation.
	sources := make(map[string]string)
	for i, field := range fields {
		if g.target == TargetBoth && field.Name != "" {
			key := strings.ToLower(field.Name)
			if previous, ok := sources[key]; ok && g.err == nil {
				g.err = fmt.Errorf("%s: ambiguous BigQuery fields %q and %q", origin, previous, field.Name)
			}
			sources[key] = field.Name
		}
		fieldName := ExportedIdentifier(field.Name, fmt.Sprintf("Field%d", i+1))
		nestedName := st.Name + fieldName
		nestedOrigin := origin + " nested struct " + ExportedIdentifier(nestedName, "GeneratedStruct")
		if field.Name != "" {
			nestedOrigin += " field " + field.Name
		}
		for _, out := range g.generatedFields(field, fieldName, nestedName, nestedOrigin) {
			out.Name = UniqueIdentifier(out.Name, usedFields)
			usedFields[out.Name] = true
			st.Fields = append(st.Fields, out)
		}
	}
	return st
}

// Use the same reservations for struct declarations and write-method field
// references so a DTO shared with query results gets identical Go names.
func ReceiverFieldReservations(target Target, methods map[string]bool) map[string]bool {
	used := map[string]bool{}
	if target == TargetBoth {
		used["Load"] = true
	}
	for name := range methods {
		used[name] = true
	}
	return used
}

func (g *goStructGenerator) generatedFields(field Field, fieldName, nestedName, nestedOrigin string) []generatedField {
	switch g.target {
	case TargetBigQuery:
		typ := g.typeForClient(field, "bigquery", nestedName, nestedOrigin)
		return []generatedField{{Name: fieldName, Type: typ.Expr, Tags: map[string]string{"bigquery": field.Name}, SourceName: field.Name}}
	case TargetSpanner:
		typ := g.typeForClient(field, "spanner", nestedName, nestedOrigin)
		return []generatedField{{Name: fieldName, Type: typ.Expr, Tags: map[string]string{"spanner": field.Name}, SourceName: field.Name}}
	default:
		g.needsBigQueryLoad = true
		typ := g.typeForClient(field, "both", nestedName, nestedOrigin)
		loadKind := "value"
		if field.Repeated && IsStruct(field) {
			loadKind = "struct_slice"
		} else if field.Repeated && strings.HasPrefix(typ.Expr, "NullValueList[") {
			loadKind = "nullable_slice"
		} else if field.Repeated {
			loadKind = "slice"
		} else if strings.HasPrefix(typ.Expr, "NullValue[") {
			loadKind = "nullable"
		} else if IsStruct(field) {
			loadKind = "struct"
		}
		if loadKind == "value" || loadKind == "slice" {
			g.needsAssignValue = true
		}
		if loadKind == "slice" {
			g.needsValueSlice = true
		}
		return []generatedField{{Name: fieldName, Type: typ.Expr, Tags: map[string]string{"bigquery": field.Name, "spanner": field.Name}, SourceName: field.Name, LoadKind: loadKind, Repeated: field.Repeated}}
	}
}

func IsStruct(field Field) bool {
	if field.Kind == "STRUCT" {
		return true
	}
	if field.Repeated {
		elem := field
		elem.Repeated = false
		return elem.Kind == "STRUCT"
	}
	return false
}

func (g *goStructGenerator) typeForClient(field Field, client, nestedName, origin string) goType {
	if field.Repeated {
		elem := field
		elem.Repeated = false
		// BigQuery ARRAY elements cannot be NULL. Spanner elements can, so
		// keep the element flag for Spanner and the shared DTO.
		if client == "bigquery" {
			elem.Nullable = false
		}
		typ := g.typeForClient(elem, client, nestedName, origin)
		if client == "both" && strings.HasPrefix(typ.Expr, "NullValue[") {
			// The Spanner client rejects []NullValue[T] as an ARRAY destination.
			// A named slice implements Decoder, so the client calls DecodeSpanner.
			g.needsNullValueList = true
			return goType{Expr: "NullValueList[" + strings.TrimSuffix(strings.TrimPrefix(typ.Expr, "NullValue["), "]") + "]"}
		}
		return goType{Expr: "[]" + typ.Expr}
	}
	if field.Kind == "STRUCT" {
		st := g.buildStruct(nestedName, origin, field.Fields)
		g.structs = append(g.structs, st)
		if field.Nullable {
			return goType{Expr: "*" + st.Name}
		}
		return goType{Expr: st.Name}
	}
	if client == "both" {
		return g.commonType(field)
	}
	if client == "bigquery" {
		return g.bigQueryType(field)
	}
	return g.spannerType(field)
}

func (g *goStructGenerator) commonType(field Field) goType {
	if field.SpannerResult {
		switch field.Kind {
		case "PROTO", "ENUM", "INTERVAL", "UUID":
			return g.spannerType(field)
		case "JSON":
			// A bare *any cannot decode Spanner JSON. The shared loader
			// accepts JSON text from either client, even for required fields.
			return g.nullValue("any")
		}
	}
	switch field.Kind {
	case "BOOL", "BOOLEAN":
		if !field.Nullable {
			return goType{Expr: "bool"}
		}
		return g.nullValue("bool")
	case "INT64", "INTEGER":
		if !field.Nullable {
			return goType{Expr: "int64"}
		}
		return g.nullValue("int64")
	case "FLOAT32":
		if !field.Nullable {
			return goType{Expr: "float32"}
		}
		return g.nullValue("float32")
	case "FLOAT64", "FLOAT", "DOUBLE":
		if !field.Nullable {
			return goType{Expr: "float64"}
		}
		return g.nullValue("float64")
	case "STRING", "GEOGRAPHY":
		if !field.Nullable {
			return goType{Expr: "string"}
		}
		return g.nullValue("string")
	case "BYTES":
		if !field.Nullable {
			return goType{Expr: "[]byte"}
		}
		return g.nullValue("[]byte")
	case "TIMESTAMP":
		g.imports["time"] = ""
		if !field.Nullable {
			return goType{Expr: "time.Time"}
		}
		return g.nullValue("time.Time")
	case "DATE":
		g.imports["cloud.google.com/go/civil"] = ""
		if !field.Nullable {
			return goType{Expr: "civil.Date"}
		}
		return g.nullValue("civil.Date")
	case "TIME":
		g.imports["cloud.google.com/go/civil"] = ""
		if !field.Nullable {
			return goType{Expr: "civil.Time"}
		}
		return g.nullValue("civil.Time")
	case "DATETIME":
		g.imports["cloud.google.com/go/civil"] = ""
		if !field.Nullable {
			return goType{Expr: "civil.DateTime"}
		}
		return g.nullValue("civil.DateTime")
	case "NUMERIC", "BIGNUMERIC":
		g.imports["math/big"] = ""
		if !field.Nullable {
			return goType{Expr: "*big.Rat"}
		}
		return g.nullValue("*big.Rat")
	case "JSON":
		if !field.Nullable {
			return goType{Expr: "any"}
		}
		return g.nullValue("any")
	default:
		if !field.Nullable {
			return goType{Expr: "any"}
		}
		return g.nullValue("any")
	}
}

func (g *goStructGenerator) nullValue(expr string) goType {
	g.needsNullValue = true
	return goType{Expr: "NullValue[" + expr + "]"}
}

func (g *goStructGenerator) bigQueryType(field Field) goType {
	switch field.Kind {
	case "BOOL", "BOOLEAN":
		if field.Nullable {
			return g.imported("cloud.google.com/go/bigquery", "bigquery.NullBool")
		}
		return goType{Expr: "bool"}
	case "INT64", "INTEGER":
		if field.Nullable {
			return g.imported("cloud.google.com/go/bigquery", "bigquery.NullInt64")
		}
		return goType{Expr: "int64"}
	case "FLOAT32", "FLOAT64", "FLOAT", "DOUBLE":
		if field.Nullable {
			return g.imported("cloud.google.com/go/bigquery", "bigquery.NullFloat64")
		}
		return goType{Expr: "float64"}
	case "STRING":
		if field.Nullable {
			return g.imported("cloud.google.com/go/bigquery", "bigquery.NullString")
		}
		return goType{Expr: "string"}
	case "BYTES":
		return goType{Expr: "[]byte"}
	case "TIMESTAMP":
		if field.Nullable {
			return g.imported("cloud.google.com/go/bigquery", "bigquery.NullTimestamp")
		}
		return g.imported("time", "time.Time")
	case "DATE":
		if field.Nullable {
			return g.imported("cloud.google.com/go/bigquery", "bigquery.NullDate")
		}
		return g.imported("cloud.google.com/go/civil", "civil.Date")
	case "TIME":
		if field.Nullable {
			return g.imported("cloud.google.com/go/bigquery", "bigquery.NullTime")
		}
		return g.imported("cloud.google.com/go/civil", "civil.Time")
	case "DATETIME":
		if field.Nullable {
			return g.imported("cloud.google.com/go/bigquery", "bigquery.NullDateTime")
		}
		return g.imported("cloud.google.com/go/civil", "civil.DateTime")
	case "NUMERIC", "BIGNUMERIC":
		return g.imported("math/big", "*big.Rat")
	case "JSON":
		if field.Nullable {
			return g.imported("cloud.google.com/go/bigquery", "bigquery.NullJSON")
		}
		return goType{Expr: "string"}
	case "GEOGRAPHY":
		if field.Nullable {
			return g.imported("cloud.google.com/go/bigquery", "bigquery.NullGeography")
		}
		return goType{Expr: "string"}
	case "RANGE":
		return g.imported("cloud.google.com/go/bigquery", "bigquery.RangeValue")
	default:
		return goType{Expr: "any"}
	}
}

func (g *goStructGenerator) spannerType(field Field) goType {
	switch field.Kind {
	case "BOOL", "BOOLEAN":
		if field.Nullable {
			return g.imported("cloud.google.com/go/spanner", "spanner.NullBool")
		}
		return goType{Expr: "bool"}
	case "INT64", "INTEGER":
		if field.Nullable {
			return g.imported("cloud.google.com/go/spanner", "spanner.NullInt64")
		}
		return goType{Expr: "int64"}
	case "FLOAT32":
		if field.Nullable {
			return g.imported("cloud.google.com/go/spanner", "spanner.NullFloat32")
		}
		return goType{Expr: "float32"}
	case "FLOAT64", "FLOAT", "DOUBLE":
		if field.Nullable {
			return g.imported("cloud.google.com/go/spanner", "spanner.NullFloat64")
		}
		return goType{Expr: "float64"}
	case "STRING":
		if field.Nullable {
			return g.imported("cloud.google.com/go/spanner", "spanner.NullString")
		}
		return goType{Expr: "string"}
	case "BYTES":
		return goType{Expr: "[]byte"}
	case "TIMESTAMP":
		if field.Nullable {
			return g.imported("cloud.google.com/go/spanner", "spanner.NullTime")
		}
		return g.imported("time", "time.Time")
	case "DATE":
		if field.Nullable {
			return g.imported("cloud.google.com/go/spanner", "spanner.NullDate")
		}
		return g.imported("cloud.google.com/go/civil", "civil.Date")
	case "NUMERIC", "BIGNUMERIC":
		return g.imported("math/big", "*big.Rat")
	case "JSON":
		// The client needs a typed destination even for required JSON.
		if field.SpannerResult || field.Nullable {
			return g.imported("cloud.google.com/go/spanner", "spanner.NullJSON")
		}
		return goType{Expr: "any"}
	case "UUID":
		if field.Nullable {
			return g.imported("cloud.google.com/go/spanner", "spanner.NullUUID")
		}
		if field.SpannerResult {
			return g.imported("github.com/google/uuid", "uuid.UUID")
		}
		return goType{Expr: "string"}
	case "PROTO":
		// ToStruct starts with a zero value. NullProtoMessage and
		// NullProtoEnum need concrete objects before the client can decode.
		if field.SpannerResult {
			return goType{Expr: "[]byte"}
		}
		return g.imported("cloud.google.com/go/spanner", "spanner.NullProtoMessage")
	case "ENUM":
		if !field.SpannerResult {
			return g.imported("cloud.google.com/go/spanner", "spanner.NullProtoEnum")
		}
		if field.Nullable {
			return g.imported("cloud.google.com/go/spanner", "spanner.NullInt64")
		}
		return goType{Expr: "int64"}
	case "INTERVAL":
		if !field.SpannerResult {
			return goType{Expr: "any"}
		}
		if field.Nullable {
			return g.imported("cloud.google.com/go/spanner", "spanner.NullInterval")
		}
		return g.imported("cloud.google.com/go/spanner", "spanner.Interval")
	default:
		return goType{Expr: "any"}
	}
}

func (g *goStructGenerator) imported(path, expr string) goType {
	g.imports[path] = ""
	return goType{Expr: expr}
}

func (g *goStructGenerator) uniqueTypeName(name, origin string) string {
	name = ExportedIdentifier(name, "GeneratedStruct")
	if g.usedOrigins == nil {
		g.usedOrigins = map[string]string{}
	}
	if previous, ok := g.usedOrigins[name]; ok {
		if g.err == nil {
			g.err = fmt.Errorf("generated symbol %s is emitted by both %s and %s", name, previous, origin)
		}
		return name
	}
	g.usedOrigins[name] = origin
	return name
}

func writeGeneratedStruct(b *bytes.Buffer, st generatedStruct) {
	fmt.Fprintf(b, "type %s struct {\n", st.Name)
	for _, field := range st.Fields {
		fmt.Fprintf(b, "\t%s %s", field.Name, field.Type)
		if len(field.Tags) > 0 {
			tag := structTag(field.Tags)
			if strings.ContainsRune(tag, '`') {
				// Raw Go literals cannot escape backticks. An interpreted
				// literal preserves the same reflect.StructTag value.
				fmt.Fprintf(b, " %s", strconv.Quote(tag))
			} else {
				fmt.Fprintf(b, " `%s`", tag)
			}
		}
		b.WriteByte('\n')
	}
	b.WriteString("}\n")
}

func writeBigQueryLoadMethod(b *bytes.Buffer, st generatedStruct) {
	fmt.Fprintf(b, "func (r *%s) Load(values []bigquery.Value, schema bigquery.Schema) error {\n", st.Name)
	b.WriteString("\tif len(values) != len(schema) {\n")
	b.WriteString("\t\treturn fmt.Errorf(\"bigquery row has %d values for %d schema fields\", len(values), len(schema))\n")
	b.WriteString("\t}\n")
	b.WriteString(`	seen := make(map[string]bool, len(schema))
	for i, field := range schema {
		if field == nil {
			return fmt.Errorf("bigquery schema field %d is nil", i)
		}
		name := strings.ToLower(field.Name)
		if seen[name] {
			return fmt.Errorf("duplicate bigquery field %q", field.Name)
		}
		seen[name] = true
		switch name {
`)
	for _, field := range st.Fields {
		if field.SourceName == "" || field.LoadKind == "" {
			continue
		}
		fmt.Fprintf(b, "\t\tcase %q:\n", strings.ToLower(field.SourceName))
		switch field.LoadKind {
		case "nullable":
			fmt.Fprintf(b, "\t\t\tif err := r.%s.LoadBigQuery(values[i]); err != nil {\n", field.Name)
			fmt.Fprintf(b, "\t\t\t\treturn fmt.Errorf(%q, err)\n", field.SourceName+": %w")
			b.WriteString("\t\t\t}\n")
		case "nullable_slice":
			fmt.Fprintf(b, "\t\t\tif err := r.%s.LoadBigQuery(values[i]); err != nil {\n", field.Name)
			fmt.Fprintf(b, "\t\t\t\treturn fmt.Errorf(%q, err)\n", field.SourceName+": %w")
			b.WriteString("\t\t\t}\n")
		case "slice":
			fmt.Fprintf(b, "\t\t\tif err := loadBigQueryValueSlice(&r.%s, values[i]); err != nil {\n", field.Name)
			fmt.Fprintf(b, "\t\t\t\treturn fmt.Errorf(%q, err)\n", field.SourceName+": %w")
			b.WriteString("\t\t\t}\n")
		case "struct":
			writeBigQueryStructLoad(b, field)
		case "struct_slice":
			writeBigQueryStructSliceLoad(b, field)
		default:
			fmt.Fprintf(b, "\t\t\tif err := assignBigQueryValue(&r.%s, values[i]); err != nil {\n", field.Name)
			fmt.Fprintf(b, "\t\t\t\treturn fmt.Errorf(%q, err)\n", field.SourceName+": %w")
			b.WriteString("\t\t\t}\n")
		}
	}
	b.WriteString("\t\tdefault:\n")
	b.WriteString("\t\t\treturn fmt.Errorf(\"unknown bigquery field %q\", field.Name)\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t}\n")
	b.WriteString("\treturn nil\n")
	b.WriteString("}\n")
}

func writeBigQueryStructLoad(b *bytes.Buffer, field generatedField) {
	if strings.HasPrefix(field.Type, "*") {
		nestedType := strings.TrimPrefix(field.Type, "*")
		b.WriteString("\t\t\tif values[i] == nil {\n")
		fmt.Fprintf(b, "\t\t\t\tr.%s = nil\n", field.Name)
		b.WriteString("\t\t\t\tcontinue\n")
		b.WriteString("\t\t\t}\n")
		b.WriteString("\t\t\tnestedValues, ok := values[i].([]bigquery.Value)\n")
		b.WriteString("\t\t\tif !ok {\n")
		fmt.Fprintf(b, "\t\t\t\treturn fmt.Errorf(%q, values[i])\n", field.SourceName+": cannot decode %T")
		b.WriteString("\t\t\t}\n")
		fmt.Fprintf(b, "\t\t\tr.%s = &%s{}\n", field.Name, nestedType)
		fmt.Fprintf(b, "\t\t\tif err := r.%s.Load(nestedValues, field.Schema); err != nil {\n", field.Name)
		fmt.Fprintf(b, "\t\t\t\treturn fmt.Errorf(%q, err)\n", field.SourceName+": %w")
		b.WriteString("\t\t\t}\n")
		return
	}
	b.WriteString("\t\t\tnestedValues, ok := values[i].([]bigquery.Value)\n")
	b.WriteString("\t\t\tif !ok {\n")
	fmt.Fprintf(b, "\t\t\t\treturn fmt.Errorf(%q, values[i])\n", field.SourceName+": cannot decode %T")
	b.WriteString("\t\t\t}\n")
	fmt.Fprintf(b, "\t\t\tif err := r.%s.Load(nestedValues, field.Schema); err != nil {\n", field.Name)
	fmt.Fprintf(b, "\t\t\t\treturn fmt.Errorf(%q, err)\n", field.SourceName+": %w")
	b.WriteString("\t\t\t}\n")
}

func writeBigQueryStructSliceLoad(b *bytes.Buffer, field generatedField) {
	elemType := strings.TrimPrefix(field.Type, "[]")
	b.WriteString("\t\t\tif values[i] == nil {\n")
	fmt.Fprintf(b, "\t\t\t\tr.%s = nil\n", field.Name)
	b.WriteString("\t\t\t\tcontinue\n")
	b.WriteString("\t\t\t}\n")
	b.WriteString("\t\t\trecords, ok := values[i].([]bigquery.Value)\n")
	b.WriteString("\t\t\tif !ok {\n")
	fmt.Fprintf(b, "\t\t\t\treturn fmt.Errorf(%q, values[i])\n", field.SourceName+": cannot decode %T")
	b.WriteString("\t\t\t}\n")
	fmt.Fprintf(b, "\t\t\tr.%s = make([]%s, len(records))\n", field.Name, elemType)
	b.WriteString("\t\t\tfor j, record := range records {\n")
	if strings.HasPrefix(elemType, "*") {
		// Shared Spanner DTOs preserve nullable STRUCT elements as pointers.
		b.WriteString("\t\t\t\tif record == nil {\n\t\t\t\t\tcontinue\n\t\t\t\t}\n")
	}
	b.WriteString("\t\t\t\tnestedValues, ok := record.([]bigquery.Value)\n")
	b.WriteString("\t\t\t\tif !ok {\n")
	fmt.Fprintf(b, "\t\t\t\t\treturn fmt.Errorf(%q, j, record)\n", field.SourceName+"[%d]: cannot decode %T")
	b.WriteString("\t\t\t\t}\n")
	if strings.HasPrefix(elemType, "*") {
		fmt.Fprintf(b, "\t\t\t\tr.%s[j] = new(%s)\n", field.Name, strings.TrimPrefix(elemType, "*"))
	}
	fmt.Fprintf(b, "\t\t\t\tif err := r.%s[j].Load(nestedValues, field.Schema); err != nil {\n", field.Name)
	fmt.Fprintf(b, "\t\t\t\t\treturn fmt.Errorf(%q, j, err)\n", field.SourceName+"[%d]: %w")
	b.WriteString("\t\t\t\t}\n")
	b.WriteString("\t\t\t}\n")
}

func writeNullValueSupport(b *bytes.Buffer) {
	b.WriteString("type NullValue[T any] struct {\n")
	b.WriteString("\tValue T\n")
	b.WriteString("\tValid bool\n")
	b.WriteString("}\n\n")
	b.WriteString("func (n NullValue[T]) IsNull() bool {\n")
	b.WriteString("\treturn !n.Valid\n")
	b.WriteString("}\n\n")
	b.WriteString("func (n NullValue[T]) EncodeSpanner() (interface{}, error) {\n")
	b.WriteString("\tif !n.Valid {\n")
	b.WriteString("\t\treturn nil, nil\n")
	b.WriteString("\t}\n")
	b.WriteString("\treturn n.Value, nil\n")
	b.WriteString("}\n\n")
	b.WriteString("func (n *NullValue[T]) LoadBigQuery(value bigquery.Value) error {\n")
	b.WriteString("\treturn n.set(value)\n")
	b.WriteString("}\n\n")
	b.WriteString("func (n *NullValue[T]) DecodeSpanner(input interface{}) error {\n")
	b.WriteString("\tdecoded, err := decodeSpannerNullValue[T](input)\n")
	b.WriteString("\tif err != nil {\n")
	b.WriteString("\t\treturn err\n")
	b.WriteString("\t}\n")
	b.WriteString("\treturn n.set(decoded)\n")
	b.WriteString("}\n\n")
	writeDecodeSpannerNullValue(b)
	b.WriteString("func (n *NullValue[T]) set(value interface{}) error {\n")
	b.WriteString("\tif value == nil {\n")
	b.WriteString("\t\tvar zero T\n")
	b.WriteString("\t\tn.Value = zero\n")
	b.WriteString("\t\tn.Valid = false\n")
	b.WriteString("\t\treturn nil\n")
	b.WriteString("\t}\n")
	b.WriteString("\ttyped, ok := value.(T)\n")
	b.WriteString("\tif !ok {\n")
	b.WriteString("\t\treturn fmt.Errorf(\"cannot decode %T\", value)\n")
	b.WriteString("\t}\n")
	b.WriteString("\tn.Value = typed\n")
	b.WriteString("\tn.Valid = true\n")
	b.WriteString("\treturn nil\n")
	b.WriteString("}\n\n")
	b.WriteString("func loadBigQueryNullValueSlice[T any](dst *[]NullValue[T], value bigquery.Value) error {\n")
	b.WriteString("\tif value == nil {\n")
	b.WriteString("\t\t*dst = nil\n")
	b.WriteString("\t\treturn nil\n")
	b.WriteString("\t}\n")
	b.WriteString("\tvalues, ok := value.([]bigquery.Value)\n")
	b.WriteString("\tif !ok {\n")
	b.WriteString("\t\treturn fmt.Errorf(\"cannot decode %T\", value)\n")
	b.WriteString("\t}\n")
	b.WriteString("\tout := make([]NullValue[T], len(values))\n")
	b.WriteString("\tfor i, value := range values {\n")
	b.WriteString("\t\tif err := out[i].LoadBigQuery(value); err != nil {\n")
	b.WriteString("\t\t\treturn fmt.Errorf(\"[%d]: %w\", i, err)\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t}\n")
	b.WriteString("\t*dst = out\n")
	b.WriteString("\treturn nil\n")
	b.WriteString("}\n\n")
	writeAssignBigQueryValueSupport(b)
}

func writeDecodeSpannerNullValue(b *bytes.Buffer) {
	// Spanner's Decoder callback receives protobuf generic values: INT64 is a
	// decimal string, FLOAT specials are strings, BYTES are base64, and NULL
	// is a typed nil pointer. BigQuery still passes native Go values to set.
	b.WriteString(`func decodeSpannerNullValue[T any](input interface{}) (interface{}, error) {
	if input == nil {
		return nil, nil
	}
	switch v := input.(type) {
	case *string:
		if v == nil {
			return nil, nil
		}
	case *bool:
		if v == nil {
			return nil, nil
		}
	case *float64:
		if v == nil {
			return nil, nil
		}
	}
	var zero T
	switch any(zero).(type) {
	case int64:
		switch v := input.(type) {
		case int64:
			return v, nil
		case string:
			parsed, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("cannot decode %q as int64: %w", v, err)
			}
			return parsed, nil
		default:
			return nil, fmt.Errorf("cannot decode %T", input)
		}
	case float32:
		parsed, err := decodeSpannerFloat(input)
		if err != nil || parsed == nil {
			return parsed, err
		}
		return float32(parsed.(float64)), nil
	case float64:
		return decodeSpannerFloat(input)
	case bool:
		v, ok := input.(bool)
		if !ok {
			return nil, fmt.Errorf("cannot decode %T", input)
		}
		return v, nil
	case string:
		v, ok := input.(string)
		if !ok {
			return nil, fmt.Errorf("cannot decode %T", input)
		}
		return v, nil
	case []byte:
		switch v := input.(type) {
		case []byte:
			return append([]byte(nil), v...), nil
		case string:
			decoded, err := base64.StdEncoding.DecodeString(v)
			if err != nil {
				return nil, fmt.Errorf("cannot decode bytes: %w", err)
			}
			return decoded, nil
		default:
			return nil, fmt.Errorf("cannot decode %T", input)
		}
	case time.Time:
		switch v := input.(type) {
		case time.Time:
			return v, nil
		case string:
			parsed, err := time.Parse(time.RFC3339Nano, v)
			if err != nil {
				return nil, fmt.Errorf("cannot decode %q as timestamp: %w", v, err)
			}
			return parsed, nil
		default:
			return nil, fmt.Errorf("cannot decode %T", input)
		}
	case civil.Date:
		switch v := input.(type) {
		case civil.Date:
			return v, nil
		case string:
			parsed, err := civil.ParseDate(v)
			if err != nil {
				return nil, fmt.Errorf("cannot decode %q as date: %w", v, err)
			}
			return parsed, nil
		default:
			return nil, fmt.Errorf("cannot decode %T", input)
		}
	case civil.Time:
		switch v := input.(type) {
		case civil.Time:
			return v, nil
		case string:
			parsed, err := civil.ParseTime(v)
			if err != nil {
				return nil, fmt.Errorf("cannot decode %q as time: %w", v, err)
			}
			return parsed, nil
		default:
			return nil, fmt.Errorf("cannot decode %T", input)
		}
	case civil.DateTime:
		switch v := input.(type) {
		case civil.DateTime:
			return v, nil
		case string:
			parsed, err := civil.ParseDateTime(v)
			if err != nil {
				return nil, fmt.Errorf("cannot decode %q as datetime: %w", v, err)
			}
			return parsed, nil
		default:
			return nil, fmt.Errorf("cannot decode %T", input)
		}
	case *big.Rat:
		switch v := input.(type) {
		case *big.Rat:
			return v, nil
		case string:
			parsed := new(big.Rat)
			if _, ok := parsed.SetString(v); !ok {
				return nil, fmt.Errorf("cannot decode %q as numeric", v)
			}
			return parsed, nil
		default:
			return nil, fmt.Errorf("cannot decode %T", input)
		}
	default:
		return input, nil
	}
}

func decodeSpannerFloat(input interface{}) (interface{}, error) {
	switch v := input.(type) {
	case float64:
		return v, nil
	case float32:
		return float64(v), nil
	case string:
		switch v {
		case "NaN":
			return math.NaN(), nil
		case "Infinity":
			return math.Inf(1), nil
		case "-Infinity":
			return math.Inf(-1), nil
		default:
			parsed, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return nil, fmt.Errorf("cannot decode %q as float: %w", v, err)
			}
			return parsed, nil
		}
	default:
		return nil, fmt.Errorf("cannot decode %T", input)
	}
}

`)
}

func writeNullValueListSupport(b *bytes.Buffer) {
	b.WriteString("type NullValueList[T any] []NullValue[T]\n\n")
	b.WriteString("func (n *NullValueList[T]) LoadBigQuery(value bigquery.Value) error {\n")
	b.WriteString("\tif value == nil {\n")
	b.WriteString("\t\t*n = nil\n")
	b.WriteString("\t\treturn nil\n")
	b.WriteString("\t}\n")
	b.WriteString("\tvalues, ok := value.([]bigquery.Value)\n")
	b.WriteString("\tif !ok {\n")
	b.WriteString("\t\treturn fmt.Errorf(\"cannot decode %T\", value)\n")
	b.WriteString("\t}\n")
	b.WriteString("\tout := make(NullValueList[T], len(values))\n")
	b.WriteString("\tfor i, value := range values {\n")
	b.WriteString("\t\tif err := out[i].LoadBigQuery(value); err != nil {\n")
	b.WriteString("\t\t\treturn fmt.Errorf(\"[%d]: %w\", i, err)\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t}\n")
	b.WriteString("\t*n = out\n")
	b.WriteString("\treturn nil\n")
	b.WriteString("}\n\n")
	b.WriteString("func (n *NullValueList[T]) DecodeSpanner(input interface{}) error {\n")
	b.WriteString("\tif input == nil {\n")
	b.WriteString("\t\t*n = nil\n")
	b.WriteString("\t\treturn nil\n")
	b.WriteString("\t}\n")
	b.WriteString("\tswitch v := input.(type) {\n")
	b.WriteString("\tcase *string:\n")
	b.WriteString("\t\tif v == nil {\n")
	b.WriteString("\t\t\t*n = nil\n")
	b.WriteString("\t\t\treturn nil\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t}\n")
	b.WriteString("\tlist, ok := input.(*structpb.ListValue)\n")
	b.WriteString("\tif !ok {\n")
	b.WriteString("\t\treturn fmt.Errorf(\"cannot decode %T\", input)\n")
	b.WriteString("\t}\n")
	b.WriteString("\tif list == nil {\n")
	b.WriteString("\t\t*n = nil\n")
	b.WriteString("\t\treturn nil\n")
	b.WriteString("\t}\n")
	b.WriteString("\tout := make(NullValueList[T], len(list.Values))\n")
	b.WriteString("\tfor i, value := range list.Values {\n")
	b.WriteString("\t\tvar elem interface{}\n")
	b.WriteString("\t\tswitch kind := value.GetKind().(type) {\n")
	b.WriteString("\t\tcase *structpb.Value_NullValue:\n")
	b.WriteString("\t\t\telem = nil\n")
	b.WriteString("\t\tcase *structpb.Value_StringValue:\n")
	b.WriteString("\t\t\telem = kind.StringValue\n")
	b.WriteString("\t\tcase *structpb.Value_NumberValue:\n")
	b.WriteString("\t\t\telem = kind.NumberValue\n")
	b.WriteString("\t\tcase *structpb.Value_BoolValue:\n")
	b.WriteString("\t\t\telem = kind.BoolValue\n")
	b.WriteString("\t\tdefault:\n")
	b.WriteString("\t\t\treturn fmt.Errorf(\"cannot decode array element %T\", value.GetKind())\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t\tif err := out[i].DecodeSpanner(elem); err != nil {\n")
	b.WriteString("\t\t\treturn fmt.Errorf(\"[%d]: %w\", i, err)\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t}\n")
	b.WriteString("\t*n = out\n")
	b.WriteString("\treturn nil\n")
	b.WriteString("}\n")
}

func writeAssignBigQueryValueSupport(b *bytes.Buffer) {
	b.WriteString("func assignBigQueryValue[T any](dst *T, value bigquery.Value) error {\n")
	b.WriteString("\tif value == nil {\n")
	b.WriteString("\t\tvar zero T\n")
	b.WriteString("\t\t*dst = zero\n")
	b.WriteString("\t\treturn nil\n")
	b.WriteString("\t}\n")
	b.WriteString("\ttyped, ok := value.(T)\n")
	b.WriteString("\tif !ok {\n")
	b.WriteString("\t\treturn fmt.Errorf(\"cannot decode %T\", value)\n")
	b.WriteString("\t}\n")
	b.WriteString("\t*dst = typed\n")
	b.WriteString("\treturn nil\n")
	b.WriteString("}\n")
}

func writeBigQueryValueSliceSupport(b *bytes.Buffer) {
	b.WriteString("func loadBigQueryValueSlice[T any](dst *[]T, value bigquery.Value) error {\n")
	b.WriteString("\tif value == nil {\n")
	b.WriteString("\t\t*dst = nil\n")
	b.WriteString("\t\treturn nil\n")
	b.WriteString("\t}\n")
	b.WriteString("\tvalues, ok := value.([]bigquery.Value)\n")
	b.WriteString("\tif !ok {\n")
	b.WriteString("\t\treturn fmt.Errorf(\"cannot decode %T\", value)\n")
	b.WriteString("\t}\n")
	b.WriteString("\tout := make([]T, len(values))\n")
	b.WriteString("\tfor i, value := range values {\n")
	b.WriteString("\t\tif err := assignBigQueryValue(&out[i], value); err != nil {\n")
	b.WriteString("\t\t\treturn fmt.Errorf(\"[%d]: %w\", i, err)\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t}\n")
	b.WriteString("\t*dst = out\n")
	b.WriteString("\treturn nil\n")
	b.WriteString("}\n")
}

func structTag(tags map[string]string) string {
	keys := make([]string, 0, len(tags))
	for key := range tags {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+":"+strconv.Quote(tags[key]))
	}
	return strings.Join(parts, " ")
}

func ValidateOptions(options Options) error {
	switch options.Target {
	case TargetBigQuery, TargetSpanner, TargetBoth:
		return nil
	default:
		return fmt.Errorf("unsupported Go struct target %q", options.Target)
	}
}

var nonIdent = regexp.MustCompile(`[^A-Za-z0-9_]+`)

func ExportedIdentifier(value, fallback string) string {
	value = nonIdent.ReplaceAllString(value, "_")
	parts := strings.FieldsFunc(value, func(r rune) bool { return r == '_' })
	var b strings.Builder
	for _, part := range parts {
		if part == "" {
			continue
		}
		r, size := utf8.DecodeRuneInString(part)
		if r == utf8.RuneError {
			continue
		}
		b.WriteRune(unicode.ToUpper(r))
		b.WriteString(part[size:])
	}
	out := b.String()
	if out == "" {
		out = fallback
	}
	r, _ := utf8.DecodeRuneInString(out)
	if !unicode.IsLetter(r) {
		out = fallback + out
	}
	if isGoKeyword(out) {
		out += "Value"
	}
	return out
}

func PackageIdentifier(value string) string {
	value = strings.ToLower(nonIdent.ReplaceAllString(value, "_"))
	value = strings.Trim(value, "_")
	if value == "" || isGoKeyword(value) {
		return "main"
	}
	r, _ := utf8.DecodeRuneInString(value)
	if !unicode.IsLetter(r) && r != '_' {
		return "main"
	}
	return value
}

func UniqueIdentifier(name string, used map[string]bool) string {
	base := name
	for i := 2; used[name]; i++ {
		name = fmt.Sprintf("%s%d", base, i)
	}
	used[name] = true
	return name
}

func isGoKeyword(value string) bool {
	switch value {
	case "break", "default", "func", "interface", "select", "case", "defer", "go", "map", "struct",
		"chan", "else", "goto", "package", "switch", "const", "fallthrough", "if", "range",
		"type", "continue", "for", "import", "return", "var":
		return true
	default:
		return false
	}
}

func SQLConstantName(raw, fallback string) string {
	name := ExportedIdentifier(raw, fallback)
	if !strings.HasSuffix(name, "SQL") {
		name += "SQL"
	}
	return name
}

// SupportSymbols returns the names a generated package needs to reserve.
func SupportSymbols(target Target, structs []Struct) []string {
	var out []string
	gen := &goStructGenerator{target: target, imports: map[string]string{}, usedOrigins: map[string]string{}}
	for _, st := range structs {
		name := st.Name
		if name == "" {
			name = "QueryRow"
		}
		exported := ExportedIdentifier(name, "QueryRow")
		gen.buildStruct(exported, "generated support struct "+exported, st.Fields)
	}
	if gen.needsNullValue {
		out = append(out, "NullValue", "loadBigQueryNullValueSlice")
	}
	if gen.needsNullValueList {
		out = append(out, "NullValueList")
	}
	if gen.needsAssignValue || gen.needsNullValue {
		out = append(out, "assignBigQueryValue")
	}
	if gen.needsValueSlice {
		out = append(out, "loadBigQueryValueSlice")
	}
	return out
}

// WriteSpannerStructs emits declarations for write inputs, including nested
// types. Callers provide method names to reserve on each receiver.
func WriteSpannerStructs(b *bytes.Buffer, writeStructFields map[string][]Field, reservedByStruct map[string]map[string]bool) ([]string, error) {
	writeGen := &goStructGenerator{
		target:      TargetSpanner,
		imports:     map[string]string{},
		usedOrigins: map[string]string{},
	}
	structNames := make([]string, 0, len(writeStructFields))
	for name := range writeStructFields {
		structNames = append(structNames, name)
	}
	sort.Strings(structNames)

	for i, name := range structNames {
		if i > 0 {
			b.WriteByte('\n')
		}
		writeGen.reservedReceiverNames = reservedByStruct[name]
		writeGeneratedStruct(b, writeGen.buildStruct(name, "generated struct "+name, writeStructFields[name]))
	}
	if writeGen.err != nil {
		return nil, writeGen.err
	}
	for _, nested := range writeGen.structs {
		b.WriteByte('\n')
		writeGeneratedStruct(b, nested)
	}
	imports := []string{"cloud.google.com/go/spanner"}
	for path := range writeGen.imports {
		imports = append(imports, path)
	}
	sort.Strings(imports)
	return imports, nil
}
