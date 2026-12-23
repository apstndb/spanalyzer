package querycli

import (
	"reflect"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

func referencePlan(t *testing.T, raw string) *spannerpb.QueryPlan {
	t.Helper()
	p := &spannerpb.QueryPlan{}
	if err := protojson.Unmarshal([]byte(raw), p); err != nil {
		t.Fatal(err)
	}
	return p
}

func originAt(p *spannerpb.QueryPlan, i int32) planReportReferenceOrigin {
	for _, o := range planReportReferenceOrigins(p, nil) {
		if o.ReferenceIndex == i {
			return o
		}
	}
	return planReportReferenceOrigin{}
}

func TestReferenceOriginsSpoolAssignment(t *testing.T) {
	// Both outputs start with "v1.box.". Only a Field read can tell
	// "v1" + "box.L" from "v1.box" + "L" here.
	p := projectedSpoolPlan(t)
	n := p.PlanNodes
	n[20].Metadata = nil
	if o := originAt(p, 9); o.Kind != "spool_struct_fields" || o.OperatorIndex != 3 || len(o.Outputs) != 1 || o.Outputs[0].ChildIndex != 7 {
		t.Fatalf("remaining constructor after one field read: %+v", o)
	}
	n[18].Metadata = nil
	for _, i := range []int32{8, 9} {
		o := originAt(p, i)
		if o.Kind != "spool_slot_context" || o.OperatorIndex != 2 || !reflect.DeepEqual(o.CandidateOperators, []int32{3, 4}) || len(o.Outputs) != 0 {
			t.Fatalf("ambiguous slot #%d: %+v", i, o)
		}
	}
	var buf strings.Builder
	writeReferenceOriginsMarkdown(&buf, planReportReferenceOrigins(p, nil))
	if !strings.Contains(buf.String(), "candidate operators #3 #4") {
		t.Fatal(buf.String())
	}
	// No reads, but one constructor now has a disjoint field name.
	n[4].ChildLinks[1].Variable = "v1.only"
	if o := originAt(p, 8); o.Kind != "spool_struct_fields" || o.OperatorIndex != 4 {
		t.Fatalf("unique prefix assignment: %+v", o)
	}
	n[2].ChildLinks[1], n[2].ChildLinks[2] = n[2].ChildLinks[2], n[2].ChildLinks[1]
	if o := originAt(p, 8); o.Kind != "spool_struct_fields" || o.OperatorIndex != 4 {
		t.Fatalf("reordered slots: %+v", o)
	}
	n[4].ChildLinks[1].Variable = "v1.box.L"
	n[6].DisplayName = "Reference"
	n[6].ShortRepresentation = n[8].ShortRepresentation
	if o := originAt(p, 8); o.Kind != "" {
		t.Fatalf("dependent constructor: %+v", o)
	}
}

func TestReferenceOriginsPartialSpoolPrefix(t *testing.T) {
	// The first constructor builds v1 with the fields "box.Y" and "Z".
	// The second has no fields. A dot in a field name is not a path.
	p := projectedSpoolPlan(t)
	n := p.PlanNodes
	n[18].Metadata = nil
	n[3].ChildLinks = append(n[3].ChildLinks, n[4].ChildLinks[1])
	n[4].ChildLinks = n[4].ChildLinks[:1]
	n[3].ChildLinks[2].Variable = "v1.Z"
	if o := originAt(p, 8); o.Kind != "struct_fields" || o.OperatorIndex != 3 || len(o.Outputs) != 2 {
		t.Fatalf("complete constructor: %+v", o)
	}
	if o := originAt(p, 9); o.Kind != "" {
		t.Errorf("partial prefix attributed to second slot: %+v", o)
	}

	// Even an exact match on "v1.box.Y" is insufficient to trace
	// the field Y of the other slot through this partial prefix.
	if o := originAt(p, 21); len(o.FieldPath) != 1 || o.FieldPath[0].Source != nil {
		t.Errorf("partial prefix in field read: %+v", o)
	}
	n[20].Metadata = nil
	// Both slots now match every field. The plan no longer says which
	// slot owns the non-empty constructor.
	n[3].ChildLinks[2].Variable = "v1.box.Z"
	for _, i := range []int32{8, 9} {
		if o := originAt(p, i); len(o.Outputs) != 0 {
			t.Errorf("shared prefix attributed to slot #%d: %+v", i, o)
		}
	}
}

func TestReferenceOriginsOverlappingConsumerSlots(t *testing.T) {
	p := referencePlan(t, `{"planNodes":[
 {"kind":"RELATIONAL","displayName":"Compute Struct","childLinks":[{"childIndex":1},{"childIndex":6,"variable":"o.a"},{"childIndex":7,"variable":"o.b"}]},
 {"index":1,"kind":"RELATIONAL","displayName":"Compute Struct","childLinks":[{"childIndex":2},{"childIndex":4,"variable":"v1.box.Y"},{"childIndex":5,"variable":"v1.box.Z"}]},
 {"index":2,"kind":"RELATIONAL","displayName":"Compute Struct","childLinks":[{"childIndex":3}]},
 {"index":3,"kind":"RELATIONAL","displayName":"Scan"},
 {"index":4,"kind":"SCALAR","displayName":"Constant"},
 {"index":5,"kind":"SCALAR","displayName":"Constant"},
 {"index":6,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v1"}},
 {"index":7,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v1.box"}}
 ]}`)
	n := p.PlanNodes
	for _, i := range []int32{6, 7} {
		if o := originAt(p, i); o.Kind != "" {
			t.Errorf("two slots claimed one constructor: %+v", o)
		}
	}

	// Two reads of the same slot do not make it ambiguous.
	n[6].ShortRepresentation.Description = "$v1.box"
	for _, i := range []int32{6, 7} {
		if o := originAt(p, i); o.Kind != "struct_fields" || o.OperatorIndex != 1 {
			t.Errorf("repeated slot lost: %+v", o)
		}
	}
	// Prefix overlap alone does not rule out a unique constructor.
	n[6].ShortRepresentation.Description = "$v1"
	n[1].ChildLinks[2].Variable = "v1.only"
	n[2].ChildLinks = append(n[2].ChildLinks, n[1].ChildLinks[2])
	n[1].ChildLinks = n[1].ChildLinks[:2]
	if o := originAt(p, 7); o.Kind != "struct_fields" || o.OperatorIndex != 1 {
		t.Errorf("distinct constructor lost: %+v", o)
	}
}

func TestReferenceOriginsConflictingFieldAnchors(t *testing.T) {
	// The full column strings match both field reads, but on a single
	// constructor they imply different whole slots. Neither is proved.
	p := projectedSpoolPlan(t)
	n := p.PlanNodes
	n[3].ChildLinks = append(n[3].ChildLinks, n[4].ChildLinks[1])
	n[4].ChildLinks = n[4].ChildLinks[:1]
	for _, i := range []int32{19, 21} {
		if o := originAt(p, i); len(o.FieldPath) != 1 || o.FieldPath[0].Source != nil {
			t.Errorf("conflicting field anchor: %+v", o)
		}
	}
}

func TestReferenceOriginsConflictingCandidates(t *testing.T) {
	p := projectedSpoolPlan(t)
	n := p.PlanNodes
	// The input now has one constructor and the name "v1.box.L" twice.
	n[3].ChildLinks[1].Variable = "v1.box.L"
	n[3].ChildLinks = append(n[3].ChildLinks, n[4].ChildLinks[1])
	n[4].ChildLinks = n[4].ChildLinks[:1]
	n[2].ChildLinks = n[2].ChildLinks[:2]
	if o := originAt(p, 19); len(o.FieldPath) != 1 || len(o.FieldPath[0].Candidates) != 2 {
		t.Fatalf("expected two candidates before the conflict: %+v", o)
	}

	// A second consumer now makes a competing claim on that constructor.
	// Its fields no longer describe candidates for either whole slot.
	n[2].ChildLinks[0].ChildIndex = 24
	p.PlanNodes = append(n, &spannerpb.PlanNode{
		Index: 24, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Compute Struct",
		ChildLinks: []*spannerpb.PlanNode_ChildLink{{ChildIndex: 3}, {ChildIndex: 9, Variable: "o.nested"}},
	})
	if o := originAt(p, 19); len(o.FieldPath) != 1 || len(o.FieldPath[0].Candidates) != 0 || o.FieldPath[0].Source != nil {
		t.Errorf("kept candidates from a conflicting constructor: %+v", o)
	}
}

func TestSpoolChoicesConflict(t *testing.T) {
	for _, choices := range [][][]int32{
		{{1}, {1}}, {{1}, {1, 2}, {2}}, {{1, 2}, nil}, {{1, 2}, {1, 2}, {1, 2}}, {{1}, {1, 2}, {1, 2}},
	} {
		if constrainSpoolChoices(choices) {
			t.Fatalf("accepted %v", choices)
		}
	}
}

func TestReferenceOriginsSortThroughMerge(t *testing.T) {
	p := referencePlan(t, `{"planNodes":[
 {"kind":"RELATIONAL","displayName":"Sort","childLinks":[{"childIndex":1},{"type":"Key","childIndex":7}]},
 {"index":1,"kind":"RELATIONAL","displayName":"RowCount","childLinks":[{"childIndex":2}]},
 {"index":2,"kind":"RELATIONAL","displayName":"Merge Join","metadata":{"join_type":"INNER"},"childLinks":[{"type":"Right","childIndex":3},{"type":"Left","childIndex":5}]},
 {"index":3,"kind":"RELATIONAL","displayName":"Scan","childLinks":[{"childIndex":4,"variable":"Id_1"}]},
 {"index":4,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"Id"}},
 {"index":5,"kind":"RELATIONAL","displayName":"Scan","childLinks":[{"childIndex":6,"variable":"Id"}]},
 {"index":6,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"Id"}},
 {"index":7,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$Id (DESC)"}}
 ]}`)
	n := p.PlanNodes
	if o := originAt(p, 7); o.Kind != "descending_key" || o.OperatorIndex != 5 {
		t.Fatalf("left: %+v", o)
	}
	n[1].DisplayName = "MiniBatchKeyOrder"
	n[7].ShortRepresentation.Description = "$Id_1 (ASC NULLS FIRST)"
	if o := originAt(p, 7); o.Kind != "ascending_key" || o.OperatorIndex != 3 {
		t.Fatalf("right: %+v", o)
	}
	for _, tc := range []struct {
		name string
		edit func([]*spannerpb.PlanNode)
	}{
		{"outer", func(n []*spannerpb.PlanNode) {
			n[2].Metadata.Fields["join_type"] = structpb.NewStringValue("LEFT OUTER")
		}},
		{"two right sides", func(n []*spannerpb.PlanNode) { n[2].ChildLinks[1].Type = "Right" }},
		{"value", func(n []*spannerpb.PlanNode) { n[0].ChildLinks[1].Type = "Value" }},
		{"exact name wins", func(n []*spannerpb.PlanNode) { n[5].ChildLinks[0].Variable = "Id_1 (ASC NULLS FIRST)" }},
		{"duplicate", func(n []*spannerpb.PlanNode) { n[5].ChildLinks[0].Variable = "Id_1" }},
		{"two decorations", func(n []*spannerpb.PlanNode) { n[7].ShortRepresentation.Description += " (DESC)" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := proto.Clone(p).(*spannerpb.QueryPlan)
			tc.edit(q.PlanNodes)
			if o := originAt(q, 7); o.Kind != "" {
				t.Fatalf("unsafe sort path: %+v", o)
			}
		})
	}
}

func TestReferenceOriginsDottedArrayProjection(t *testing.T) {
	p := referencePlan(t, `{"planNodes":[
 {"kind":"RELATIONAL","displayName":"Create Batch","childLinks":[{"childIndex":1},{"childIndex":7,"variable":"v2.Batch"}]},
 {"index":1,"kind":"RELATIONAL","displayName":"Compute Struct","childLinks":[{"childIndex":2},{"childIndex":6,"variable":"v1.v1.box"}]},
 {"index":2,"kind":"RELATIONAL","displayName":"Sort","childLinks":[{"childIndex":3},{"childIndex":5,"type":"Key","variable":"renamed"}]},
 {"index":3,"kind":"RELATIONAL","displayName":"Array Unnest","childLinks":[{"childIndex":4,"variable":"v1.box"}]},
 {"index":4,"kind":"SCALAR","displayName":"Function"},
 {"index":5,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v1.box"}},
 {"index":6,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$renamed"}},
 {"index":7,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v1"}}
 ]}`)
	want := func() {
		t.Helper()
		o := originAt(p, 7)
		if o.Kind != "struct_fields" || o.OperatorIndex != 1 || len(o.Outputs) != 1 || o.Outputs[0].Variable != "v1.v1.box" || o.Outputs[0].Scan != nil {
			t.Fatalf("dotted input escaped into fields: %+v", o)
		}
	}
	want()
	n := p.PlanNodes
	n[5].DisplayName = "Constant"
	if o := originAt(p, 7); o.Kind != "" {
		t.Fatalf("literal used as input: %+v", o)
	}
	n[1].ChildLinks[0].ChildIndex = 3
	n[2].ChildLinks = nil
	n[6].ShortRepresentation.Description = "$v1.box"
	want()
	n[3].DisplayName = "Scan"
	if o := originAt(p, 7); o.Kind != "" {
		t.Fatalf("unexpected alias producer: %+v", o)
	}
}

func TestReferenceOriginsIncompleteLabels(t *testing.T) {
	p := arrayOriginPlan(t)
	p.PlanNodes[5].DisplayName = ""
	if o := originAt(p, 7); o.Kind != "" {
		t.Errorf("unnamed operator: %+v", o)
	}
	for _, extra := range []string{"other.Z", ""} {
		p := arrayOriginPlan(t)
		p.PlanNodes = append(p.PlanNodes, &spannerpb.PlanNode{Index: 11, Kind: spannerpb.PlanNode_SCALAR, DisplayName: "Constant"})
		op := p.PlanNodes[3]
		op.ChildLinks = append(op.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: 11, Variable: extra})
		if o := originAt(p, 10); o.Kind != "" {
			t.Errorf("extraneous scalar %q: %+v", extra, o)
		}
	}
}

