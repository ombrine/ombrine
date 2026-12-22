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
	for n, b := range t.boxOf {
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
		sizes[n] = [2]float64{b.contentW(), b.contentH()}
	}
	return t.r.SetContainerSizes(sizes)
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
