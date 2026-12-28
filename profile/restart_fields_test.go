package profile_test

import (
	"encoding/json"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/profile"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestSummarizeQueryRestart(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		marker, reported     any
		wantMarker, wantRows string
	}{
		{"partial", "true", "13003", `"true"`, `"13003"`},
		{"zero", "true", "0", `"true"`, `"0"`},
		{"omitted", nil, "32768", "", `"32768"`},
		{"bool", true, float64(0), "true", "0"},
		{"explicit false", false, nil, "false", ""},
		{"string false", "false", nil, `"false"`, ""},
		{"invalid", 1, true, "", ""},
		{"no metrics", nil, nil, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := map[string]any{"rows_scanned": "0", "cpu_time": "0 msecs"}
			if tc.marker != nil {
				in["statistics_since_last_restart"] = tc.marker
			}
			if tc.reported != nil {
				in["rows_returned"] = tc.reported
			}
			stats, err := structpb.NewStruct(in)
			if err != nil {
				t.Fatal(err)
			}
			v := profile.Summarize(&spannerpb.ResultSetStats{QueryStats: stats})
			for _, x := range stats.Fields {
				x.Reset()
			}
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(b, &fields); err != nil {
				t.Fatal(err)
			}
			for k, want := range map[string]string{
				"rows_scanned":                  `"0"`,
				"cpu_time":                      `"0 msecs"`,
				"statistics_since_last_restart": tc.wantMarker,
				"rows_returned":                 tc.wantRows,
			} {
				if got := string(fields[k]); got != want {
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}
		})
	}
}
