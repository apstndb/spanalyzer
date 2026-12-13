package strictjson

import (
	"strings"
	"testing"
)

func TestDecode(t *testing.T) {
	for _, tt := range []struct{ name, data, problem string }{
		{"valid", `{"Items":[{"a":1},{"a":2}]}`, ""},
		{"nested duplicate", `{"Items":[{"a":1,"a":2}]}`, "duplicate key"},
		{"trailing value", `{} {}`, "multiple JSON values"},
		{"unknown field", `{"unexpected":true}`, "unknown field"},
		{"empty", "", "EOF"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var dst struct{ Items []map[string]int }
			err := Decode([]byte(tt.data), &dst, "fixture")
			if tt.problem == "" {
				if err != nil || len(dst.Items) != 2 || dst.Items[1]["a"] != 2 {
					t.Fatalf("Decode() = %+v, %v", dst, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "fixture") || !strings.Contains(err.Error(), tt.problem) {
				t.Fatalf("Decode() error = %v, want fixture and %q", err, tt.problem)
			}
		})
	}
}
