package engine

import (
	"math"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
	"browser/layout"
	"browser/webapi"
)

// Scrolling a target into view (CSSOM View "scroll a target into view"):
// element.scrollIntoView(), focus(), fragment navigation. Every scroll
// container ancestor of the target is scrolled, innermost first, then the
// viewport, then (same-origin) the embedding documents' containers.
// scroll-margin inflates the target and scroll-padding shrinks each
// scrollport (the viewport's comes from the root element).

// maxScrollIntoViewDepth bounds the ancestor walk (and frame nesting).
const maxScrollIntoViewDepth = 4096

// ScrollIntoView implements webapi.ScrollIntoViewer (scrollIntoView(),
// focus()).
func (h *host) ScrollIntoView(n *dom.Node, o webapi.ScrollIntoViewOptions) {
	h.ds.scrollIntoViewOpts(n, o)
}

// scrollIntoView scrolls n into view as fragment navigation does (block
// start, inline nearest).
func (ds *docState) scrollIntoView(n *dom.Node) {
	ds.scrollIntoViewOpts(n, webapi.ScrollIntoViewOptions{Block: webapi.ScrollAlignStart, Inline: webapi.ScrollAlignNearest})
}

// scrollIntoViewIfNeeded scrolls a keyboard-focused element into view
// (centred when hidden, nearest edge when partly visible).
func (ds *docState) scrollIntoViewIfNeeded(n *dom.Node) {
	ds.scrollIntoViewOpts(n, webapi.ScrollIntoViewOptions{Block: webapi.ScrollAlignCenterIfNeeded, Inline: webapi.ScrollAlignCenterIfNeeded})
}

func (ds *docState) scrollIntoViewOpts(n *dom.Node, o webapi.ScrollIntoViewOptions) {
	ds.syncFrameSize(0)
	t := ds.layoutTree()
	if t == nil || n == nil {
		return
	}
	r, ok := t.BorderBox(n)
	if !ok {
		return
	}
	if cs := ds.res.Style(n); cs != nil {
		r = geom.Rect{
			Min: geom.Point{X: r.Min.X - cs.ScrollMarginLeft.ResolvePx(0), Y: r.Min.Y - cs.ScrollMarginTop.ResolvePx(0)},
			Max: geom.Point{X: r.Max.X + cs.ScrollMarginRight.ResolvePx(0), Y: r.Max.Y + cs.ScrollMarginBottom.ResolvePx(0)},
		}
	}
	ds.scrollRectIntoView(n, r, o, 0)
}

