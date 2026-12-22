package shared

import (
	"testing"

	"cloud.google.com/go/bigquery"
	"cloud.google.com/go/spanner"
)

func TestRequiredJSON(t *testing.T) {
	// The BigQuery query is declared first. The merged field must still
	// implement the Spanner client's Decoder interface.
	const doc = `{"name":"Maria"}`
	var record DocumentRow
	row, err := spanner.NewRow([]string{"Payload"}, []any{
		spanner.NullJSON{Value: map[string]any{"name": "Maria"}, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := row.ToStruct(&record); err != nil {
		t.Fatal(err)
	}
	if !record.Payload.Valid || record.Payload.Value != doc {
		t.Fatalf("Spanner JSON: %+v", record)
	}
	if err := record.Load([]bigquery.Value{"null"}, bigquery.Schema{{Name: "Payload", Type: bigquery.JSONFieldType}}); err != nil {
		t.Fatal(err)
	}
	if !record.Payload.Valid || record.Payload.Value != "null" {
		t.Fatalf("BigQuery JSON: %+v", record)
	}
}
