package plan

import "cloud.google.com/go/spanner/apiv1/spannerpb"

// referenceProvenance answers whether a variable referenced by a scan's seek
// condition is produced upstream of that scan. The answer is positive only
// when it is proven; every ambiguity yields false so that callers keep the
// conjunct unknown.
// applyOperators and subqueryBoundaries are the observed node names; others
// are not trusted until a captured plan shows them.
var (
	applyOperators     = map[string]bool{"Cross Apply": true, "Distributed Cross Apply": true}
	subqueryBoundaries = map[string]bool{"Array Subquery": true}
)

type variableDefinition struct{ node, child int32 }

type referenceProvenance struct {
	nodes map[int32]*spannerpb.PlanNode
	// producers maps a variable to every child link that defines it, as
	// (defining node, defined child) pairs.
	producers map[string][]variableDefinition
	// parents maps a node to its distinct parent nodes.
	parents map[int32][]int32
}

func newReferenceProvenance(nodes []*spannerpb.PlanNode, byIndex map[int32]*spannerpb.PlanNode) referenceProvenance {
	p := referenceProvenance{nodes: byIndex, producers: map[string][]variableDefinition{}, parents: map[int32][]int32{}}
	for _, node := range nodes {
		seenChild := map[int32]bool{}
		for _, link := range node.GetChildLinks() {
			if link.GetVariable() != "" {
				p.producers[link.GetVariable()] = append(p.producers[link.GetVariable()], variableDefinition{node.GetIndex(), link.GetChildIndex()})
			}
			if child := link.GetChildIndex(); !seenChild[child] {
				seenChild[child] = true
				p.parents[child] = append(p.parents[child], node.GetIndex())
			}
		}
	}
	return p
}

// upstreamOf reports whether variable has exactly one producer, defined by a
// link to an existing scalar child of a relational node, and that producer
// feeds scan through a directional edge: at their lowest common ancestor, the
// producer lies under an untyped relational input link, and the scan lies
// under later links that are all either Map links of an apply operator or an
// Array Subquery whose relational child leads to the scan. Both ancestor
// chains must be unique.
//
// This deliberately recognizes only the shapes observed in captured plans
// (Cross Apply and Distributed Cross Apply Map children, including batched
// inputs, and Array Subquery children of the operator that consumes the outer
// row). A variable with no producer (a lost binding), several producers,
// a producer inside or above the scan, or a producer in a sibling subtree
// that is not an input is not upstream.
func (p referenceProvenance) upstreamOf(variable string, scan int32) bool {
	producers := p.producers[variable]
	if len(producers) != 1 {
		return false
	}
	producer := producers[0].node
	if defined := p.nodes[producers[0].child]; defined == nil || defined.GetKind() != spannerpb.PlanNode_SCALAR {
		return false
	}
	if producer == scan || p.nodes[producer].GetKind() != spannerpb.PlanNode_RELATIONAL {
		return false
	}
	scanChain, ok := p.ancestors(scan)
	if !ok {
		return false
	}
	producerChain, ok := p.ancestors(producer)
	if !ok {
		return false
	}
	onScanChain := make(map[int32]int, len(scanChain))
	for i, node := range scanChain {
		onScanChain[node] = i
	}
	for i, node := range producerChain {
		j, ok := onScanChain[node]
		if !ok {
			// The producer side must be relational down to the producer.
			if p.nodes[node].GetKind() != spannerpb.PlanNode_RELATIONAL {
				return false
			}
			continue
		}
		// node is the lowest common ancestor. It must be a strict ancestor of
		// both, so that neither node contains the other.
		if i == 0 || j == 0 {
			return false
		}
		// The scan side's grandchild is checked for a subquery boundary;
		// j >= 1 so scanChain[j-1] exists, and scanChain[j-2] exists when
		// scanChain[j-1] is not the scan itself.
		var below int32 = -1
		if j >= 2 {
			below = scanChain[j-2]
		}
		return p.directional(node, producerChain[i-1], scanChain[j-1], below)
	}
	return false
}

func (p referenceProvenance) directional(ancestor, producerSide, scanSide, belowScanSide int32) bool {
	apply := applyOperators[p.nodes[ancestor].GetDisplayName()]
	scanNode := p.nodes[scanSide]
	subquery := scanNode.GetKind() == spannerpb.PlanNode_SCALAR && subqueryBoundaries[scanNode.GetDisplayName()] &&
		belowScanSide >= 0 && p.nodes[belowScanSide].GetKind() == spannerpb.PlanNode_RELATIONAL
	inputPosition, scanPositions := -1, 0
	for position, link := range p.nodes[ancestor].GetChildLinks() {
		switch link.GetChildIndex() {
		case producerSide:
			if inputPosition >= 0 || link.GetType() != "" || p.nodes[producerSide].GetKind() != spannerpb.PlanNode_RELATIONAL {
				return false
			}
			inputPosition = position
		case scanSide:
			if inputPosition < 0 {
				return false
			}
			if (!apply || link.GetType() != "Map") && !subquery {
				return false
			}
			scanPositions++
		}
	}
	return inputPosition >= 0 && scanPositions > 0
}

// ancestors returns node followed by its ancestors up to the root. It fails
// when any node on the chain has more than one distinct parent, when a link
// is dangling, or on a cycle.
func (p referenceProvenance) ancestors(node int32) ([]int32, bool) {
	chain := []int32{node}
	seen := map[int32]bool{node: true}
	for {
		if p.nodes[node] == nil {
			return nil, false
		}
		parents := p.parents[node]
		switch len(parents) {
		case 0:
			return chain, true
		case 1:
		default:
			return nil, false
		}
		node = parents[0]
		if seen[node] {
			return nil, false
		}
		seen[node] = true
		chain = append(chain, node)
	}
}
