package layout

import (
	"math"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
	"browser/layout/fc"
)

// computeOverflow computes the scrollable overflow of every box, the scroll
// sizes of scroll containers and the document size.
func (t *Tree) computeOverflow() {
	root := t.Root
	if root == nil {
		t.docW, t.docH = t.vp.W, t.vp.H
		return
	}
	ov := overflowOf(root, 0)
	cvw, cvh := t.clientVP()
	t.docW = math.Max(cvw, root.X+ov.x1)
	if root.Style.Direction == css.DirectionRtl && root.vert == vertNone {
		// an RTL viewport scrolls towards the left: overflow past its
		// right (start) edge is unreachable, not scrollable (TODO: left
		// overflow, negative scroll offsets)
		t.docW = cvw
	}
	t.docH = math.Max(cvh, root.Y+ov.y1)
	t.docW = math.Min(t.docW, fc.MaxSize)
	t.docH = math.Min(t.docH, fc.MaxSize)
	t.clampViewportScroll()
}

// overflowOf returns the overflow rect of b (relative to its border-box
// origin) as seen by its parent and records scroll sizes.
func overflowOf(b *Box, depth int) geom4 {
	own := geom4{0, 0, b.W, b.H}
	if b.kind == kindInline || b.kind == kindText {
		own = geom4{}
	}
	if depth > maxBoxDepth+64 {
		b.ovfl = own
		return own
	}
	var content geom4
	for _, c := range b.Kids {
		if c.fixed && absCB(c) == nil {
			// fixed boxes scroll with the viewport, not the document, but
			// their own (scroll) overflow is still needed
			overflowOf(c, depth+1)
			continue
		}
		co := overflowOf(c, depth+1)
		if co.empty() {
			continue
		}
		if hasTransform(c.Style) && c.kind != kindInline && c.kind != kindText {
			m := localTransform(c)
			r := m.TransformRect(geom.Rect{Min: geom.Pt(co.x0, co.y0), Max: geom.Pt(co.x1, co.y1)})
			co = geom4{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y}
		}
		content = content.union(geom4{co.x0 + c.X, co.y0 + c.Y, co.x1 + c.X, co.y1 + c.Y})
	}
	if b.marker != nil {
		m := b.marker
		content = content.union(geom4{m.X, m.Y, m.X + m.W, m.Y + m.H})
	}
	for _, ln := range b.lines {
		for _, fr := range ln.frags {
			if fr.kind == fragText || fr.kind == fragBox {
				content = content.union(geom4{fr.x, fr.y, fr.x + fr.w, fr.y + fr.h})
			}
		}
		if ln.hasContent && !content.empty() {
			// line boxes (including the strut below the baseline) take
			// part in the scrollable overflow's block extent
			content.y0 = math.Min(content.y0, ln.y)
			content.y1 = math.Max(content.y1, ln.y+ln.h)
		}
		if ln.ellX1 > ln.x {
			// text-overflow only changes painting: the truncated content
			// still counts as scrollable overflow
			content = content.union(geom4{ln.x, ln.y, ln.ellX1, ln.y + ln.h})
		}
	}
	if b.vert != vertNone && !content.empty() {
		r := b.vmat.TransformRect(geom.Rect{Min: geom.Pt(content.x0, content.y0), Max: geom.Pt(content.x1, content.y1)})
		content = geom4{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y}
	}
	if b.isScrollContainer() && b.Parent != nil {
		// scrollable area: content plus the end padding, from the padding
		// box origin
		px, py := b.border.Left, b.border.Top
		cw, ch := b.clientSize()
		sw, sh := cw, ch
		if !content.empty() {
			sw = math.Max(sw, content.x1-px+b.padding.Right-b.sbW)
			sh = math.Max(sh, content.y1-py+b.padding.Bottom-b.sbH)
		}
		b.scrollW, b.scrollH = clampf(sw), clampf(sh)
		b.clampScroll()
		b.ovfl = own
		return own
	}
	if b.clipsOverflow() && b.Parent != nil {
		// overflow: clip is not a scroll container, but its scroll size
		// (scrollWidth/Height) still covers the clipped content
		cw, ch := b.clientSize()
		sw, sh := cw, ch
		if !content.empty() {
			sw = math.Max(sw, content.x1-b.border.Left+b.padding.Right)
			sh = math.Max(sh, content.y1-b.border.Top+b.padding.Bottom)
		}
		b.scrollW, b.scrollH = clampf(sw), clampf(sh)
		cs := b.Style
		if cs.OverflowX != css.OverflowVisible {
			content.x0, content.x1 = math.Max(content.x0, 0), math.Min(content.x1, b.W)
		}
		if cs.OverflowY != css.OverflowVisible {
			content.y0, content.y1 = math.Max(content.y0, 0), math.Min(content.y1, b.H)
		}
	}
	b.ovfl = own.union(content)
	return b.ovfl
}

