package querycli

import (
	"fmt"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

// A Field above a Function has no single base Reference. Preserve the scalar
// input paths separately: an IF predicate can influence the result without
// supplying its value, and an array offset does not name a struct field.
type planReportComputedField struct {
	Field           planReportFieldStep    `json:"field" yaml:"field"`
	ExpressionIndex int32                  `json:"expression_index" yaml:"expression_index"`
	Inputs          []planReportFieldInput `json:"inputs" yaml:"inputs"`
}

type planReportFieldInput struct {
	ArgumentIndex  int32  `json:"argument_index" yaml:"argument_index"`
	ReferenceIndex int32  `json:"reference_index" yaml:"reference_index"`
	Reference      string `json:"reference" yaml:"reference"`
}

func (t referenceTracer) computedField(node *spannerpb.PlanNode) (planReportComputedField, bool) {
	var out planReportComputedField
	if node.GetKind() != spannerpb.PlanNode_SCALAR || len(node.GetChildLinks()) != 1 {
		return out, false
	}
	link := node.GetChildLinks()[0]
	fn := t.nodes[link.GetChildIndex()]
	if link.GetVariable() != "" || link.GetType() != "" || fn.GetKind() != spannerpb.PlanNode_SCALAR ||
		fn.GetDisplayName() != "Function" || len(fn.GetShortRepresentation().GetSubqueries()) != 0 {
		return out, false
	}
	field, ok := fieldStep(node)
	if !ok {
		return out, false
	}
	out.Field = field
	out.ExpressionIndex = fn.GetIndex()
	out.Inputs = functionReferences(t.nodes, fn)
	return out, len(out.Inputs) > 0
}

func functionReferences(nodes map[int32]*spannerpb.PlanNode, fn *spannerpb.PlanNode) []planReportFieldInput {
	seen := map[int32]bool{fn.GetIndex(): true}
	var inputs []planReportFieldInput
	for _, arg := range fn.GetChildLinks() {
		stack := []*spannerpb.PlanNode_ChildLink{arg}
		for len(stack) > 0 {
			edge := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			n := nodes[edge.GetChildIndex()]
			if edge == nil || edge.GetVariable() != "" || edge.GetType() != "" || seen[n.GetIndex()] ||
				n.GetKind() != spannerpb.PlanNode_SCALAR || len(n.GetShortRepresentation().GetSubqueries()) != 0 {
				return nil
			}
			seen[n.GetIndex()] = true
			if scalarSlotReference(n) != "" {
				inputs = append(inputs, planReportFieldInput{ArgumentIndex: arg.GetChildIndex(), ReferenceIndex: n.GetIndex(), Reference: scalarColumn(n)})
			}
			for i := len(n.GetChildLinks()) - 1; i >= 0; i-- {
				stack = append(stack, n.GetChildLinks()[i])
			}
		}
	}
	return inputs
}

func writeComputedFieldsMarkdown(b *strings.Builder, fields []planReportComputedField) {
	if len(fields) == 0 {
		return
	}
	b.WriteString("Computed field inputs\n\n```text\n")
	for _, c := range fields {
		fmt.Fprintf(b, "field #%d ", c.Field.Index)
		if c.Field.Ordinal != nil {
			fmt.Fprintf(b, "offset %d", *c.Field.Ordinal)
		} else {
			fmt.Fprintf(b, "%q", c.Field.Name)
		}
		fmt.Fprintf(b, " on Function #%d\n", c.ExpressionIndex)
		for _, r := range c.Inputs {
			fmt.Fprintf(b, "  argument #%d includes #%d %q\n", r.ArgumentIndex, r.ReferenceIndex, r.Reference)
		}
	}
	b.WriteString("```\n\n")
}

func planComputedFieldJSONSchema() map[string]interface{} {
	return objectSchema([]interface{}{"field", "expression_index", "inputs"}, map[string]interface{}{
		"field":            planFieldStepJSONSchema(false),
		"expression_index": nonNegativeIntegerSchema("Function PlanNode that supplies the field operand."),
		"inputs": arraySchema(objectSchema([]interface{}{"argument_index", "reference_index", "reference"}, map[string]interface{}{
			"argument_index":  nonNegativeIntegerSchema("PlanNode at the root of this function argument."),
			"reference_index": nonNegativeIntegerSchema("Scalar Reference inside the argument."),
			"reference":       stringSchema("Input symbol as displayed in the plan."),
		})),
	})
}