func TestReferenceOriginsMarkdownLabels(t *testing.T) {
	var b strings.Builder
	bad := "text\n```\nnext"
	writeReferenceOriginsMarkdown(&b, []planReportReferenceOrigin{{
		Operator: bad,
		Outputs:  []planReportReferenceOutput{{Expression: bad}},
	}})
	if strings.Contains(b.String(), bad) || strings.Count(b.String(), `\n`+"```"+`\nnext`) != 2 {
		t.Errorf("unexpected label framing: %q", b.String())
	}
}

func TestReferenceOriginsBatchReuse(t *testing.T) {
	p := referencePlan(t, `{"planNodes":[
 {"kind":"RELATIONAL","displayName":"Distributed Cross Apply","childLinks":[{"childIndex":1},{"childIndex":7,"type":"Map"},{"childIndex":8,"type":"Split Range"}]},
 {"index":1,"kind":"RELATIONAL","displayName":"Create Batch","childLinks":[{"childIndex":2},{"childIndex":6,"variable":"v2.Batch"}]},
 {"index":2,"kind":"RELATIONAL","displayName":"Compute Struct","childLinks":[{"childIndex":3},{"childIndex":5,"variable":"v1.v2.Batch"}]},
 {"index":3,"kind":"RELATIONAL","displayName":"Array Unnest","childLinks":[{"childIndex":4,"variable":"v2.Batch"}]},
 {"index":4,"kind":"SCALAR","displayName":"Function"},
 {"index":5,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v2.Batch"}},
 {"index":6,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v1"}},
 {"index":7,"kind":"RELATIONAL","displayName":"Scan"},
 {"index":8,"kind":"SCALAR","displayName":"Function","childLinks":[{"childIndex":9}]},
 {"index":9,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v2.Batch"}}
 ]}`)
	if o := originAt(p, 5); o.Kind != "input_reference" || o.OperatorIndex != 3 || len(o.Outputs) != 1 || o.Outputs[0].ChildIndex != 4 {
		t.Fatalf("inner reference: %+v", o)
	}
	if o := originAt(p, 9); o.Kind != "ambiguous_name_context" || o.OperatorIndex != 0 || len(o.Outputs) != 0 || !reflect.DeepEqual(o.CandidateOperators, []int32{1, 3}) {
		t.Fatalf("split range: %+v", o)
	}
	p.PlanNodes[4].DisplayName = ""
	if o := originAt(p, 5); o.Kind != "" {
		t.Errorf("unnamed scalar: %+v", o)
	}
	p.PlanNodes[4].DisplayName = "Function"
	p.PlanNodes[0].ChildLinks[2].Type = "Condition"
	if o := originAt(p, 9); o.Kind != "" {
		t.Fatalf("unexpected consumer: %+v", o)
	}
	p.PlanNodes[0].ChildLinks[2].Type = "Split Range"
	p.PlanNodes[1].ChildLinks[0].ChildIndex = 7
	if o := originAt(p, 5); o.Kind != "" {
		t.Fatalf("unrelated inputs: %+v", o)
	}
}

