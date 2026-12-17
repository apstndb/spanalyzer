package plan_test

import (
	"fmt"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/plancontract/plan"
	"google.golang.org/protobuf/types/known/structpb"
)

func ExampleNormalizeOperators() {
	metadata, _ := structpb.NewStruct(map[string]any{"scan_target": "Singers"})
	raw := &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{
		{Index: 3, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan", Metadata: metadata},
	}}
	for _, op := range plan.NormalizeOperators(raw) {
		fmt.Println(op.Index, op.Family, op.ScanTarget)
	}
	// Output: 3 scan Singers
}
