package querygen

import (
	"fmt"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/gorow"
)

type GoStructOptions = gorow.Options
type GoStructTarget = gorow.Target

const (
	GoStructTargetSpanner  = gorow.TargetSpanner
	GoStructTargetBoth     = gorow.TargetBoth
	GoStructTargetBigQuery = gorow.TargetBigQuery
)

type goResultField = gorow.Field
type namedGoStruct = gorow.Struct
type generatedGoConst = gorow.Constant

// GenerateGoStructFromSpannerStructType renders row types for the selected client.
func GenerateGoStructFromSpannerStructType(rowType *spannerpb.StructType, options GoStructOptions) (string, error) {
	return gorow.GenerateGoStructFromSpannerStructType(rowType, options)
}

func GenerateGoStructFromBigQueryTableSchema(schema *BigQueryTableSchema, options GoStructOptions) (string, error) {
	if schema == nil {
		return "", fmt.Errorf("nil BigQuery table schema")
	}
	fields := make([]goResultField, 0, len(schema.Fields))
	for _, field := range schema.Fields {
		fields = append(fields, goResultFieldFromBigQuery(field))
	}
	return gorow.Generate(fields, gorow.NormalizeOptions(options, GoStructTargetBigQuery))
}

func goResultFieldFromBigQuery(field *BigQueryTableFieldSchema) goResultField {
	if field == nil {
		return goResultField{Kind: "UNKNOWN", Nullable: true}
	}
	out := goResultField{
		Name:     field.Name,
		Kind:     strings.ToUpper(field.Type),
		Repeated: strings.EqualFold(field.Mode, "REPEATED"),
		Nullable: !strings.EqualFold(field.Mode, "REQUIRED") && !strings.EqualFold(field.Mode, "REPEATED"),
	}
	if out.Kind == "RECORD" {
		out.Kind = "STRUCT"
	}
	for _, nested := range field.Fields {
		out.Fields = append(out.Fields, goResultFieldFromBigQuery(nested))
	}
	return out
}
