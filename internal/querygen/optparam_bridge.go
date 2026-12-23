package querygen

import (
	"fmt"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/gorow"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"

	"github.com/apstndb/spanalyzer/internal/optparam"
)

// Share marker parsing and choice validation with offline inspection.
// Result-shape checks are specific to the typed reader.
func spannerQueryVariants(query QueryCodegenQuery) ([]optparam.Variant, error) {
	opParams, err := toOptParamParams(query.Params)
	if err != nil {
		return nil, err
	}
	if err := optparam.ValidateGoFields(opParams); err != nil {
		return nil, err
	}
	segments, err := optparam.SegmentTemplate(query.SQL, opParams)
	if err != nil {
		return nil, err
	}
	variants, err := optparam.EnumerateVariants(query.SQL, opParams)
	if err != nil {
		return nil, err
	}
	// The table and index builders emit their own null-safe key predicates.
	if query.Table == "" && query.Index == "" {
		if err := optparam.ValidateNullComparisons(variants, opParams); err != nil {
			return nil, err
		}
	}
	if err := optparam.VerifyBuilderRoundTrip(segments, variants); err != nil {
		return nil, err
	}

	return variants, nil
}

// analyzeCodegenQuerySpannerVariants enumerates SQL variants for a query
// that uses one or more optional markers, runs the GoogleSQL analyzer on
// each variant, confirms they all agree on the result row type, and
// returns the row-type fields together with the per-variant plan-contract
// entries.
//
// The function is the codegen-time bridge between internal/optparam and
// internal/querygen. The marker grammar lives in internal/optparam; this
// function only translates the QueryCodegenParam list into the optparam
// param shape and ferries results back.
func analyzeCodegenQuerySpannerVariants(ddlPath, ddl string, schema QueryCodegenSchema, query QueryCodegenQuery, baseDir string) ([]goResultField, []QueryCodegenPlanQueryVariant, bool, error) {
	variants, err := spannerQueryVariants(query)
	if err != nil {
		return nil, nil, false, err
	}
	protoPaths := resolveCodegenPaths(baseDir, schema.ProtoDescriptorFiles)
	var (
		firstRowType *spannerpb.StructType
		firstLabel   string
		valueTable   bool
	)
	for _, v := range variants {
		analyzer, err := NewAnalyzerFromDDLWithProtoDescriptorFiles(ddlPath, ddl, protoPaths)
		if err != nil {
			return nil, nil, false, fmt.Errorf("variant %s: build analyzer: %w", v.Key(), err)
		}
		for _, p := range query.Params {
			if mode := optParamMode(p); mode == optparam.ModeOrderByChoice || mode == optparam.ModeSQLChoice {
				continue
			}
			if err := addSpannerQueryParameter(analyzer, query.Name, p); err != nil {
				return nil, nil, false, fmt.Errorf("variant %s: %w", v.Key(), err)
			}
		}
		result, err := analyzer.ResultForStatement(v.SQL)
		if err != nil {
			return nil, nil, false, fmt.Errorf("variant %s: %w", v.Key(), err)
		}
		rowType := result.RowType
		// Any value-table variant makes the generated reader unusable.
		valueTable = valueTable || result.ValueTable
		if firstRowType == nil {
			firstRowType = rowType
			firstLabel = v.Key()
			continue
		}
		if !proto.Equal(firstRowType, rowType) {
			return nil, nil, false, fmt.Errorf("row type mismatch between variant %s and %s:\n%s\nvs.\n%s",
				firstLabel, v.Key(), prototext.Format(firstRowType), prototext.Format(rowType))
		}
	}

	fields := make([]goResultField, 0, len(firstRowType.GetFields()))
	for _, f := range firstRowType.GetFields() {
		fields = append(fields, gorow.FromSpanner(f.Name, f.Type))
	}
	return fields, toPlanQueryVariants(variants), valueTable, nil
}

func emitQueryGoBuilder(query QueryCodegenQuery, builderFunc, paramsType string) (string, []string, error) {
	opParams, err := toOptParamParams(query.Params)
	if err != nil {
		return "", nil, err
	}
	segments, err := optparam.SegmentTemplate(query.SQL, opParams)
	if err != nil {
		return "", nil, err
	}
	code, err := optparam.EmitGoBuilder(segments, opParams, optparam.BuilderOptions{
		FuncName:       builderFunc,
		ParamsTypeName: paramsType,
		Fragment:       true,
	})
	if err != nil {
		return "", nil, err
	}
	return code, optparam.GoBuilderImports(opParams), nil
}

func toOptParamParams(params []QueryCodegenParam) ([]optparam.Param, error) {
	out := make([]optparam.Param, 0, len(params))
	for _, p := range params {
		mode := optParamMode(p)
		if mode == optparam.ModeRequired && strings.TrimSpace(p.Optional) != "" && strings.ToLower(strings.TrimSpace(p.Optional)) != "required" {
			return nil, fmt.Errorf("param %q: unsupported optional %q", p.Name, p.Optional)
		}
		out = append(out, optparam.Param{
			Name:    p.Name,
			Type:    p.Type,
			Mode:    mode,
			Choices: p.Choices,
			Default: p.Default,
		})
	}
	return out, nil
}

func optParamMode(p QueryCodegenParam) optparam.Mode {
	switch strings.ToLower(strings.TrimSpace(p.Optional)) {
	case "null_is_null":
		return optparam.ModeNullIsNull
	case "omit_when_null":
		return optparam.ModeOmitWhenNull
	case "omit_when_empty":
		return optparam.ModeOmitWhenEmpty
	case "orderby_choice":
		return optparam.ModeOrderByChoice
	case "sql_choice":
		return optparam.ModeSQLChoice
	default:
		return optparam.ModeRequired
	}
}

func toPlanQueryVariants(variants []optparam.Variant) []QueryCodegenPlanQueryVariant {
	if len(variants) == 0 {
		return nil
	}
	return optparam.BuildPlanVariants(&optparam.VerifyResult{Variants: variants})
}
