package querycli

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spannerplan/plantree/reference"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const maxRenderedNodes = 4096

var errTreeLimit = errors.New("PROFILE tree exceeds rendering limits")

// Render only the observation projection. The original metadata, scalar
// descriptions and query text can all contain values from the application.
func renderProfileTree(stats *spannerpb.ResultSetStats) (string, error) {
	if len(stats.GetQueryPlan().GetPlanNodes()) > maxRenderedNodes || proto.Size(stats.GetQueryPlan()) > maxObservationBytes {
		return "", errTreeLimit
	}
	projected, err := projectObservation(stats)
	if err != nil {
		return "", errInvalidObservedPlan
	}
	nodes := projected.GetQueryPlan().GetPlanNodes()
	var notes strings.Builder
	if err := prepareRenderNodes(nodes, &notes); err != nil {
		return "", err
	}
	for i, n := range nodes {
		// The renderer expects string-valued counters. Convert only the
		// private projection, preserving explicit zero and absent metrics.
		fields := n.GetExecutionStats().GetFields()
		for _, m := range fields {
			for k, v := range m.GetStructValue().GetFields() {
				if x, ok := v.GetKind().(*structpb.Value_NumberValue); ok {
					m.GetStructValue().Fields[k] = structpb.NewStringValue(strconv.FormatFloat(x.NumberValue, 'g', -1, 64))
				}
			}
		}
		// RenderModeProfile exposes latency, executions and rows. Add the
		// CPU totals separately, keyed by the same node IDs.
		cpu := fields["cpu_time"].GetStructValue().GetFields()
		if total := cpu["total"].GetStringValue(); total != "" {
			fmt.Fprintf(&notes, "\nID %d CPU %s", i, strings.TrimSpace(total+" "+cpu["unit"].GetStringValue()))
		}
	}
	query := projected.GetQueryStats().GetFields()
	for _, m := range []struct{ key, label string }{{"cpu_time", "Query CPU"}, {"elapsed_time", "Query elapsed"}} {
		if v := query[m.key]; v != nil {
			fmt.Fprintf(&notes, "\n%s %v", m.label, v.AsInterface())
		}
	}
	tree, err := reference.RenderTreeTable(nodes, reference.RenderModeProfile, reference.FormatCurrent, 0)
	if err != nil || strings.TrimSpace(tree) == "" {
		return "", errors.New("cannot render projected PROFILE tree")
	}
	return strings.TrimRight(tree, "\n") + notes.String(), nil
}

// A saved capture can have sparse IDs. spannerplan needs zero-based
// positions. Renumber the validated, private copy and show the original
// IDs wherever they differ. Refuse disconnected graphs and bound work
// before expanding shared children into a text tree. projectObservation
// has already checked every component for cycles and dangling links.
// In an acyclic graph one root implies that every node is reachable.
func prepareRenderNodes(nodes []*spannerpb.PlanNode, notes *strings.Builder) error {
	parents := make(map[int32]bool, len(nodes))
	for _, n := range nodes {
		for _, edge := range n.ChildLinks {
			parents[edge.ChildIndex] = true
		}
	}
	root := -1
	for i, n := range nodes {
		if !parents[n.Index] {
			if root != -1 {
				return errors.New("PROFILE tree has multiple roots")
			}
			root = i
		}
	}
	if root < 0 {
		return errInvalidObservedPlan
	}
	nodes[0], nodes[root] = nodes[root], nodes[0]
	index := make(map[int32]int32, len(nodes))
	for i, n := range nodes {
		index[n.Index] = int32(i)
		if n.Index != int32(i) {
			fmt.Fprintf(notes, "\nID %d = plan node %d", i, n.Index)
		}
		n.Index = int32(i)
	}
	for _, n := range nodes {
		for _, edge := range n.ChildLinks {
			edge.ChildIndex = index[edge.ChildIndex]
		}
	}
	// Bound formatted table padding as well as tree expansion. One very
	// wide field would otherwise pad every row to the same width.
	remaining, bytes := maxRenderedNodes, maxObservationBytes
	widest := 0
	var check func(int32, int) bool
	check = func(i int32, depth int) bool {
		remaining--
		if remaining < 0 || depth > 256 {
			return false
		}
		n := nodes[i]
		size := proto.Size(n)
		widest = max(widest, size)
		bytes -= size
		if bytes < 0 {
			return false
		}
		for _, edge := range n.ChildLinks {
			if !check(edge.ChildIndex, depth+1) {
				return false
			}
		}
		return true
	}
	if !check(0, 0) || widest*(maxRenderedNodes-remaining) > 4*maxObservationBytes {
		return errTreeLimit
	}
	return nil
}