func computedFieldPlan(t *testing.T) *spannerpb.QueryPlan {
	t.Helper()
	return referencePlan(t, `{"planNodes":[
 {"kind":"RELATIONAL","displayName":"Compute","childLinks":[{"childIndex":7},{"childIndex":1,"variable":"out"}]},
 {"index":1,"kind":"SCALAR","displayName":"Field","metadata":{"name":"box.N"},"childLinks":[{"childIndex":2}]},
 {"index":2,"kind":"SCALAR","displayName":"Function","childLinks":[{"childIndex":3},{"childIndex":5},{"childIndex":6}],"shortRepresentation":{"description":"IF($flag,$x,$y)"}},
 {"index":3,"kind":"SCALAR","displayName":"Function","childLinks":[{"childIndex":4}]},
 {"index":4,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$flag"}},
 {"index":5,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$x"}},
 {"index":6,"kind":"SCALAR","displayName":"Constant","shortRepresentation":{"description":"$y"}},
 {"index":7,"kind":"RELATIONAL","displayName":"Scan","metadata":{"scan_type":"TableScan","scan_target":"Chips"}}
 ]}`)
}

func TestComputedFieldInputs(t *testing.T) {
	p := computedFieldPlan(t)
	got := planReportComputedFields(p)
	want := []planReportFieldInput{{3, 4, "$flag"}, {5, 5, "$x"}}
	if len(got) != 1 || got[0].Field.Name != "box.N" || got[0].Field.Source != nil || got[0].ExpressionIndex != 2 || !reflect.DeepEqual(got[0].Inputs, want) {
		t.Fatalf("computed field: %+v", got)
	}
	var b strings.Builder
	writeComputedFieldsMarkdown(&b, got)
	if !strings.Contains(b.String(), `argument #3 includes #4 "$flag"`) || strings.Contains(b.String(), "$y") {
		t.Fatal(b.String())
	}
	n := p.PlanNodes
	n[1].Metadata.Fields = map[string]*structpb.Value{"index": structpb.NewStringValue("0")}
	if z := planReportComputedFields(p); len(z) != 1 || z[0].Field.Ordinal == nil || *z[0].Field.Ordinal != 0 {
		t.Fatalf("offset zero: %+v", z)
	}
	n[3].ChildLinks[0].ChildIndex = 2
	if z := planReportComputedFields(p); len(z) != 0 {
		t.Fatalf("cycle: %+v", z)
	}
	n[3].ChildLinks[0] = nil
	if z := planReportComputedFields(p); len(z) != 0 {
		t.Fatalf("nil child: %+v", z)
	}
	n[3].ChildLinks[0] = &spannerpb.PlanNode_ChildLink{ChildIndex: 4}
	n[2].ShortRepresentation.Subqueries = map[string]int32{"sub": 3}
	if z := planReportComputedFields(p); len(z) != 0 {
		t.Fatalf("subquery: %+v", z)
	}
}

