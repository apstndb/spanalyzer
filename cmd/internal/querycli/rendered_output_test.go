package querycli

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/goccy/go-yaml"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestRenderedPlanFlags(t *testing.T) {
	for _, args := range [][]string{{}, {"--output", "markdown"}, {"--output", "yaml"}, {"--summary", "--output", "json"}} {
		var out bytes.Buffer
		err := runPlanReport("report", append([]string{"--include-rendered-tree"}, args...), &out, &out)
		if err == nil || !strings.Contains(err.Error(), "--include-rendered-tree requires") || out.Len() != 0 {
			t.Errorf("args=%v, error=%v, out=%d", args, err, out.Len())
		}
	}
}

func TestRenderedProfileComparison(t *testing.T) {
	d := t.TempDir()
	a, b := filepath.Join(d, "a.json"), filepath.Join(d, "b.json")
	manifest := filepath.Join(d, "batch.json")
	writeTestFile(t, manifest, `{"version":"v1alpha1","pairs":[{"baseline":"a.json","candidate":"b.json"}]}`)
	raw := strings.Replace(exampleProfile, `"scanned_rows":{"total":"4"}`, `"rows":{"total":"3"},"execution_summary":{"num_executions":"1"},"cpu_time":{"total":"123","unit":"usecs"},"latency":{"total":"9","unit":"msecs"}`, 1)
	raw = strings.Replace(raw, `"rows_scanned":"4"`, `"rows_scanned":"4","cpu_time":"1.23 msecs","elapsed_time":"6.7 msecs"`, 1)
	raw = strings.Replace(raw, `"scan_target":"T"`, `"scan_target":"T","predicate":"secret-selector","other":"OtherSecret"`, 1)
	// This saved fragment starts at index 1. Keep that ID in the metrics.
	writeTestFile(t, a, raw)
	writeTestFile(t, b, strings.Replace(raw, `"total":"123"`, `"total":"456"`, 1))
	for _, args := range [][]string{{"--baseline", a, "--candidate", b}, {"--batch", manifest}} {
		var before, out bytes.Buffer
		if err := runProfileCompare("compare", args, &before, &before); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(before.String(), "rendered_tree") {
			t.Fatal("default expanded the report")
		}
		if err := runProfileCompare("compare", append(args, "--include-rendered-tree"), &out, &out); err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"private-a", "SELECT V", "secret-selector", "OtherSecret", "\"17\""} {
			if strings.Contains(out.String(), secret) {
				t.Errorf("rendered %q", secret)
			}
		}
		var doc map[string]any
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		pair := doc
		if args[0] == "--batch" {
			pair = doc["comparisons"].([]any)[0].(map[string]any)
		}
		for side, cpu := range map[string]string{"baseline": "123 usecs", "candidate": "456 usecs"} {
			metrics := pair[side].(map[string]any)
			tree, _ := metrics["rendered_tree"].(string)
			for _, want := range []string{"ID 0 = plan node 1", "Scan", "Rows", "Exec.", "Total Latency", "CPU", cpu, "6.7 msecs", "1.23 msecs"} {
				if !strings.Contains(tree, want) {
					t.Errorf("%s missing %s: %s", side, want, tree)
				}
			}
			delete(metrics, "rendered_tree")
		}
		var defaults map[string]any
		if err := json.Unmarshal(before.Bytes(), &defaults); err != nil {
			t.Fatal(err)
		}
		first, _ := json.Marshal(defaults)
		second, _ := json.Marshal(doc)
		if !bytes.Equal(first, second) {
			t.Fatal("comparison changed when rendering")
		}
	}
	writeTestFile(t, b, strings.Replace(raw, "private-b", "different", 1))
	var out bytes.Buffer
	if err := runProfileCompare("compare", []string{"--baseline", a, "--candidate", b, "--include-rendered-tree"}, &out, &bytes.Buffer{}); err == nil || out.Len() != 0 {
		t.Fatal("rendered non-equivalent results")
	}
}

func TestRenderedProfileProjection(t *testing.T) {
	stats := new(spannerpb.ResultSetStats)
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal([]byte(observedProfileFixture), stats); err != nil {
		t.Fatal(err)
	}
	// The fixture's last, unknown node normally has no parent.
	stats.QueryPlan.PlanNodes = stats.QueryPlan.PlanNodes[:6]
	copy := proto.Clone(stats)
	text, err := renderProfileTree(stats)
	if err != nil || strings.Contains(text, "Canary") || !strings.Contains(text, "($Key = ?)") || !proto.Equal(copy, stats) {
		t.Fatalf("rendered projection %q, %v", text, err)
	}
	if strings.Contains(text, "ID 0 CPU") || strings.Contains(text, "Query elapsed") {
		t.Fatal("invented timing")
	}
	stats.QueryPlan.PlanNodes[0].ChildLinks[0].ChildIndex = 0
	if _, err := renderProfileTree(stats); err == nil {
		t.Fatal("accepted a cycle")
	}
}

func TestRenderedProfileTreeExpansionBound(t *testing.T) {
	// A small DAG can expand into a very large text tree.
	var nodes []*spannerpb.PlanNode
	for i := int32(0); i < 16; i++ {
		n := &spannerpb.PlanNode{Index: i, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Union All"}
		if i < 15 {
			n.ChildLinks = []*spannerpb.PlanNode_ChildLink{{ChildIndex: i + 1}, {ChildIndex: i + 1}}
		}
		nodes = append(nodes, n)
	}
	stats := &spannerpb.ResultSetStats{QueryPlan: &spannerpb.QueryPlan{PlanNodes: nodes}}
	if _, err := renderProfileTree(stats); !errors.Is(err, errTreeLimit) {
		t.Errorf("shared plan: %v", err)
	}
}

func TestRenderedTreeDefaultYAML(t *testing.T) {
	q := planReportQuery{Name: "List"}
	for _, marshal := range []func(any) ([]byte, error){marshalYAMLViaJSON, yaml.Marshal} {
		data, err := marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"rendered_tree", "renderedtree", "variant_label", "variantlabel"} {
			if strings.Contains(string(data), key) {
				t.Fatalf("unexpected %s in %s", key, data)
			}
		}
	}
}

func TestRenderedProfileDisconnected(t *testing.T) {
	for _, loop := range []bool{false, true} {
		other := &spannerpb.PlanNode{Index: 1, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan"}
		if loop {
			other.ChildLinks = []*spannerpb.PlanNode_ChildLink{{ChildIndex: 1}}
		}
		stats := &spannerpb.ResultSetStats{QueryPlan: &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{
			{Index: 0, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan"}, other,
		}}}
		if tree, err := renderProfileTree(stats); err == nil || tree != "" {
			t.Fatalf("disconnected graph, loop=%t: %q (%v)", loop, tree, err)
		}
	}
}
