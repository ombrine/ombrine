package textgrid

import "browser/dom"

// maxFlatNodes bounds the nodes walkFlat visits.
const maxFlatNodes = 4 << 20

// walkFlat visits root and its descendants in flat-tree order (what is
// rendered: a shadow host's shadow tree instead of its children, a slot's
// assigned nodes instead of its fallback), as dom.Node.Walk does for the
// node tree: if fn returns false the node's children are skipped. It is
// iterative and visits at most maxFlatNodes nodes.
func walkFlat(root *dom.Node, fn func(*dom.Node) bool) {
	if root == nil {
		return
	}
	stack := []*dom.Node{root}
	var kids []*dom.Node
	for k := 0; len(stack) > 0 && k < maxFlatNodes; k++ {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !fn(n) {
			continue
		}
		kids = kids[:0]
		if n.ShadowRoot() != nil || n.HasAssignedNodes() && n.IsSlot() {
			for c := range dom.FlatTreeChildren(n) {
				kids = append(kids, c)
			}
		} else {
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				kids = append(kids, c)
			}
		}
		for i := len(kids) - 1; i >= 0; i-- {
			stack = append(stack, kids[i])
		}
	}
}
