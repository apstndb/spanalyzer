package querycli

import (
	"fmt"
	"strconv"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	spanalyzer "github.com/apstndb/spanalyzer"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"
)

// planReportEnumValues holds only the enums in one catalog's active bundle.
// A descriptor file can contain other types the database does not expose.
type planReportEnumValues map[string]string

func planReportEnumPlaceholders(catalog *spanalyzer.Catalog, descriptors *spanalyzer.ProtoDescriptorSet) (planReportEnumValues, error) {
	if descriptors == nil || catalog == nil || len(catalog.ProtoTypes) == 0 {
		return nil, nil
	}
	files, err := protodesc.NewFiles(descriptors.FileDescriptorSet())
	if err != nil {
		return nil, err
	}
	values := make(planReportEnumValues)
	for name, active := range catalog.ProtoTypes {
		if !active {
			continue
		}
		desc, err := files.FindDescriptorByName(protoreflect.FullName(name))
		if err != nil {
			continue
		}
		if enum, ok := desc.(protoreflect.EnumDescriptor); ok && enum.Values().Len() > 0 {
			// A proto2 enum need not declare zero. Spanner encodes its number as a string.
			values[name] = strconv.FormatInt(int64(enum.Values().Get(0).Number()), 10)
		}
	}
	return values, nil
}

func planReportGenericParamValue(enums planReportEnumValues, spec *spanalyzer.TypeSpec) (spanner.GenericColumnValue, error) {
	typ, err := spec.SpannerPB()
	if err != nil {
		return spanner.GenericColumnValue{}, err
	}
	// SpannerPB returns a private tree. Resolve named leaves on that copy so
	// the wire type and its encoded value agree even inside ARRAY<STRUCT>.
	value, err := planReportEncodedParamValue(enums, typ)
	if err != nil {
		return spanner.GenericColumnValue{}, err
	}
	// The SDK encodes GenericColumnValue directly. []GenericColumnValue is
	// explicitly unsupported, so an ARRAY<STRUCT> is encoded as one typed value.
	return spanner.GenericColumnValue{Type: typ, Value: value}, nil
}

func planReportEncodedParamValue(enums planReportEnumValues, spec *spannerpb.Type) (*structpb.Value, error) {
	if spec == nil {
		return nil, fmt.Errorf("nil parameter type")
	}
	switch spec.Code {
	case spannerpb.TypeCode_STRUCT:
		values := make([]*structpb.Value, 0, len(spec.GetStructType().GetFields()))
		for _, field := range spec.GetStructType().GetFields() {
			value, err := planReportEncodedParamValue(enums, field.Type)
			if err != nil {
				return nil, fmt.Errorf("STRUCT field %q: %w", field.Name, err)
			}
			values = append(values, value)
		}
		return structpb.NewListValue(&structpb.ListValue{Values: values}), nil
	case spannerpb.TypeCode_ARRAY:
		if spec.ArrayElementType == nil || spec.ArrayElementType.Code == spannerpb.TypeCode_ARRAY {
			return nil, fmt.Errorf("ARRAY requires a non-ARRAY element type")
		}
		value, err := planReportEncodedParamValue(enums, spec.ArrayElementType)
		if err != nil {
			return nil, err
		}
		return structpb.NewListValue(&structpb.ListValue{Values: []*structpb.Value{value}}), nil
	case spannerpb.TypeCode_PROTO, spannerpb.TypeCode_ENUM:
		number, ok := enums[spec.ProtoTypeFqn]
		if !ok {
			return nil, fmt.Errorf("unsupported plan-report parameter type %s (%s): expected an enum in the active proto bundle", spec.Code, spec.ProtoTypeFqn)
		}
		spec.Code = spannerpb.TypeCode_ENUM
		return structpb.NewStringValue(number), nil
	case spannerpb.TypeCode_BOOL:
		return structpb.NewBoolValue(true), nil
	case spannerpb.TypeCode_INT64, spannerpb.TypeCode_NUMERIC:
		return structpb.NewStringValue("1"), nil
	case spannerpb.TypeCode_FLOAT32, spannerpb.TypeCode_FLOAT64:
		return structpb.NewNumberValue(1), nil
	case spannerpb.TypeCode_STRING:
		return structpb.NewStringValue("value"), nil
	case spannerpb.TypeCode_BYTES:
		return structpb.NewStringValue("dmFsdWU="), nil
	case spannerpb.TypeCode_DATE:
		return structpb.NewStringValue("2026-05-06"), nil
	case spannerpb.TypeCode_TIMESTAMP:
		return structpb.NewStringValue("1970-01-01T00:00:00Z"), nil
	case spannerpb.TypeCode_JSON:
		return structpb.NewStringValue(`{"value":1}`), nil
	default:
		return nil, fmt.Errorf("unsupported plan-report parameter type %s", spec.Code)
	}
}