// Three overlapping slot names in a CTE. A read of b.Y fixes the second
// slot. There is still no evidence for the order of the other two.
func TestReferenceOriginsPartlyKnownSpool(t *testing.T) {
	p := projectedSpoolPlan(t)
	n := p.PlanNodes
	n[18].Metadata = nil
	n[20].Metadata.Fields["name"] = structpb.NewStringValue("two.Y")
	n[3].ChildLinks[1].Variable = "v1.box.two.Y"
	n[4].ChildLinks[1].Variable = "v1.box.two.L"
	n[4].ChildLinks[0].ChildIndex = 24
	n[2].ChildLinks = append(n[2].ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: 26})
	rest := referencePlan(t, `{"planNodes":[
 {"index":24,"kind":"RELATIONAL","displayName":"Compute Struct","childLinks":[{"childIndex":5},{"childIndex":25,"variable":"v1.box.two.R"}]},
 {"index":25,"kind":"SCALAR","displayName":"Constant"},
 {"index":26,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v1.box.two"}}
 ]}`)
	p.PlanNodes = append(n, rest.PlanNodes...)
	if o := originAt(p, 9); o.Kind != "spool_struct_fields" || o.OperatorIndex != 3 || len(o.Outputs) != 1 || o.Outputs[0].Variable != "v1.box.two.Y" {
		t.Fatalf("wrong or missing fixed slot: %+v", o)
	}
	for _, i := range []int32{8, 26} {
		if o := originAt(p, i); o.Kind != "spool_slot_context" || !reflect.DeepEqual(o.CandidateOperators, []int32{4, 24}) || len(o.Outputs) != 0 {
			t.Fatalf("unsettled slot %d: %+v", i, o)
		}
	}
}

