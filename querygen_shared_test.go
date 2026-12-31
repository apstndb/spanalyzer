package spanalyzer

import (
	"errors"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

func TestTypeSpecSQLInterval(t *testing.T) {
	got, err := typeSpecSQL(&TypeSpec{Code: spannerpb.TypeCode_INTERVAL})
	if err != nil {
		t.Fatalf("typeSpecSQL(INTERVAL) error = %v", err)
	}
	if got != "INTERVAL" {
		t.Fatalf("typeSpecSQL(INTERVAL) = %q, want INTERVAL", got)
	}
}

func TestExternalDatasetTargets(t *testing.T) {
	var binding BigQuerySpannerExternalDatasetBinding
	binding.BigQueryDatasetRef.Dataset = "ds"
	binding.BigQueryDatasetRef.Path = "project.ds"
	binding.ProjectedTables = []BigQuerySpannerExternalDatasetTable{{
		SpannerTable: "Target", BigQueryTable: "project.ds.Target", Visible: true,
	}}
	const dml = "external-dataset-dml-target-unsupported"
	const metadata = "external-dataset-metadata-target-unsupported"
	for _, tc := range []struct{ sql, id string }{
		{"UPDATE ds . Target SET Id = 2 WHERE TRUE", dml},
		{"# description\nDELETE FROM `ds.Target` WHERE TRUE", dml},
		{"INSERT INTO `project`.ds.Target(Id) VALUES (1)", dml},
		{"@{hint=TRUE} INSERT INTO ds.Target(Id) VALUES (1)", dml},
		{"MERGE INTO ds.Target AS a USING ds.Other AS b ON a.Id=b.Id WHEN MATCHED THEN DELETE", dml},
		{"TRUNCATE TABLE ds.Target;", metadata},
		{"CREATE TABLE IF NOT EXISTS ds . NewTable (id INT64)", metadata},
		{"CREATE OR REPLACE VIEW `project.ds.View1` AS SELECT 1", metadata},
		{"CREATE MATERIALIZED VIEW ds.V AS SELECT 1", metadata},
		{"DROP VIEW IF EXISTS ds.v", metadata},
		{"DROP TABLE IF EXISTS ds.Target", metadata},
		{"ALTER TABLE ds.Target ADD COLUMN X INT64", metadata},
		{"INSERT INTO ds.Target_old SELECT * FROM ds.Target", ""},
		{"UPDATE other.ds.Target SET Id = 3 WHERE TRUE", ""},
		{"CREATE TABLE db.t AS SELECT * FROM ds.Target", ""},
		{"DROP TABLE ds", ""},
		{"CREATE TABLE ds.another.NewTable (id INT64)", ""},
		{"DROP TABLE `project.ds.NewTable`", metadata},
		{"DROP TABLE ds.NewTable", metadata},
		{"SELECT 'DROP TABLE ds.Target' # UPDATE ds.Target", ""},
	} {
		err := validateSpannerExternalDatasetRelationRoles(tc.sql, []BigQuerySpannerExternalDatasetBinding{binding})
		if tc.id == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.sql, err)
			}
			continue
		}
		var diag QueryCodegenDiagnosticError
		if !errors.As(err, &diag) || diag.ID != tc.id {
			t.Errorf("%s: got %v, want %s", tc.sql, err, tc.id)
		}
	}
}
