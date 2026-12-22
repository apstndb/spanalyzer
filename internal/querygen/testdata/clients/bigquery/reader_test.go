package analytics

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"cloud.google.com/go/bigquery"
	"google.golang.org/api/option"
)

type queryTransport struct{}

func (queryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/queries") {
		return nil, fmt.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
	}
	var q struct{ Query string }
	if err := json.NewDecoder(req.Body).Decode(&q); err != nil {
		return nil, err
	}
	var name, value string
	switch q.Query {
	case "SELECT 1 AS id":
		name, value = "id", "1"
	case "SELECT 2 AS ID":
		name, value = "ID", "2"
	default:
		return nil, fmt.Errorf("unexpected query %q", q.Query)
	}
	body := fmt.Sprintf(`{
		"jobComplete": true, "totalRows": "1",
		"jobReference": {"projectId":"example-project","jobId":"fixture","location":"US"},
		"schema": {"fields":[{"name":%q,"type":"INTEGER","mode":"NULLABLE"}]},
		"rows": [{"f":[{"v":%q}]}]
	}`, name, value)
	return &http.Response{
		StatusCode: http.StatusOK, Request: req,
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   io.NopCloser(strings.NewReader(body)),
	}, nil
}

func TestReadAll(t *testing.T) {
	client, err := bigquery.NewClient(t.Context(), "example-project", option.WithoutAuthentication(),
		option.WithHTTPClient(&http.Client{Transport: queryTransport{}}))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	rows, err := FirstAll(t.Context(), client)
	if err != nil || len(rows) != 1 {
		t.Fatalf("FirstAll: rows=%v err=%v", rows, err)
	}
	if id := rows[0].Id; !id.Valid || id.Value != 1 {
		t.Fatalf("id = %+v, want 1", id)
	}
	rows, err = SecondAll(t.Context(), client)
	if err != nil || len(rows) != 1 {
		t.Fatalf("SecondAll: rows=%v err=%v", rows, err)
	}
	if id := rows[0].Id; !id.Valid || id.Value != 2 {
		t.Fatalf("ID = %+v, want 2", id)
	}
}

func TestLoadSharedRecord(t *testing.T) {
	var row Record
	for i, name := range []string{"id", "ID"} {
		value := int64(i + 1)
		if err := row.Load([]bigquery.Value{value}, bigquery.Schema{{Name: name}}); err != nil {
			t.Fatal(err)
		}
		if !row.Id.Valid || row.Id.Value != value {
			t.Fatalf("%q: got %+v, want %d", name, row.Id, value)
		}
	}
}

func TestLoadRejectsUnexpectedSchema(t *testing.T) {
	for _, schema := range []bigquery.Schema{{{Name: "other"}}, {{Name: "id"}, {Name: "ID"}}, {nil}} {
		var row Record
		if err := row.Load(make([]bigquery.Value, len(schema)), schema); err == nil {
			t.Errorf("Load accepted %v", schema)
		}
	}
}