func TestSpoolChoicesReservedPair(t *testing.T) {
	// Both narrower slots can use either of 3 and 4. The broader slot
	// must use 5, even in the absence of any singleton constraints.
	c := [][]int32{{3, 4}, {3, 4, 5}, {3, 4}}
	want := [][]int32{{3, 4}, {5}, {3, 4}}
	if !constrainSpoolChoices(c) || !reflect.DeepEqual(c, want) {
		t.Fatalf("pair not reserved: %v", c)
	}
}

// A slot may lose a candidate only if no complete assignment uses that
// pair. Check all nested or disjoint prefix sets through four slots against
// explicit permutations, independently of the pruning rule.
func TestSpoolChoicesAllAssignments(t *testing.T) {
	for n := 1; n <= 4; n++ {
		var visit func([]int)
		visit = func(masks []int) {
			if len(masks) == n {
				checkSpoolAssignments(t, masks)
				return
			}
		next:
			for set := 1; set < 1<<n; set++ {
				for _, other := range masks {
					if both := set & other; both != 0 && both != set && both != other {
						continue next
					}
				}
				visit(append(masks, set))
			}
		}
		visit(nil)
	}
}

func checkSpoolAssignments(t *testing.T, masks []int) {
	choices := make([][]int32, len(masks))
	for i, set := range masks {
		for j := range masks {
			// Vary candidate order even when two prefixes cover the same set.
			id := (i + j) % len(masks)
			if set&(1<<id) != 0 {
				choices[i] = append(choices[i], int32(id))
			}
		}
	}
	want := make([]int, len(masks))
	assigned := make([]int, len(masks))
	var match func(int, int)
	match = func(i, used int) {
		if i == len(masks) {
			for j, bit := range assigned {
				want[j] |= bit
			}
			return
		}
		for _, id := range choices[i] {
			bit := 1 << id
			if used&bit == 0 {
				assigned[i] = bit
				match(i+1, used|bit)
			}
		}
	}
	match(0, 0)
	if ok := constrainSpoolChoices(choices); ok != (want[0] != 0) {
		t.Fatalf("prefix sets %v, accepted %t, possible assignments %v", masks, ok, want)
	} else if !ok {
		return
	}
	for i, ids := range choices {
		got := 0
		for _, id := range ids {
			got |= 1 << id
		}
		if got != want[i] {
			t.Fatalf("prefix sets %v slot %d, got %b, want %b", masks, i, got, want[i])
		}
	}
}