// scrollRectIntoView scrolls the scroll containers of from (exclusive of
// from itself unless it is the target) so that r, in document
// coordinates, is aligned as o asks.
func (ds *docState) scrollRectIntoView(from *dom.Node, r geom.Rect, o webapi.ScrollIntoViewOptions, frameDepth int) {
	t := ds.layoutTree()
	if t == nil {
		return
	}
	root, body := ds.doc.DocumentElement(), ds.doc.Body()
	quirks := ds.doc.Mode == dom.Quirks
	// in standards mode the body's overflow goes to the viewport when the
	// root's overflow is visible; the body then is no scroll container
	bodyPropagates := quirks
	if !quirks && root != nil {
		if rcs := ds.res.Style(root); rcs == nil || rcs.OverflowX == css.OverflowVisible && rcs.OverflowY == css.OverflowVisible {
			bodyPropagates = true
		}
	}
	// need says which ancestors contain the boxes walked so far (and so
	// can move them by scrolling): inside an abspos box only positioned
	// ancestors and fixed containing blocks do; inside a fixed box only
	// fixed containing blocks (transform, filter, containment, ...) do,
	// and without one the box is fixed to the viewport. A fixed box's
	// own transform does not change its containing block.
	need := containAny
	first := true
	for n, depth := from, 0; n != nil && depth < maxScrollIntoViewDepth; n, depth = n.FlatTreeParent(), depth+1 {
		if n.Type != dom.ElementNode {
			continue
		}
		cs := ds.res.Style(n)
		if cs == nil {
			continue
		}
		isFrom := first
		first = false
		if n == root {
			break
		}
		if !isFrom && !(n == body && bodyPropagates) && scrollsInto(cs, need) {
			if ds.alignIn(t, n, cs, &r, o) && o.NearestContainer {
				return
			}
		}
		if !isFrom && containsDescendants(cs, need) {
			need = containAny
		}
		switch cs.Position {
		case css.PositionFixed:
			need = containFixed
		case css.PositionAbsolute:
			need = containPositioned
		}
		if need == containFixed && t.AnchoredInDocument(n) {
			// a fixed box anchored in the document scrolls with it
			// (layout anchor positioning): only the viewport moves it
			need = containPositioned
			break
		}
	}
	if need == containFixed {
		// fixed to the viewport: scrolling the viewport cannot move it
		// (nor reveal it), and the frame itself is visible as far as
		// the viewport is
		return
	}
	// the viewport
	_, _, cw, ch := t.ScrollInfo(nil)
	if cw <= 0 || ch <= 0 {
		vp := ds.viewport()
		cw, ch = vp.W, vp.H
	}
	var rcs *css.ComputedStyle
	if root != nil {
		rcs = ds.res.Style(root)
	}
	port := geom.RectXYWH(ds.scrollX, ds.scrollY, cw, ch)
	dx, dy := alignDeltas(r, port, rcs, o)
	vpX, vpY := ds.scrollX, ds.scrollY
	if dx != 0 || dy != 0 {
		vpX, vpY = ds.scrollViewportOpts(ds.scrollX+dx, ds.scrollY+dy, true, true, false, o.Behavior)
	} else if !ds.shouldSmooth(ds.viewportSmoothBehavior(), o.Behavior) {
		ds.cancelSmoothScroll(nil, true)
	}
	// the embedding document (same origin only: a frame does not scroll
	// a cross-origin parent)
	p, el := ds.parent, ds.frameEl
	if p == nil || el == nil || frameDepth >= 16 || !p.org.SameOrigin(ds.org) || !el.IsConnected() {
		return
	}
	fr, ok := p.frameContentRect(el)
	if !ok {
		return
	}
	r = r.Translate(fr.Min.X-vpX, fr.Min.Y-vpY)
	r = r.Intersect(fr)
	if r.Empty() {
		return
	}
	p.scrollRectIntoView(el, r, o, frameDepth+1)
}

// Which ancestors contain the boxes walked so far (scrollRectIntoView).
const (
	containAny        = iota
	containPositioned // inside an abspos box
	containFixed      // inside a fixed box
)

// containsDescendants reports whether a box styled cs is the containing
// block of the positioned descendants need describes.
func containsDescendants(cs *css.ComputedStyle, need int) bool {
	switch need {
	case containPositioned:
		return cs.Position != css.PositionStatic || establishesFixedCB(cs)
	case containFixed:
		return establishesFixedCB(cs)
	}
	return true
}

// scrollsInto reports whether a box styled cs is a scroll container that
// scrollIntoView scrolls (overflow hidden too: it is programmatically
// scrollable) for the walked boxes (need).
func scrollsInto(cs *css.ComputedStyle, need int) bool {
	sc := func(o css.Overflow) bool {
		return o == css.OverflowAuto || o == css.OverflowScroll || o == css.OverflowHidden
	}
	if !sc(cs.OverflowX) && !sc(cs.OverflowY) {
		return false
	}
	return containsDescendants(cs, need) // else it does not contain the target
}

// alignIn scrolls container n so that r is aligned in its scrollport and
// moves r by the amount scrolled. It reports whether n is a scroll
// container with something to scroll.
func (ds *docState) alignIn(t *layout.Tree, n *dom.Node, cs *css.ComputedStyle, r *geom.Rect, o webapi.ScrollIntoViewOptions) bool {
	sw, sh, cw, ch := t.ScrollInfo(n)
	if sw <= cw+0.5 && sh <= ch+0.5 {
		return false
	}
	bb, ok := t.BorderBox(n)
	if !ok {
		return false
	}
	port := geom.RectXYWH(bb.Min.X+cs.BorderLeftWidth, bb.Min.Y+cs.BorderTopWidth, cw, ch)
	dx, dy := alignDeltas(*r, port, cs, o)
	if dx == 0 && dy == 0 {
		if !ds.shouldSmooth(ds.elementSmoothBehavior(n), o.Behavior) {
			ds.cancelSmoothScroll(n, true)
		}
		return true
	}
	ox, oy := t.ScrollPosition(n)
	tx, ty := ds.scrollElementOpts(n, ox+dx, oy+dy, true, true, false, o.Behavior)
	*r = r.Translate(-(tx - ox), -(ty - oy))
	return true
}

