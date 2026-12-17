package workload

import (
	"reflect"
	"testing"
)

func TestVariantSelectionAndIdentity(t *testing.T) {
	if _, ok := Canonical(nil); ok || Expand(nil, nil) != nil {
		t.Fatal("invented a variant")
	}
	variants := []Variant{
		{Label: "b", SQL: "SELECT @b", SQLSHA256: "h1", PresentParams: []string{"b"}, AbsentParams: []string{"a"}, ChoiceAssignments: map[string]string{"order": "b"}},
		{Label: "a", SQL: "SELECT @a", SQLSHA256: "h2", PresentParams: []string{"a"}, AbsentParams: []string{"b"}},
		{Label: "0", SQL: "SELECT 1", SQLSHA256: "h0", AbsentParams: []string{"a", "b"}},
	}
	params := []Param{{Name: "a"}, {Name: "b"}, {Name: "order", Choices: map[string]string{"a": "A", "b": "B"}}}
	got := Expand(params, variants)
	if len(got) != 3 || got[0].Params[0].Name != "b" || got[1].Params[0].Name != "a" || len(got[2].Params) != 1 {
		t.Fatalf("params: %+v", got)
	}
	var ids []string
	for i, s := range got {
		if !reflect.DeepEqual(s.Variant, variants[i]) {
			t.Fatalf("lost SQL or identity: %+v", s)
		}
		ids = append(ids, TargetID("Lookup", "external_query.inner", &s.Variant, s.Canonical))
	}
	if !reflect.DeepEqual(ids, []string{"query/Lookup/variant/Yg#inner", "query/Lookup#inner", "query/Lookup/variant/MA#inner"}) || TargetID("Update", "write", nil, false) != "write/Update" || TargetID("Lookup", "", nil, false) != "query/Lookup" {
		t.Fatal(ids)
	}
	got[0].Variant.PresentParams[0] = "changed"
	got[0].Variant.ChoiceAssignments["order"] = "changed"
	got[0].Params[1].Choices["a"] = "changed"
	if variants[0].PresentParams[0] != "b" || variants[0].ChoiceAssignments["order"] != "b" || params[2].Choices["a"] != "A" || got[1].Params[1].Choices["a"] != "A" {
		t.Fatal("shared mutable shape")
	}
}
