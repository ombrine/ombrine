package layout

import (
	"browser/css"
	"browser/dom"
)

// Container queries (css-conditional-5) need container sizes, which only
// layout knows, while the styles of a container's descendants depend on
// them. Chromium interleaves style and layout at each container; here the
// whole document is laid out, the content-box sizes of the query
// containers are handed to the style resolver, and when one changed (and
// styles depended on container queries) the styles are recomputed and the
// document laid out again. Container sizes persist in the resolver, so a
// re-render with unchanged sizes needs a single pass. Nested containers
// whose size depends on an outer container's query results converge one
// nesting level per pass.

// maxContainerPasses bounds the extra layout passes for container queries
// (also stops oscillation, e.g. a query that changes its container's size).
const maxContainerPasses = 4

// containerPass records the container sizes of the current layout and
// reports whether the document must be laid out again.
func (t *Tree) containerPass() bool {
	if t.r == nil || t.buildRoot != nil {
		return false
	}
	var sizes map[*dom.Node][2]float64
	rot := map[*Box]bool{}
	// the principal boxes of size containers (subStats records which
	// subtrees hold any)
	var list []*Box
	walkBoxes(t.Root, func(b *Box) bool {
		if b.nsub > 0 && b.sflags&subContainer == 0 {
			return false
		}
		if n := b.Node; n != nil && b.pseudo == css.PseudoNone && t.boxOf[n] == b {
			list = append(list, b)
		}
		return true
	})
	for _, b := range list {
		n := b.Node
		cs := b.Style
		if cs == nil || (cs.ContainerType != css.ContainerTypeSize && cs.ContainerType != css.ContainerTypeInlineSize) {
			continue
		}
		if b.kind == kindInline || b.kind == kindText {
			continue // containment does not apply to non-atomic inlines
		}
		if sizes == nil {
			sizes = map[*dom.Node][2]float64{}
		}
		// sizes are physical (the style side maps them onto the
		// container's own writing mode); descendants of a vertical root
		// are laid out in its rotated logical space
		var sz [2]float64
		if rotated(b, rot) {
			sz = [2]float64{b.contentH(), b.contentW()}
		} else {
			sz = [2]float64{b.contentW(), b.contentH()}
		}
		if cs.ContainerType == css.ContainerTypeInlineSize {
			// queries cannot test the block size of an inline-size
			// container: recording it would restyle every descendant
			// whenever content changes its height (a page-wide container
			// on <html> or <body> restyled the whole document per frame)
			// (the resolver's style: boxes inside a vertical root carry a
			// rotated, horizontal copy; sz is physical)
			wm := cs.WritingMode
			if rs := t.r.Style(n); rs != nil {
				wm = rs.WritingMode
			}
			if wm == css.WritingModeHorizontalTb {
				sz[1] = 0
			} else {
				sz[0] = 0
			}
		}
		sizes[n] = sz
	}
	return t.r.SetContainerSizes(sizes)
}

// rotated reports whether b lies in the rotated (logical) coordinate space
// of an odd number of enclosing vertical roots (vertical.go), so its W is
// a physical height. memo makes a pass over all boxes linear in the tree.
func rotated(b *Box, memo map[*Box]bool) bool {
	var path []*Box
	r := false
	for x := b; x != nil; x = x.Parent {
		if v, ok := memo[x]; ok {
			r = v
			break
		}
		path = append(path, x)
	}
	// path[i] is rotated when its parent is, toggled by a vertical root parent
	for i := len(path) - 1; i >= 0; i-- {
		x := path[i]
		if p := x.Parent; p != nil {
			if i+1 < len(path) {
				r = memo[p]
			}
			if p.vert != vertNone {
				r = !r
			}
		} else {
			r = false
		}
		memo[x] = r
	}
	return memo[b]
}

// inlineSizeContained reports whether b has size or inline-size containment
// on its (horizontal) inline axis, from container-type or contain, so its
// min/max-content inline size ignores its content. Not applied to inline,
// table, replaced or vertical boxes.
func inlineSizeContained(b *Box) bool {
	cs := b.Style
	if cs == nil || cs.WritingMode != css.WritingModeHorizontalTb {
		return false
	}
	switch b.kind {
	case kindBlock, kindFlex, kindGrid:
	default:
		return false
	}
	if cs.ContainerType == css.ContainerTypeSize || cs.ContainerType == css.ContainerTypeInlineSize {
		return true
	}
	return cs.Contain&(css.ContainSize|css.ContainInlineSize) != 0
}