// alignDeltas returns the scroll deltas aligning r in port, after
// deflating port by the container's scroll-padding; cs (the container's
// style, the root's for the viewport) gives the writing mode.
func alignDeltas(r, port geom.Rect, cs *css.ComputedStyle, o webapi.ScrollIntoViewOptions) (dx, dy float64) {
	xStartMin, yStartMin := true, true
	blockIsX := false
	if cs != nil {
		pw, ph := port.W(), port.H()
		pad := func(l css.Length, base float64) float64 {
			if l.IsAuto() {
				return 0
			}
			v := l.ResolvePx(base)
			if math.IsNaN(v) || v < 0 {
				return 0
			}
			return v
		}
		top, right := pad(cs.ScrollPaddingTop, ph), pad(cs.ScrollPaddingRight, pw)
		bottom, left := pad(cs.ScrollPaddingBottom, ph), pad(cs.ScrollPaddingLeft, pw)
		if top+bottom > ph {
			top, bottom = 0, 0
		}
		if left+right > pw {
			left, right = 0, 0
		}
		port = geom.Rect{Min: geom.Point{X: port.Min.X + left, Y: port.Min.Y + top}, Max: geom.Point{X: port.Max.X - right, Y: port.Max.Y - bottom}}
		rtl := cs.Direction == css.DirectionRtl
		switch cs.WritingMode {
		case css.WritingModeVerticalRl, css.WritingModeSidewaysRl:
			blockIsX, xStartMin, yStartMin = true, false, !rtl
		case css.WritingModeVerticalLr:
			blockIsX, xStartMin, yStartMin = true, true, !rtl
		case css.WritingModeSidewaysLr:
			blockIsX, xStartMin, yStartMin = true, true, rtl
		default:
			xStartMin = !rtl
		}
	}
	xa, ya := o.Inline, o.Block
	if blockIsX {
		xa, ya = o.Block, o.Inline
	}
	dx = webapi.ScrollAlignDelta(xa, r.Min.X, r.Max.X, port.Min.X, port.Max.X, xStartMin)
	dy = webapi.ScrollAlignDelta(ya, r.Min.Y, r.Max.Y, port.Min.Y, port.Max.Y, yStartMin)
	return dx, dy
}

// establishesFixedCB reports whether cs makes a box the containing block
// of fixed (and absolutely) positioned descendants (as layout's
// establishesFixedCB).
func establishesFixedCB(cs *css.ComputedStyle) bool {
	if len(cs.Transform) > 0 || !cs.Translate.None || !cs.Rotate.None || !cs.Scale.None {
		return true
	}
	if len(cs.Filter) > 0 || !cs.Perspective.IsNone() && cs.Perspective.Unit != 0 && cs.Perspective.Unit != css.UnitNone {
		return true
	}
	if cs.Contain&(css.ContainLayout|css.ContainPaint) != 0 || cs.ContentVisibility != css.ContentVisibilityVisible {
		return true
	}
	for _, w := range cs.WillChange {
		if w == "transform" || w == "filter" || w == "perspective" {
			return true
		}
	}
	return false
}

// syncFrameSize brings a frame's viewport size up to date with its frame
// element's laid-out content box (the rendering step does that too, but a
// script may scroll before the first rendering of the frame).
func (ds *docState) syncFrameSize(depth int) {
	p := ds.parent
	if p == nil || ds.frameEl == nil || depth >= 16 {
		return
	}
	p.syncFrameSize(depth + 1)
	if r, ok := p.frameContentRect(ds.frameEl); ok {
		ds.setFrameSize(r.W(), r.H())
	}
}