// Spanner can serialize both OFFSETs as the same name. Reordering the
// output edges cannot select the expression for a named Field.
func TestReferenceOriginsDuplicateSpoolField(t *testing.T) {
	p := spoolOriginPlan(t)
	n := p.PlanNodes
	n[3].ChildLinks[1].Variable = "v1.S"
	for _, children := range [][]int32{{7, 8}, {8, 7}} {
		o := originAt(p, 17)
		if len(o.FieldPath) != 2 || o.FieldPath[0].Source != nil || o.FieldPath[1].Source != nil {
			t.Fatalf("expected ambiguous first field, no nested source: %+v", o)
		}
		var want []planReportFieldSource
		for _, child := range children {
			want = append(want, planReportFieldSource{OperatorIndex: 3, Variable: "v1.S", ChildIndex: child})
		}
		if !reflect.DeepEqual(o.FieldPath[0].Candidates, want) {
			t.Fatalf("candidates: %+v, want %+v", o.FieldPath[0].Candidates, want)
		}
		var b strings.Builder
		writeReferenceOriginsMarkdown(&b, []planReportReferenceOrigin{o})
		if strings.Count(b.String(), "[candidate #3") != 2 {
			t.Fatal(b.String())
		}
		links := n[3].ChildLinks
		links[1], links[2] = links[2], links[1]
	}
	// Sharing either scalar with another owner must not make its peer unique.
	n[12].ChildLinks = append(n[12].ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: 7})
	o := originAt(p, 17)
	if len(o.FieldPath) != 2 || o.FieldPath[0].Source != nil || len(o.FieldPath[0].Candidates) != 0 {
		t.Fatalf("shared scalar: %+v", o)
	}
}