// localTransform returns c's transform in its own border-box coordinates.
func localTransform(c *Box) geom.Matrix {
	cs := c.Style
	w, h := c.W, c.H
	ox := fc.LengthOr(cs.TransformOrigin.X, w, w/2)
	oy := fc.LengthOr(cs.TransformOrigin.Y, h, h/2)
	m := cs.EffectiveTransform().Matrix(w, h)
	if !finite(m.A) || !finite(m.B) || !finite(m.C) || !finite(m.D) || !finite(m.E) || !finite(m.F) {
		return geom.Identity
	}
	return geom.Translate(ox, oy).Mul(m).Mul(geom.Translate(-ox, -oy))
}

// clientSize returns the padding box size without scrollbar gutters.
func (b *Box) clientSize() (float64, float64) {
	return math.Max(0, b.W-b.border.H()-b.sbW), math.Max(0, b.H-b.border.V()-b.sbH)
}

// clientVP returns the viewport size without the viewport scrollbar.
func (t *Tree) clientVP() (float64, float64) {
	return math.Max(0, t.vp.W-t.vsb), t.vp.H
}

func (b *Box) clampScroll() {
	cw, ch := b.clientSize()
	maxX := math.Max(0, b.scrollW-cw)
	maxY := math.Max(0, b.scrollH-ch)
	b.scrollX = clampRange(b.scrollX, 0, maxX)
	b.scrollY = clampRange(b.scrollY, 0, maxY)
	if b.Style.OverflowX == css.OverflowClip || b.Style.OverflowX == css.OverflowVisible {
		b.scrollX = 0
	}
	if b.Style.OverflowY == css.OverflowClip || b.Style.OverflowY == css.OverflowVisible {
		b.scrollY = 0
	}
}

