package querycli

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanemuboost"
	"github.com/goccy/go-yaml"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

func planReportReferenceOrigins(plan *spannerpb.QueryPlan, paths []planReportAccessPath) []planReportReferenceOrigin {
	origins, _ := planReportReferenceDetails(plan, paths)
	return origins
}

func planReportComputedFields(plan *spannerpb.QueryPlan) []planReportComputedField {
	_, fields := planReportReferenceDetails(plan, nil)
	return fields
}

func TestReferenceOriginsRepeatedChildLinks(t *testing.T) {
	// Serialize Result can expose both the output and the Scalar role
	// of an array subquery. The ordered child list retains both edges.
	p := referencePlan(t, `{"planNodes":[
 {"kind":"RELATIONAL","displayName":"Serialize Result","childLinks":[{"childIndex":1},{"childIndex":2},{"childIndex":2,"type":"Scalar"}]},
 {"index":1,"kind":"RELATIONAL","displayName":"Scan"},
 {"index":2,"kind":"SCALAR","displayName":"Array Subquery"}
 ]}`)
	op := planReportOperators(p)[0]
	if !reflect.DeepEqual(op.ChildIndexes, []int32{1, 2, 2}) || !reflect.DeepEqual(op.DescendantIndexes, []int32{1, 2}) {
		t.Fatalf("children %v, descendants %v", op.ChildIndexes, op.DescendantIndexes)
	}
	schema := unmarshalSchemaForTest(t, planReportSchemaBytes)
	operator := schema["$defs"].(map[string]any)["operator"].(map[string]any)
	props := operator["properties"].(map[string]any)
	if props["child_indexes"].(map[string]any)["uniqueItems"] == true {
		t.Error("schema rejects distinct links to the same PlanNode")
	}
	if props["descendant_indexes"].(map[string]any)["uniqueItems"] != true {
		t.Error("descendant indexes must remain unique")
	}
}

func TestReferenceOriginsCapturedPlans(t *testing.T) {
	// A descending computed key is not the underlying column. These fixtures
	// also exercise TVF output links and case-preserving scalar references.
	for _, tc := range []struct {
		fixture, ref, op string
		node, child      int32
	}{
		{"managed_ai_score_order_limit", "$udf (DESC)", "TVF", 4, 19},
		{"managed_ai_score_scalar_order_limit_control", "$score (DESC)", "Compute", 4, 13},
	} {
		plan, _, _ := loadPlanReportOperatorFixture(t, tc.fixture)
		got := planReportReferenceOrigins(plan, planReportAccessPaths(plan, nil))
		if len(got) != 1 || got[0].Reference != tc.ref || got[0].Kind != "descending_key" || got[0].Operator != tc.op || got[0].OperatorIndex != tc.node ||
			len(got[0].Outputs) != 1 || got[0].Outputs[0].ChildIndex != tc.child || got[0].Outputs[0].Scan != nil {
			t.Fatalf("%s: %+v", tc.fixture, got)
		}
	}
	plan := loadChainedLookupFixture(t, "cross_exists_corr")
	got := planReportReferenceOrigins(plan, planReportAccessPaths(plan, nil))
	if len(got) != 1 || got[0].Kind != "struct_fields" || got[0].Reference != "$v4" || got[0].OperatorIndex != 5 || len(got[0].Outputs) != 3 {
		t.Fatalf("batch struct: %+v", got)
	}
	want := []planReportReferenceOutput{
		{Variable: "v4.HistUuid", ChildIndex: 9, Expression: "Reference", InputReference: "$HistUuid", Scan: &planReportReferenceScan{6, "HistBySeq", "HistUuid"}},
		{Variable: "v4.SeqId", ChildIndex: 10, Expression: "Reference", InputReference: "$SeqId", Scan: &planReportReferenceScan{6, "HistBySeq", "SeqId"}},
		{Variable: "v4.__row_id", ChildIndex: 11, Expression: "Constant"},
	}
	if !reflect.DeepEqual(got[0].Outputs, want) {
		t.Fatalf("batch outputs: %+v", got[0].Outputs)
	}
}

