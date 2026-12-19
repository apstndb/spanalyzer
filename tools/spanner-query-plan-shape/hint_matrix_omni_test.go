//go:build integration && omni

package main

import (
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
)

func TestIntegrationHintMatrixOnOmni(t *testing.T) {
	ddls, err := loadDDLs("hint_matrix", nil)
	if err != nil {
		t.Fatal(err)
	}
	clients := openOmniClients(t, ddls)
	cases := queryCasesByLabel(t, hintMatrixQueries)
	analyze := func(t *testing.T, label string) *spannerpb.QueryPlan {
		t.Helper()
		query, ok := cases["hint-matrix/"+label]
		if !ok {
			t.Fatalf("missing probe %s", label)
		}
		query.SQL = withOptimizerVersionStatementHint(query.SQL, 9)
		plan, err := analyzePlan(t.Context(), clients.Client, query)
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}

	for _, scope := range []string{"statement", "table"} {
		label := scope + "/scan_method_batch_no_columnar"
		t.Run(label, func(t *testing.T) {
			plan := analyze(t, label)
			if got := countPlanNodesWithMetadata(plan, "Scan", map[string]string{
				"scan_method": "Batch", "scan_format": "Row",
			}); got != 1 {
				t.Errorf("got %d Batch scans with Row format, want 1", got)
			}
		})
	}

	// Assert only the _BASE_TABLE cases. The matrix also records the optimizer's
	// choices without a statement hint, which can vary across runs.
	const table, index = "Singers", "SingersByLastName"
	for _, tc := range []struct{ label, left, right string }{
		{"left_default/right_default", table, table},
		{"left_default/right_index", table, index},
		{"left_index/right_default", index, table},
		{"left_index/right_index", index, index},
	} {
		label := "force_index/base_table/" + tc.label
		t.Run(label, func(t *testing.T) {
			plan := analyze(t, label)
			nodes := compactTreeNodesByIndex(plan)
			var left, right []string
			for _, node := range plan.GetPlanNodes() {
				if node.GetDisplayName() != "Scan" {
					continue
				}
				target := node.GetMetadata().GetFields()["scan_target"].GetStringValue()
				if target != table && target != index {
					continue
				}
				// Join reordering can swap the scans. Only a projects FirstName,
				// which is available from both the table and the covering index.
				projectsFirstName := false
				for _, link := range node.GetChildLinks() {
					child := nodes[link.GetChildIndex()]
					if child.GetDisplayName() == "Reference" && child.GetShortRepresentation().GetDescription() == "FirstName" {
						projectsFirstName = true
						break
					}
				}
				if projectsFirstName {
					left = append(left, target)
				} else {
					right = append(right, target)
				}
			}
			if len(left) != 1 || left[0] != tc.left || len(right) != 1 || right[0] != tc.right {
				t.Errorf("scan targets a=%v b=%v, want a=%s b=%s", left, right, tc.left, tc.right)
			}
		})
	}
}
