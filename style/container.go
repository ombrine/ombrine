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
// computed-style caches are already dropped.
func (r *Resolver) SetContainerSizes(sizes map[*dom.Node][2]float64) bool {
	changed := len(sizes) != len(r.containerSizes)
	if !changed {
		for n, s := range sizes {
			if o, ok := r.containerSizes[n]; !ok || o != s {
				changed = true
				break
			}
		}
	}
	r.containerSizes = sizes
	// once styles depended on container queries, cached styles may too:
	// the flag stays set for the life of the resolver
	used, _ := r.Engine.UsesContainerQueries()
	r.Engine.ResetContainerState()
	r.containerDeps = r.containerDeps || used
	if !changed || !r.containerDeps {
		return false
	}
	r.InvalidateStyles()
	return true
}

// ContainerSizes returns the sizes recorded by the latest SetContainerSizes
// (read-only).
func (r *Resolver) ContainerSizes() map[*dom.Node][2]float64 { return r.containerSizes }