func clampRange(v, lo, hi float64) float64 {
	if !(v > lo) {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (t *Tree) clampViewportScroll() {
	cvw, cvh := t.clientVP()
	t.scrollX = clampRange(t.scrollX, 0, math.Max(0, t.docW-cvw))
	t.scrollY = clampRange(t.scrollY, 0, math.Max(0, t.docH-cvh))
}

// SetScroll sets the scroll offset of element n's scroll container (nil:
// the viewport). Offsets are clamped to the scrollable range. Painting and
// queries pick the new offsets up without a relayout.
func (t *Tree) SetScroll(n *dom.Node, x, y float64) {
	if t == nil {
		return
	}
	b := t.boxOf[n]
	if n == nil || (t.doc != nil && (n == t.doc.DocumentElement() ||
		// quirks mode: body is the scrolling element, unless it is its
		// own scroll container (its overflow was not propagated)
		n == t.doc.Body() && t.doc.Mode == dom.Quirks && (b == nil || !b.isScrollContainer()))) {
		t.scrollX, t.scrollY = x, y
		t.clampViewportScroll()
		return
	}
	if b == nil || !b.isScrollContainer() || b.Parent == nil {
		return
	}
	b.scrollX, b.scrollY = x, y
	b.clampScroll()
}

// IsScrollContainer reports whether n's box is a scroll container of its
// own (false for the root and for a body whose overflow was propagated to
// the viewport).
func (t *Tree) IsScrollContainer(n *dom.Node) bool {
	if t == nil || n == nil {
		return false
	}
	b := t.boxOf[n]
	return b != nil && b.Parent != nil && b.isScrollContainer()
}

// ScrollPosition returns the current scroll offset of n (nil: viewport).
func (t *Tree) ScrollPosition(n *dom.Node) (x, y float64) {
	if t == nil {
		return 0, 0
	}
	if n == nil || (t.doc != nil && n == t.doc.DocumentElement()) {
		return t.scrollX, t.scrollY
	}
	if b := t.boxOf[n]; b != nil {
		return b.scrollX, b.scrollY
	}
	return 0, 0
}

// ScrollInfo returns the scroll size and client size of n (nil: viewport).
func (t *Tree) ScrollInfo(n *dom.Node) (scrollW, scrollH, clientW, clientH float64) {
	if t == nil {
		return
	}
	if n == nil || (t.doc != nil && n == t.doc.DocumentElement()) {
		cvw, cvh := t.clientVP()
		return t.docW, t.docH, cvw, cvh
	}
	b := t.boxOf[n]
	if b == nil || b.kind == kindInline || b.kind == kindText {
		return
	}
	cw, ch := b.clientSize()
	if b.isScrollContainer() && b.Parent != nil {
		return math.Max(b.scrollW, cw), math.Max(b.scrollH, ch), cw, ch
	}
	sw, sh := cw, ch
	if !b.ovfl.empty() {
		sw = math.Max(sw, b.ovfl.x1-b.border.Left)
		sh = math.Max(sh, b.ovfl.y1-b.border.Top)
	}
	if b.clipsOverflow() && b.Parent != nil {
		sw, sh = math.Max(sw, b.scrollW), math.Max(sh, b.scrollH)
	}
	return sw, sh, cw, ch
}

// stickyOffset returns the sticky-position shift of b for the current
// scroll offsets (basic implementation: nearest scroll container or the
// viewport, constrained by the containing block).
func (t *Tree) stickyOffset(b *Box) (float64, float64) {
	cs := b.Style
	var sc *Box
	for p := b.Parent; p != nil; p = p.Parent {
		if p.isScrollContainer() && p.Parent != nil {
			sc = p
			break
		}
	}
	var vx, vy, vw, vh float64
	if sc == nil {
		cvw, cvh := t.clientVP()
		vx, vy, vw, vh = t.scrollX, t.scrollY, cvw, cvh
	} else {
		cw, ch := sc.clientSize()
		vx, vy, vw, vh = sc.ax+sc.border.Left+sc.scrollX, sc.ay+sc.border.Top+sc.scrollY, cw, ch
	}
	x, y := b.ax, b.ay
	if sc != nil {
		// b.ax/ay are unscrolled; the visible rect is expressed in the same
		// (unscrolled) space via the scroll offset added above
	}
	dx, dy := 0.0, 0.0
	p := b.Parent
	if p == nil {
		return 0, 0
	}
	switch b.kind {
	case kindRow, kindRowGroup, kindCell:
		// table-internal boxes: the containing block is the table grid
		// box, so a sticky header row stays for the whole table
		for i := 0; p != nil && p.kind != kindTable && i < 4; i++ {
			p = p.Parent
		}
		if p == nil {
			return 0, 0
		}
	}
	// containing block content box (absolute)
	cbx0, cby0 := p.ax+p.contentX(), p.ay+p.contentY()
	cbx1, cby1 := cbx0+p.contentW(), cby0+p.contentH()
	if p == sc {
		// the scroll container's content area extends over its whole
		// scrollable overflow
		cbx1 = math.Max(cbx1, p.ax+p.border.Left+p.scrollW-p.padding.Right)
		cby1 = math.Max(cby1, p.ay+p.border.Top+p.scrollH-p.padding.Bottom)
	}
	if v, ok := fc.Length(cs.Top, vh); ok {
		if y-b.margin.Top < vy+v {
			dy = vy + v - y
			dy = math.Min(dy, math.Max(0, cby1-(y+b.H+b.margin.Bottom)))
		}
	}
	if v, ok := fc.Length(cs.Bottom, vh); ok && dy == 0 {
		if y+b.H > vy+vh-v {
			dy = vy + vh - v - (y + b.H)
			dy = math.Max(dy, math.Min(0, cby0-(y-b.margin.Top)))
		}
	}
	if v, ok := fc.Length(cs.Left, vw); ok {
		if x < vx+v {
			dx = vx + v - x
			dx = math.Min(dx, math.Max(0, cbx1-(x+b.W+b.margin.Right)))
		}
	}
	if v, ok := fc.Length(cs.Right, vw); ok && dx == 0 {
		if x+b.W > vx+vw-v {
			dx = vx + vw - v - (x + b.W)
			dx = math.Max(dx, math.Min(0, cbx0-(x-b.margin.Left)))
		}
	}
	return dx, dy
}
