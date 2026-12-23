package style

import (
	"browser/css"
	"browser/dom"
)

// containerHost implements css.ContainerHost for a Resolver: the flat-tree
// parent (StyleParent), cached ancestor styles and the container sizes
// recorded by layout with SetContainerSizes.
type containerHost Resolver

func (h *containerHost) ContainerParent(e css.Element) css.Element {
	n := Node(e)
	if n == nil {
		return nil
	}
	p := n.StyleParent()
	if p == nil || p.Type != dom.ElementNode {
		return nil
	}
	return Element(p)
}

// ContainerStyle returns only cached styles: computing here would reenter
// the css.Engine. Ancestors are always computed (and cached) before their
// descendants, and an element before its pseudo-elements.
func (h *containerHost) ContainerStyle(e css.Element) *css.ComputedStyle {
	n := Node(e)
	if n == nil {
		return nil
	}
	return h.cache[n]
}

func (h *containerHost) ContainerSize(e css.Element) (float64, float64, bool) {
	n := Node(e)
	if n == nil {
		return 0, 0, false
	}
	s, ok := h.containerSizes[n]
	return s[0], s[1], ok
}

// SetContainerSizes records the content-box sizes of the query containers
// (elements with container-type size / inline-size) after a layout pass.
// It reports whether styles must be recomputed and the document laid out
// again: a size changed (or a container appeared or went away) and the
// styles computed so far depended on container queries. In that case the
// cached styles that can depend on the changed containers (their
// descendants' and their pseudo-elements') are already dropped.
func (r *Resolver) SetContainerSizes(sizes map[*dom.Node][2]float64) bool {
	var changed []*dom.Node
	for n, s := range sizes {
		if o, ok := r.containerSizes[n]; !ok || o != s {
			changed = append(changed, n)
		}
	}
	for n := range r.containerSizes {
		if _, ok := sizes[n]; !ok {
			changed = append(changed, n)
		}
	}
	r.containerSizes = sizes
	// once styles depended on container queries, cached styles may too:
	// the flag stays set for the life of the resolver
	used, _ := r.Engine.UsesContainerQueries()
	r.Engine.ResetContainerState()
	r.containerDeps = r.containerDeps || used
	if len(changed) == 0 || !r.containerDeps {
		return false
	}
	// Only styles below a changed container can query it (a pseudo-element
	// can query its originating element). Dropping just those keeps the
	// rest of a large page cached across the extra layout pass.
	for _, n := range changed {
		if !r.dropContainerDeps(n) {
			r.InvalidateStyles()
			break
		}
	}
	return true
}

// dropContainerDeps drops the cached styles that can depend on the size
// of container n: its pseudo-elements' and its flat-tree descendants'
// (shadow-including descendants plus, through <slot>s, the assigned nodes
// and their subtrees). It returns false past its work bound: the caller
// drops everything.
func (r *Resolver) dropContainerDeps(n *dom.Node) bool {
	if _, ok := r.pseudo[n]; ok {
		delete(r.pseudo, n)
		r.layoutChanged()
		r.noteChanged(n)
	}
	if _, ok := r.cache[n]; !ok {
		// uncached: so are its flat-tree descendants (style() caches
		// top-down)
		return true
	}
	var work []*dom.Node
	addSlot := func(s *dom.Node) {
		work = append(work, s.AssignedNodes()...)
	}
	if sr := n.ShadowRoot(); sr != nil {
		work = append(work, sr)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		work = append(work, c)
	}
	if n.LocalName == "slot" && n.Namespace == dom.NamespaceHTML {
		addSlot(n)
	}
	steps := 0
	dropped := false
	for len(work) > 0 {
		root := work[len(work)-1]
		work = work[:len(work)-1]
		if root.Type == dom.ElementNode {
			if _, ok := r.cache[root]; !ok {
				continue
			}
		} else if root.Type != dom.DocumentFragmentNode {
			continue
		}
		root.WalkShadowIncluding(func(x *dom.Node) bool {
			if steps++; steps > maxContainerDrop {
				return false
			}
			if x.Type != dom.ElementNode {
				return x.Type == dom.DocumentFragmentNode
			}
			cs, ok := r.cache[x]
			if !ok {
				return false
			}
			r.notePrev(x, cs) // an equal new style keeps this pointer (prev)
			delete(r.cache, x)
			delete(r.pseudo, x)
			r.noteChanged(x)
			dropped = true
			if x.LocalName == "slot" && x.Namespace == dom.NamespaceHTML {
				addSlot(x)
			}
			return true
		})
		if steps > maxContainerDrop || len(work) > maxContainerDrop {
			return false
		}
	}
	if dropped {
		r.layoutChanged()
	}
	return true
}

// maxContainerDrop bounds the walk of dropContainerDeps (every element
// is visited once while cached, slots included, so the bound only guards
// against pathological trees).
const maxContainerDrop = 1 << 20

// ContainerSizes returns the sizes recorded by the latest SetContainerSizes
// (read-only).
func (r *Resolver) ContainerSizes() map[*dom.Node][2]float64 { return r.containerSizes }