// A CTE read can feed a second materialization. Following the actual
// projection path avoids deriving slot numbers from aliases or node order.
func TestReferenceOriginsThroughTwoSpools(t *testing.T) {
	p := referencePlan(t, `{"planNodes":[
 {"kind":"RELATIONAL","displayName":"Cross Apply","childLinks":[{"childIndex":1},{"childIndex":6,"type":"Map"}]},
 {"index":1,"kind":"RELATIONAL","displayName":"SpoolBuild","metadata":{"spool_name":"One"},"childLinks":[{"childIndex":2},{"childIndex":5}]},
 {"index":2,"kind":"RELATIONAL","displayName":"Compute Struct","childLinks":[{"childIndex":3},{"childIndex":4,"variable":"v.A"}]},
 {"index":3,"kind":"RELATIONAL","displayName":"Scan"},
 {"index":4,"kind":"SCALAR","displayName":"Constant"},
 {"index":5,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$v"}},
 {"index":6,"kind":"RELATIONAL","displayName":"Cross Apply","childLinks":[{"childIndex":7},{"childIndex":11,"type":"Map"}]},
 {"index":7,"kind":"RELATIONAL","displayName":"SpoolBuild","metadata":{"spool_name":"Two"},"childLinks":[{"childIndex":8},{"childIndex":10}]},
 {"index":8,"kind":"RELATIONAL","displayName":"SpoolScan","metadata":{"spool_name":"One"},"childLinks":[{"childIndex":9,"variable":"x"}]},
 {"index":9,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"Spool[One#0]"}},
 {"index":10,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$x"}},
 {"index":11,"kind":"RELATIONAL","displayName":"Compute","childLinks":[{"childIndex":12},{"childIndex":14,"variable":"out"}]},
 {"index":12,"kind":"RELATIONAL","displayName":"SpoolScan","metadata":{"spool_name":"Two"},"childLinks":[{"childIndex":13,"variable":"z"}]},
 {"index":13,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"Spool[Two#0]"}},
 {"index":14,"kind":"SCALAR","displayName":"Field","metadata":{"name":"A"},"childLinks":[{"childIndex":15}]},
 {"index":15,"kind":"SCALAR","displayName":"Reference","shortRepresentation":{"description":"$z"}}
 ]}`)
	o := originAt(p, 15)
	mid := originAt(p, 10)
	if len(o.FieldPath) != 1 || !reflect.DeepEqual(o.FieldPath[0].Source, &planReportFieldSource{2, "v.A", 4}) ||
		len(o.Outputs) != 1 || o.Outputs[0].Spool == nil || o.Outputs[0].Spool.ReferenceIndex != 10 ||
		mid.Kind != "spool_projection" || mid.OperatorIndex != 8 ||
		len(mid.Outputs) != 1 || mid.Outputs[0].Spool == nil || mid.Outputs[0].Spool.ReferenceIndex != 5 {
		t.Fatalf("missing path via both spools: %+v / %+v", o, mid)
	}
	// The first input is still well formed. A later malformed input
	// invalidates the entire observed slot layout.
	p.PlanNodes[1].ChildLinks = append(p.PlanNodes[1].ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: 4})
	o = originAt(p, 15)
	if originAt(p, 10).Kind != "" || len(o.FieldPath) != 1 || o.FieldPath[0].Source != nil {
		t.Fatalf("unexpected partial match: %+v", o)
	}
}

