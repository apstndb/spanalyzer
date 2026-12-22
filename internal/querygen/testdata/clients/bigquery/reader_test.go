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
	if q.Query != "SELECT 1 AS id" {
		return nil, fmt.Errorf("unexpected query %q", q.Query)
	}
	body := `{
		"jobComplete": true, "totalRows": "1",
		"jobReference": {"projectId":"example-project","jobId":"fixture","location":"US"},
		"schema": {"fields":[{"name":"id","type":"INTEGER","mode":"NULLABLE"}]},
		"rows": [{"f":[{"v":"1"}]}]
	}`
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
}