// Reduced from a correlated array ordered by Cost DESC with a limit.
// The local sort both consumes and produces a key. Its prefix and the
// apostrophe are part of the slot name, not decorations to strip.
func arrayOriginPlan(t *testing.T) *spannerpb.QueryPlan {
	t.Helper()
	plan := &spannerpb.QueryPlan{}
	err := protojson.Unmarshal([]byte(`{"planNodes":[
 {"kind":"SCALAR","displayName":"Array Subquery","childLinks":[{"childIndex":1},{"childIndex":10}]},
 {"index":1,"kind":"RELATIONAL","displayName":"Limit","childLinks":[{"childIndex":2}]},
 {"index":2,"kind":"RELATIONAL","displayName":"Distributed Union","childLinks":[{"childIndex":3},{"childIndex":9}]},
 {"index":3,"kind":"RELATIONAL","displayName":"Compute Struct","childLinks":[{"childIndex":4},{"childIndex":8,"variable":"struct.Y"}]},
 {"index":4,"kind":"RELATIONAL","displayName":"Sort Limit","childLinks":[{"childIndex":5},{"childIndex":7,"type":"Key","variable":"sort_Cost'"}]},
 {"index":5,"kind":"RELATIONAL","displayName":"Scan","metadata":{"scan_type":"TableScan","scan_target":"Chips"},"childLinks":[{"childIndex":6,"variable":"Cost'"}]},
 {"index":6,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"Cost"}},
 {"index":7,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$Cost' (DESC)"}},
 {"index":8,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$sort_Cost'"}},
 {"index":9,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$sort_Cost' (DESC)"}},
 {"index":10,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$struct"}}
 ]}`), plan)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestReferenceOriginsThroughStructAndSort(t *testing.T) {
	plan := arrayOriginPlan(t)
	before := proto.Clone(plan)
	got := planReportReferenceOrigins(plan, planReportAccessPaths(plan, nil))
	if len(got) != 3 || got[0].ReferenceIndex != 10 || got[0].ConsumerIndex != 0 || got[0].Kind != "struct_fields" || got[0].OperatorIndex != 3 ||
		got[1].ReferenceIndex != 9 || got[1].OperatorIndex != 4 || got[2].ReferenceIndex != 7 || got[2].OperatorIndex != 5 {
		t.Fatalf("array and sort: %+v", got)
	}
	for _, origin := range got {
		if len(origin.Outputs) != 1 || !reflect.DeepEqual(origin.Outputs[0].Scan, &planReportReferenceScan{5, "Chips", "Cost"}) {
			t.Fatalf("column: %+v", origin)
		}
	}
	if !proto.Equal(plan, before) {
		t.Fatal("mutated source")
	}
}

// Two reductions of a nested ARRAY subquery. A parent exposes a new name
// for the whole value. Only its scalar input names the child's fields.
func TestReferenceOriginsStructRenamedByParent(t *testing.T) {
	for _, tc := range []struct{ parent, role, output string }{
		{"Sort Limit", "Value", "sort_struct"},
		{"Distributed Cross Apply", "Map", "struct'"},
	} {
		t.Run(tc.parent, func(t *testing.T) {
			var plan spannerpb.QueryPlan
			if err := protojson.Unmarshal([]byte(`{"planNodes":[
 {"kind":"RELATIONAL","displayName":"Sort Limit","childLinks":[{"childIndex":1},{"childIndex":5}]},
 {"index":1,"kind":"RELATIONAL","displayName":"Compute Struct","childLinks":[{"childIndex":2},{"childIndex":3,"variable":"struct.A"},{"childIndex":4,"variable":"struct.B"}]},
 {"index":2,"kind":"RELATIONAL","displayName":"Scan"},
 {"index":3,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$N"}},
 {"index":4,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$Cost"}},
 {"index":5,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$struct"}}
]}`), &plan); err != nil {
				t.Fatal(err)
			}
			parent := plan.PlanNodes[0]
			read := parent.ChildLinks[1]
			parent.DisplayName = tc.parent
			read.Type, read.Variable = tc.role, tc.output
			if tc.role == "Map" {
				parent.ChildLinks[0].Type = "Map"
				parent.ChildLinks = append([]*spannerpb.PlanNode_ChildLink{{ChildIndex: 6}}, parent.ChildLinks...)
				plan.PlanNodes = append(plan.PlanNodes, &spannerpb.PlanNode{Index: 6, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Create Batch"})
			}
			got := planReportReferenceOrigins(&plan, nil)
			if len(got) != 1 || got[0].Reference != "$struct" || got[0].OperatorIndex != 1 || got[0].Kind != "struct_fields" ||
				len(got[0].Outputs) != 2 || got[0].Outputs[0].Variable != "struct.A" || got[0].Outputs[1].Variable != "struct.B" {
				t.Fatalf("reading $struct as %s: %+v", tc.output, got)
			}
			read.Type = "Key"
			if got := planReportReferenceOrigins(&plan, nil); len(got) != 0 {
				t.Fatalf("unexpected association from another link type: %+v", got)
			}
		})
	}
}

// A nested ARRAY can have two links on the same constructor. The
// second edge describes the subquery role, not a second field or scope.
func TestReferenceOriginsArrayFieldLinks(t *testing.T) {
	p := arrayOriginPlan(t)
	p.PlanNodes = append(p.PlanNodes, &spannerpb.PlanNode{Index: 11, Kind: spannerpb.PlanNode_SCALAR, DisplayName: "Array Subquery"})
	op := p.PlanNodes[3]
	op.ChildLinks = append(op.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: 11, Variable: "struct.Kids"}, &spannerpb.PlanNode_ChildLink{ChildIndex: 11, Type: "Scalar"})
	for i := 0; i < 2; i++ {
		o := originAt(p, 10)
		if len(o.Outputs) != 2 || o.Outputs[1].Variable != "struct.Kids" || o.Outputs[1].ChildIndex != 11 {
			t.Fatalf("link order %d: %+v", i, o)
		}
		op.ChildLinks[2], op.ChildLinks[3] = op.ChildLinks[3], op.ChildLinks[2]
	}
	op.ChildLinks[3].Type = ""
	op.ChildLinks[3].Variable = "struct.Duplicate"
	if o := originAt(p, 10); len(o.Outputs) != 0 {
		t.Fatalf("two declarations for one scalar: %+v", o)
	}
}

func TestReferenceOriginsAmbiguity(t *testing.T) {
	for _, tc := range []struct {
		name string
		ref  int32
		edit func([]*spannerpb.PlanNode)
	}{
		{"literal", 7, func(n []*spannerpb.PlanNode) { n[7].DisplayName = "Constant" }},
		{"non-key link", 7, func(n []*spannerpb.PlanNode) { n[4].ChildLinks[1].Type = "Value" }},
		{"case", 7, func(n []*spannerpb.PlanNode) { n[7].ShortRepresentation.Description = "$cost' (DESC)" }},
		{"suffix", 7, func(n []*spannerpb.PlanNode) { n[7].ShortRepresentation.Description = "$Cost' (DESC) extra" }},
		{"duplicate producer", 7, func(n []*spannerpb.PlanNode) {
			n[3].ChildLinks = append(n[3].ChildLinks, &spannerpb.PlanNode_ChildLink{Variable: "Cost'", ChildIndex: 99})
		}},
		{"exact takes priority", 7, func(n []*spannerpb.PlanNode) { n[3].ChildLinks[1].Variable = "Cost' (DESC)" }},
		{"shared use", 7, func(n []*spannerpb.PlanNode) { n[2].ChildLinks[1].ChildIndex = 7 }},
		{"shared definition", 7, func(n []*spannerpb.PlanNode) { n[2].ChildLinks[1].ChildIndex = 6 }},
		{"shared field", 10, func(n []*spannerpb.PlanNode) { n[2].ChildLinks[1].ChildIndex = 8 }},
		{"shared branch", 7, func(n []*spannerpb.PlanNode) { n[0].ChildLinks[1].ChildIndex = 5 }},
		{"not a field", 10, func(n []*spannerpb.PlanNode) { n[3].ChildLinks[1].Variable = "structure.Y" }},
		{"mixed scopes", 10, func(n []*spannerpb.PlanNode) { n[5].ChildLinks[0].Variable = "struct.X" }},
		{"not scalar", 10, func(n []*spannerpb.PlanNode) { n[8].Kind = spannerpb.PlanNode_RELATIONAL }},
		{"dangling field", 10, func(n []*spannerpb.PlanNode) { n[3].ChildLinks[1].ChildIndex = 42 }},
		{"duplicate node", 7, func(n []*spannerpb.PlanNode) { n[6].Index = 5 }},
		{"cycle", 9, func(n []*spannerpb.PlanNode) { n[3].ChildLinks[0].ChildIndex = 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := arrayOriginPlan(t)
			tc.edit(plan.PlanNodes)
			for _, o := range planReportReferenceOrigins(plan, nil) {
				if o.ReferenceIndex == tc.ref {
					t.Fatalf("unexpected evidence: %+v", o)
				}
			}
		})
	}
}

func TestReferenceOriginsBatchOrderContext(t *testing.T) {
	p := arrayOriginPlan(t)
	n := p.PlanNodes
	n[4].DisplayName = "Minor Sort"
	n[4].ChildLinks[1].Type = "MajorKey"
	n[5].DisplayName = "MiniBatchAssign"
	n[7].ShortRepresentation.Description = "$map_order_batch_index"
	match := func() bool {
		for _, o := range planReportReferenceOrigins(p, nil) {
			if o.ReferenceIndex == 7 {
				return o.Kind == "batch_order_context" && o.OperatorIndex == 5 && len(o.Outputs) == 0
			}
		}
		return false
	}
	if !match() {
		t.Fatal("lost batch order context")
	}
	n[7].ShortRepresentation.Description += " (ASC NULLS FIRST)"
	if !match() {
		t.Fatal("lost decorated batch order context")
	}
	n[5].DisplayName = "Scan"
	if match() {
		t.Fatal("inferred batch context without MiniBatchAssign")
	}
}

func TestReferenceOriginsFullReportOnly(t *testing.T) {
	config, dir, opts := feedbackReportFixture(t)
	plan, _, fixture := loadPlanReportOperatorFixture(t, "managed_ai_score_scalar_order_limit_control")
	open := func(context.Context, spanemuboost.RuntimeHandle, querygen.QueryCodegenSchema, string, *spanalyzer.ProtoDescriptorSet, planReportOptimizer) (planReportAnalyzer, error) {
		return seekabilityPlanAnalyzer{plan}, nil
	}
	input := &querygen.QueryCodegenPlan{Queries: []querygen.QueryCodegenPlanQuery{{Name: "Rank", Catalog: "good", Kind: "sql", SQL: fixture.SQL}}}
	report, err := buildPlanReportWithAnalyzer(t.Context(), config, input, dir, opts, nil, open)
	if err != nil || len(report.Queries) != 1 || len(report.Queries[0].ReferenceOrigins) != 1 {
		t.Fatalf("report: %v, %v", report.Queries, err)
	}
	for _, encode := range []func(any) ([]byte, error){json.Marshal, yaml.Marshal} {
		for i, doc := range []any{report, summarizePlanReport(report), planContractReport(report)} {
			raw, err := encode(doc)
			if err != nil || strings.Contains(string(raw), "reference_origins") != (i == 0) {
				t.Fatalf("report %d: %s, %v", i, raw, err)
			}
		}
	}
	var b strings.Builder
	if err := writePlanReportMarkdown(&b, report); err != nil || !strings.Contains(b.String(), `"$score (DESC)" [descending_key] -> #4 Compute`) {
		t.Fatalf("Markdown: %s, %v", b.String(), err)
	}
	opts.Summary = true
	short, err := buildPlanReportWithAnalyzer(t.Context(), config, input, dir, opts, nil, open)
	if err != nil || len(short.Queries) != 1 || len(short.Queries[0].ReferenceOrigins) != 0 || short.Queries[0].OperatorTreeSHA256 != report.Queries[0].OperatorTreeSHA256 {
		t.Fatalf("summary: %v, %v", short.Queries, err)
	}
	// The Field reads a computed value. Its Function arguments must only
	// appear in the full diagnostic section, never as a scan binding.
	plan = computedFieldPlan(t)
	opts.Summary = false
	report, err = buildPlanReportWithAnalyzer(t.Context(), config, input, dir, opts, nil, open)
	if err != nil || len(report.Queries) != 1 || len(report.Queries[0].ComputedFields) != 1 || len(report.Queries[0].ReferenceOrigins) != 0 {
		t.Fatalf("computed report: %v, %v", report.Queries, err)
	}
	for _, encode := range []func(any) ([]byte, error){json.Marshal, yaml.Marshal} {
		for i, doc := range []any{report, summarizePlanReport(report), planContractReport(report)} {
			raw, err := encode(doc)
			if err != nil || strings.Contains(string(raw), "computed_fields") != (i == 0) {
				t.Fatalf("report %d: %s, %v", i, raw, err)
			}
		}
	}
	b.Reset()
	if err := writePlanReportMarkdown(&b, report); err != nil || !strings.Contains(b.String(), "Computed field inputs") {
		t.Fatalf("Markdown: %s, %v", b.String(), err)
	}

}

// Keep the scalar links separate even when the rendered field paths coincide.
// The outer value comes from a CTE read. The input names of its two reads do
// not have to be consecutive, nor do they have to derive from the SQL alias.
func spoolOriginPlan(t *testing.T) *spannerpb.QueryPlan {
	t.Helper()
	plan := &spannerpb.QueryPlan{}
	if err := protojson.Unmarshal([]byte(`{"planNodes":[
 {"kind":"RELATIONAL","displayName":"Cross Apply","childLinks":[{"childIndex":1},{"childIndex":12,"type":"Map"}]},
 {"index":1,"kind":"RELATIONAL","displayName":"SpoolBuild","metadata":{"spool_name":"Raw"},"childLinks":[{"childIndex":2},{"childIndex":10},{"childIndex":11}]},
 {"index":2,"kind":"RELATIONAL","displayName":"Distributed Union","childLinks":[{"childIndex":3}]},
 {"index":3,"kind":"RELATIONAL","displayName":"Compute Struct","childLinks":[{"childIndex":4},{"childIndex":7,"variable":"v1.S.Pid1"},{"childIndex":8,"variable":"v1.S"}]},
 {"index":4,"kind":"RELATIONAL","displayName":"Compute Struct","childLinks":[{"childIndex":5},{"childIndex":9,"variable":"v1'.Pid1"}]},
 {"index":5,"kind":"RELATIONAL","displayName":"Scan","childLinks":[{"childIndex":6,"variable":"Cost"}]},
 {"index":6,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"Cost"}},
 {"index":7,"kind":"SCALAR","displayName":"Constant"},
 {"index":8,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v1'"}},
 {"index":9,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$Cost"}},
 {"index":10,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$Cost"}},
 {"index":11,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v1"}},
 {"index":12,"kind":"RELATIONAL","displayName":"Compute","childLinks":[{"childIndex":13},{"childIndex":15,"variable":"A"},{"childIndex":18,"variable":"B"}]},
 {"index":13,"kind":"RELATIONAL","displayName":"SpoolScan","metadata":{"spool_name":"Raw"},"childLinks":[{"childIndex":14,"variable":"v1_3"}]},
 {"index":14,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"Spool[Raw#1]"}},
 {"index":15,"kind":"SCALAR","displayName":"Field","metadata":{"name":"Pid1"},"childLinks":[{"childIndex":16}],"shortRepresentation":{"description":"$v1_3.S.Pid1"}},
 {"index":16,"kind":"SCALAR","displayName":"Field","metadata":{"name":"S"},"childLinks":[{"childIndex":17}]},
 {"index":17,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v1_3"}},
 {"index":18,"kind":"SCALAR","displayName":"Field","metadata":{"name":"S.Pid1"},"childLinks":[{"childIndex":19}],"shortRepresentation":{"description":"$v1_3.S.Pid1"}},
 {"index":19,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v1_3"}}
 ]}`), plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestReferenceOriginsSpoolAndFieldSteps(t *testing.T) {
	plan := spoolOriginPlan(t)
	got := planReportReferenceOrigins(plan, nil)
	if len(got) != 4 || got[0].ReferenceIndex != 11 || got[0].OperatorIndex != 3 || len(got[0].Outputs) != 2 ||
		got[0].Outputs[1].ChildIndex != 8 || got[1].ReferenceIndex != 8 || got[1].OperatorIndex != 4 {
		t.Fatalf("stacked structs: %+v", got)
	}
	for _, o := range got[2:] {
		if o.OperatorIndex != 13 || o.Kind != "field_access" || len(o.Outputs) != 1 || o.Outputs[0].Variable != "v1_3" ||
			!reflect.DeepEqual(o.Outputs[0].Spool, &planReportSpoolInput{ScanIndex: 13, SlotIndex: 14, Slot: "Spool[Raw#1]", BuildIndex: 1, ReferenceIndex: 11, Reference: "$v1"}) || o.Outputs[0].Scan != nil {
			t.Fatalf("field: %+v", o)
		}
	}
	if !reflect.DeepEqual(got[2].FieldPath, []planReportFieldStep{
		{Index: 16, Name: "S", Source: &planReportFieldSource{OperatorIndex: 3, Variable: "v1.S", ChildIndex: 8}},
		{Index: 15, Name: "Pid1", Source: &planReportFieldSource{OperatorIndex: 4, Variable: "v1'.Pid1", ChildIndex: 9}},
	}) || !reflect.DeepEqual(got[3].FieldPath, []planReportFieldStep{
		{Index: 18, Name: "S.Pid1", Source: &planReportFieldSource{OperatorIndex: 3, Variable: "v1.S.Pid1", ChildIndex: 7}},
	}) {
		t.Fatalf("field paths: %+v", got)
	}
	var b strings.Builder
	writeReferenceOriginsMarkdown(&b, got)
	for _, want := range []string{`field #16 "S"`, `field #18 "S.Pid1" <- Compute Struct #3 "v1.S.Pid1" <- #7`, `"Spool[Raw#1]" <- SpoolBuild #1 input #11 "$v1"`} {
		if !strings.Contains(b.String(), want) {
			t.Fatalf("missing %q in %s", want, b.String())
		}
	}
}

// Reduced from the projected two-column CTE at optimizer version 5.
// Each dotted link is unique. Both could still start with "v1" or "v1.box".
func projectedSpoolPlan(t *testing.T) *spannerpb.QueryPlan {
	t.Helper()
	const fixture = `{"planNodes":[
 {"kind":"RELATIONAL","displayName":"Serialize Result","childLinks":[{"childIndex":1},{"childIndex":18},{"childIndex":20}]},
 {"index":1,"kind":"RELATIONAL","displayName":"Cross Apply","childLinks":[{"childIndex":2},{"childIndex":10,"type":"Map"}]},
 {"index":2,"kind":"RELATIONAL","displayName":"SpoolBuild","metadata":{"spool_name":"Raw"},"childLinks":[{"childIndex":3},{"childIndex":8},{"childIndex":9}]},
 {"index":3,"kind":"RELATIONAL","displayName":"Compute Struct","childLinks":[{"childIndex":4},{"childIndex":7,"variable":"v1.box.Y"}]},
 {"index":4,"kind":"RELATIONAL","displayName":"Compute Struct","childLinks":[{"childIndex":5},{"childIndex":6,"variable":"v1.box.L"}]},
 {"index":5,"kind":"RELATIONAL","displayName":"Scan"},
 {"index":6,"kind":"SCALAR","displayName":"Constant"},
 {"index":7,"kind":"SCALAR","displayName":"Constant"},
 {"index":8,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v1"}},
 {"index":9,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v1.box"}},
 {"index":10,"kind":"RELATIONAL","displayName":"Sort","childLinks":[{"childIndex":11},{"type":"Value","variable":"sort_a","childIndex":16},{"type":"Value","variable":"sort_b","childIndex":17}]},
 {"index":11,"kind":"RELATIONAL","displayName":"Hash Join","childLinks":[{"type":"Probe","childIndex":12},{"type":"Build","childIndex":14},{"type":"Probe","variable":"a'","childIndex":22},{"type":"Build","variable":"b'","childIndex":23}]},
 {"index":12,"kind":"RELATIONAL","displayName":"SpoolScan","metadata":{"spool_name":"Raw"},"childLinks":[{"childIndex":13,"variable":"a"}]},
 {"index":13,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"Spool[Raw#0]"}},
 {"index":14,"kind":"RELATIONAL","displayName":"SpoolScan","metadata":{"spool_name":"Raw"},"childLinks":[{"childIndex":15,"variable":"b"}]},
 {"index":15,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"Spool[Raw#1]"}},
 {"index":16,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$a'"}},
 {"index":17,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$b'"}},
 {"index":18,"kind":"SCALAR","displayName":"Field","metadata":{"name":"box.L"},"childLinks":[{"childIndex":19}]},
 {"index":19,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$sort_a"}},
 {"index":20,"kind":"SCALAR","displayName":"Field","metadata":{"name":"Y"},"childLinks":[{"childIndex":21}]},
 {"index":21,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$sort_b"}},
 {"index":22,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$a"}},
 {"index":23,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$b"}}
 ]}`
	return referencePlan(t, fixture)
}

func TestReferenceOriginsProjectedSpool(t *testing.T) {
	plan := projectedSpoolPlan(t)
	got := planReportReferenceOrigins(plan, nil)
	if len(got) != 4 || got[2].Kind != "spool_struct_fields" || got[2].ReferenceIndex != 8 || got[2].OperatorIndex != 4 ||
		got[3].Kind != "spool_struct_fields" || got[3].ReferenceIndex != 9 || got[3].OperatorIndex != 3 {
		t.Fatalf("expected fields and independently assigned spool slots: %+v", got)
	}
	for i, want := range []planReportFieldSource{
		{OperatorIndex: 4, Variable: "v1.box.L", ChildIndex: 6},
		{OperatorIndex: 3, Variable: "v1.box.Y", ChildIndex: 7},
	} {
		o := got[i]
		if o.OperatorIndex != 10 || len(o.FieldPath) != 1 || !reflect.DeepEqual(o.FieldPath[0].Source, &want) || len(o.Outputs) != 1 {
			t.Fatalf("field %d: %+v", i, o)
		}
		s := o.Outputs[0].Spool
		if s == nil || s.ScanIndex != int32(12+2*i) || s.SlotIndex != int32(13+2*i) || s.ReferenceIndex != int32(8+i) {
			t.Fatalf("spool %d: %+v", i, s)
		}
	}
	var md strings.Builder
	writeReferenceOriginsMarkdown(&md, got)
	if !strings.Contains(md.String(), "SpoolScan #12 slot #13") {
		t.Fatalf("missing indirect spool: %s", md.String())
	}
	for _, tc := range []struct {
		name string
		edit func([]*spannerpb.PlanNode)
	}{
		{"crossed side", func(n []*spannerpb.PlanNode) { n[11].ChildLinks[2].Type = "Build" }},
		{"missing side", func(n []*spannerpb.PlanNode) { n[11].ChildLinks[2].Type = "" }},
		{"ambiguous input", func(n []*spannerpb.PlanNode) { n[11].ChildLinks[1].Type = "Probe" }},
		{"computed output", func(n []*spannerpb.PlanNode) { n[22].DisplayName = "Function" }},
		{"unknown slot", func(n []*spannerpb.PlanNode) { n[13].ShortRepresentation.Description = "Spool[Other#0]" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := proto.Clone(plan).(*spannerpb.QueryPlan)
			tc.edit(changed.PlanNodes)
			for _, o := range planReportReferenceOrigins(changed, nil) {
				if o.ReferenceIndex == 19 && (o.Outputs[0].Spool != nil || o.FieldPath[0].Source != nil) {
					t.Fatalf("wrong path: %+v", o)
				}
			}
		})
	}
	plan.PlanNodes[3].ChildLinks[1].Variable = "v1.box.L"
	for _, o := range planReportReferenceOrigins(plan, nil) {
		for _, f := range o.FieldPath {
			if f.Source != nil {
				t.Fatalf("ambiguous source: %+v", f)
			}
		}
	}
}

func TestReferenceOriginsSpoolAmbiguity(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(n []*spannerpb.PlanNode)
	}{
		{"unknown spool", func(n []*spannerpb.PlanNode) { n[14].ShortRepresentation.Description = "Spool[Other#1]" }},
		{"ordinal", func(n []*spannerpb.PlanNode) { n[14].ShortRepresentation.Description = "Spool[Raw#2]" }},
		{"literal", func(n []*spannerpb.PlanNode) { n[14].DisplayName = "Constant" }},
		{"unknown build input", func(n []*spannerpb.PlanNode) { n[10].DisplayName = "Function" }},
		{"ambiguous build", func(n []*spannerpb.PlanNode) { n[2].DisplayName = "SpoolBuild"; n[2].Metadata = n[1].Metadata }},
		{"wrong branch", func(n []*spannerpb.PlanNode) { n[0].ChildLinks[0].Type = "Map"; n[0].ChildLinks[1].Type = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := spoolOriginPlan(t)
			tc.edit(p.PlanNodes)
			for _, o := range planReportReferenceOrigins(p, nil) {
				for _, v := range o.Outputs {
					if v.Spool != nil {
						t.Fatalf("unexpected spool: %+v", v.Spool)
					}
				}
			}
		})
	}
}

func TestReferenceOriginsDuplicateAndUnnamed(t *testing.T) {
	p := spoolOriginPlan(t)
	n := p.PlanNodes
	n[3].ChildLinks[1].Variable = "v1.S"
	md := n[18].Metadata.Fields
	md["index"] = structpb.NewStringValue("0")
	delete(md, "name")
	got := planReportReferenceOrigins(p, nil)
	if len(got) != 4 || len(got[0].Outputs) != 2 || !got[0].Outputs[0].DuplicateName || !got[0].Outputs[1].DuplicateName || got[0].Outputs[0].ChildIndex == got[0].Outputs[1].ChildIndex {
		t.Fatalf("duplicate outputs: %+v", got)
	}
	if len(got[3].FieldPath) != 1 || got[3].FieldPath[0].Ordinal == nil || *got[3].FieldPath[0].Ordinal != 0 || got[3].FieldPath[0].Name != "" {
		t.Fatalf("offset 0: %+v", got)
	}
	for _, encode := range []func(any) ([]byte, error){json.Marshal, yaml.Marshal} {
		raw, err := encode(got[3].FieldPath[0])
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := yaml.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if fields["ordinal"] == nil || len(fields) != 2 || fields["index"] == nil {
			t.Fatalf("ordinal 0 must survive serialization without a name or source: %s", raw)
		}
	}
	md["index"] = structpb.NewStringValue("-1")
	if len(planReportReferenceOrigins(p, nil)) != 3 {
		t.Fatal("invalid ordinal")
	}
	md["name"] = structpb.NewStringValue("Pid1")
	if len(planReportReferenceOrigins(p, nil)) != 3 {
		t.Fatal("conflicting metadata")
	}
	n[13].ChildLinks = append(n[13].ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: 14, Variable: "v1_3"})
	if len(planReportReferenceOrigins(p, nil)) != 2 {
		t.Fatal("multiple base definitions")
	}
}

func TestReferenceOriginsNoOutputContexts(t *testing.T) {
	p := arrayOriginPlan(t)
	n := p.PlanNodes
	n[0].Kind = spannerpb.PlanNode_RELATIONAL
	n[0].DisplayName = "Create Batch"
	n[0].ChildLinks[1].Variable = "v2.Batch"
	n[3].ChildLinks = n[3].ChildLinks[:1]
	got := planReportReferenceOrigins(p, nil)
	if len(got) == 0 || got[0].ReferenceIndex != 10 || got[0].Kind != "empty_struct_context" || len(got[0].Outputs) != 0 {
		t.Fatalf("empty struct: %+v", got)
	}
	n[0].DisplayName = "Serialize Result"
	n[0].ChildLinks[1].Variable = ""
	n[1].DisplayName = "ChangeStream TVF"
	n[1].ChildLinks = nil
	n[10].ShortRepresentation.Description = "$ChangeRecord"
	got = planReportReferenceOrigins(p, nil)
	if len(got) == 0 || got[0].ReferenceIndex != 10 || got[0].Kind != "change_stream_context" || len(got[0].Outputs) != 0 {
		t.Fatalf("change stream: %+v", got)
	}
	n[1].DisplayName = "TVF"
	for _, o := range planReportReferenceOrigins(p, nil) {
		if o.ReferenceIndex == 10 {
			t.Fatal("guessed a generic TVF output")
		}
	}
}
