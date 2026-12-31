package spanalyzer

import (
	"fmt"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/queryrefs"
)

type QueryCodegenPlanVetSuppression struct {
	Rule    string `json:"rule" yaml:"rule"`
	Reason  string `json:"reason" yaml:"reason"`
	Owner   string `json:"owner,omitempty" yaml:"owner,omitempty"`
	Expires string `json:"expires,omitempty" yaml:"expires,omitempty"`
}

type QueryCodegenPlanWarning struct {
	Rule        string `json:"rule" yaml:"rule"`
	Severity    string `json:"severity" yaml:"severity"`
	Message     string `json:"message" yaml:"message"`
	Remediation string `json:"remediation,omitempty" yaml:"remediation,omitempty"`
}

type QueryCodegenDiagnosticError struct {
	ID      string
	Stage   string
	Subject string
	Message string
	Err     error
}

func (e QueryCodegenDiagnosticError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.ID
}

func (e QueryCodegenDiagnosticError) Unwrap() error {
	return e.Err
}

func queryCodegenDiagnosticError(id, stage, subject, message string) error {
	return QueryCodegenDiagnosticError{
		ID:      id,
		Stage:   stage,
		Subject: subject,
		Message: message,
	}
}

func normalizeSpannerExternalDatasetAccess(access string) (string, error) {
	switch strings.ToLower(emptyDefault(access, "unknown")) {
	case "unknown":
		return "unknown", nil
	case "euc", "end_user_credentials":
		return "end_user_credentials", nil
	case "cloud_resource", "cloud_resource_connection":
		return "cloud_resource_connection", nil
	default:
		return "", fmt.Errorf("unsupported access %q; use unknown, euc/end_user_credentials, or cloud_resource/cloud_resource_connection", access)
	}
}

func validateSpannerExternalDatasetRelationRoles(sql string, bindings []BigQuerySpannerExternalDatasetBinding) error {
	if len(bindings) == 0 {
		return nil
	}
	refs, err := queryrefs.Inspect(sql)
	if err != nil {
		return err
	}
	for _, binding := range bindings {
		dataset := binding.BigQueryDatasetRef
		for _, table := range binding.ProjectedTables {
			role, _ := refs.Relation(dataset.Dataset, dataset.Path, table.SpannerTable)
			if role == "" || role == queryrefs.Source {
				continue
			}
			id := "external-dataset-metadata-target-unsupported"
			if role == queryrefs.DML {
				id = "external-dataset-dml-target-unsupported"
			}
			return queryCodegenDiagnosticError(id, "bigquery_analysis", table.BigQueryTable, fmt.Sprintf("external dataset table %s is read-only and cannot be used as %s", table.BigQueryTable, role))
		}
		if refs.MetadataIn(dataset.Dataset, dataset.Path) {
			return queryCodegenDiagnosticError("external-dataset-metadata-target-unsupported", "bigquery_analysis", refs.Target, fmt.Sprintf("external dataset path %s is read-only and cannot be used as metadata_target", refs.Target))
		}
	}
	return nil
}

func typeSpecSQL(spec *TypeSpec) (string, error) {
	if spec == nil {
		return "", fmt.Errorf("nil type")
	}
	if spec.Tokenlist {
		return "TOKENLIST", nil
	}
	switch spec.Code {
	case spannerpb.TypeCode_BOOL:
		return "BOOL", nil
	case spannerpb.TypeCode_INT64:
		return "INT64", nil
	case spannerpb.TypeCode_FLOAT64:
		return "FLOAT64", nil
	case spannerpb.TypeCode_FLOAT32:
		return "FLOAT32", nil
	case spannerpb.TypeCode_TIMESTAMP:
		return "TIMESTAMP", nil
	case spannerpb.TypeCode_DATE:
		return "DATE", nil
	case spannerpb.TypeCode_STRING:
		return "STRING", nil
	case spannerpb.TypeCode_BYTES:
		return "BYTES", nil
	case spannerpb.TypeCode_NUMERIC:
		return "NUMERIC", nil
	case spannerpb.TypeCode_JSON:
		return "JSON", nil
	case spannerpb.TypeCode_UUID:
		return "UUID", nil
	case spannerpb.TypeCode_INTERVAL:
		return "INTERVAL", nil
	case spannerpb.TypeCode_ARRAY:
		elem, err := typeSpecSQL(spec.ArrayElement)
		if err != nil {
			return "", err
		}
		return "ARRAY<" + elem + ">", nil
	case spannerpb.TypeCode_STRUCT:
		fields := make([]string, 0, len(spec.StructFields))
		for _, field := range spec.StructFields {
			fieldType, err := typeSpecSQL(field.Type)
			if err != nil {
				return "", err
			}
			if field.Name != "" {
				fieldType = quoteGoogleSQLIdent(field.Name) + " " + fieldType
			}
			fields = append(fields, fieldType)
		}
		return "STRUCT<" + strings.Join(fields, ", ") + ">", nil
	case spannerpb.TypeCode_PROTO:
		if spec.ProtoTypeFQN == "" {
			return "", fmt.Errorf("unnamed proto type")
		}
		return quoteGoogleSQLIdent(spec.ProtoTypeFQN), nil
	case spannerpb.TypeCode_ENUM:
		if spec.ProtoTypeFQN == "" {
			return "", fmt.Errorf("unnamed enum type")
		}
		return quoteGoogleSQLIdent(spec.ProtoTypeFQN), nil
	default:
		return "", fmt.Errorf("unsupported type code %s", spec.Code)
	}
}

func quoteGoogleSQLIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

func emptyDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