// A materialized struct and a scalar computed from it can travel together
// through Sort or Hash Join. Only a direct reference preserves the struct.
func TestReferenceOriginsComputeBeforeSpoolProjection(t *testing.T) {
	p := projectedSpoolPlan(t)
	p.PlanNodes[11].ChildLinks[0].ChildIndex = 24
	p.PlanNodes = append(p.PlanNodes, referencePlan(t, `{"planNodes":[
 {"index":24,"kind":"RELATIONAL","displayName":"Compute","childLinks":[{"childIndex":12},{"childIndex":25,"variable":"extra"}]},
 {"index":25,"kind":"SCALAR","displayName":"Function"}
 ]}`).PlanNodes...)
	check := func(t *testing.T, plan *spannerpb.QueryPlan, follow bool) {
		t.Helper()
		o := originAt(plan, 19)
		if len(o.FieldPath) != 1 || len(o.Outputs) != 1 {
			t.Fatalf("lost the named field at the sort: %+v", o)
		}
		slot := o.Outputs[0].Spool
		src := o.FieldPath[0].Source
		if follow {
			if slot == nil || slot.ScanIndex != 12 || slot.ReferenceIndex != 8 ||
				src == nil || src.OperatorIndex != 4 || src.ChildIndex != 6 {
				t.Fatalf("direct projection through Compute: slot=%+v source=%+v", slot, src)
			}
		} else if slot != nil || src != nil {
			t.Fatalf("unexpected pass through: slot=%+v source=%+v", slot, src)
		}
	}
	check(t, p, true)
	for _, tc := range []struct {
		name string
		edit func([]*spannerpb.PlanNode)
	}{
		{"new expression", func(n []*spannerpb.PlanNode) { n[22].ShortRepresentation.Description = "$extra" }},
		{"duplicate name", func(n []*spannerpb.PlanNode) { n[24].ChildLinks[1].Variable = "a" }},
		{"aggregate", func(n []*spannerpb.PlanNode) { n[24].DisplayName = "Aggregate" }},
		{"extra input", func(n []*spannerpb.PlanNode) {
			n[24].ChildLinks = append(n[24].ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: 14})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := proto.Clone(p).(*spannerpb.QueryPlan)
			tc.edit(changed.PlanNodes)
			check(t, changed, false)
		})
	}
}
