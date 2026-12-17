package plan

import (
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestNodeMetadataNullIsAbsent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value *structpb.Value
	}{
		{name: "nil value"},
		{name: "protobuf null", value: structpb.NewNullValue()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			node := &spannerpb.PlanNode{Metadata: &structpb.Struct{Fields: map[string]*structpb.Value{"scan_target": tt.value}}}
			if got := nodeMetadataRawString(node, "scan_target"); got != "" {
				t.Fatalf("nodeMetadataRawString(scan_target) = %q, want empty", got)
			}
		})
	}
}
