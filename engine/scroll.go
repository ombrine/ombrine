package engine

import (
	"math"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
	"browser/layout"
	"browser/platform"
)

var ptZero = geom.Point{}

// scrollTo scrolls the viewport immediately (document coordinates, clamped).
func (ds *docState) scrollTo(x, y float64) {
	moved := ds.cancelSmoothScroll(nil, false)
	t := ds.layoutTree()
	if t == nil {
		if moved {
			ds.pendingScrollEnd(nil)
		}
		return
	}
	ds.applyViewportScroll(t, x, y, true, moved)
}

func (ds *docState) applyViewportScroll(t *layout.Tree, x, y float64, fireEnd, hadMoved bool) {
	maxX, maxY := ds.viewportMaxScroll(t)
	x = clampScrollAxis(x, maxX)
	y = clampScrollAxis(y, maxY)
	t.SetScroll(nil, x, y)
	x, y = t.ScrollPosition(nil)
	if x == ds.scrollX && y == ds.scrollY {
		if fireEnd && hadMoved {
			ds.pendingScrollEnd(nil)
		}
		return
	}
	ds.scrollX, ds.scrollY = x, y
	ds.pendingScroll(nil)
	if fireEnd {
		ds.pendingScrollEnd(nil)
	}
	if ds.parent == nil {
		ds.p.scrolled = true // the tile cache composites; no content change
		ds.p.mainScrolled()  // the compositor's commit is behind (compositor.go)
	} else {
		ds.p.dirty = true
	}
}

func (ds *docState) pendingScroll(n *dom.Node) {
	if ds.in.scrollEvents == nil {
		ds.in.scrollEvents = map[*dom.Node]bool{}
	}
	ds.in.scrollEvents[n] = true
}

// fireScrollEvents dispatches pending scroll events (rendering step).
func (ds *docState) fireScrollEvents() {
	if len(ds.in.scrollEvents) == 0 || ds.unloaded || ds.p.closing.Load() {
		return
	}
	evs := ds.in.scrollEvents
	ds.in.scrollEvents = nil
	for n := range evs {
		if ds.unloaded || ds.p.closing.Load() {
			return
		}
		if n == nil {
			ev := dom.NewEvent("scroll", true, false)
			ds.dispatch(&ds.doc.Node, ev)
			ds.checkpoint()
		} else if n.IsConnected() {
			ds.dispatch(n, dom.NewEvent("scroll", false, false))
			ds.checkpoint()
		}
	}
}

func (ds *docState) setElementScroll(n *dom.Node, x, y float64) {
	if n == nil || n == ds.doc.DocumentElement() || n == ds.doc.Body() && ds.doc.Mode == dom.Quirks {
		ds.scrollTo(x, y)
		return
	}
	moved := ds.cancelSmoothScroll(n, false)
	t := ds.layoutTree()
	if t == nil {
		if moved {
			ds.pendingScrollEnd(n)
		}
		return
	}
	ds.applyElementScroll(t, n, x, y, true, moved)
}

func (ds *docState) applyElementScroll(t *layout.Tree, n *dom.Node, x, y float64, fireEnd, hadMoved bool) {
	ox, oy := t.ScrollPosition(n)
	t.SetScroll(n, x, y)
	nx, ny := t.ScrollPosition(n)
	if nx == ox && ny == oy {
		if fireEnd && hadMoved {
			ds.pendingScrollEnd(n)
		}
		return
	}
	ds.elemScroll[n] = [2]float64{nx, ny}
	ds.elemScrollGen++
	ds.pendingScroll(n)
	if fireEnd {
		ds.pendingScrollEnd(n)
	}
	ds.p.dirty = true
}

func scrollableStyle(o css.Overflow) bool {
	return o == css.OverflowAuto || o == css.OverflowScroll
}

// scrollBy scrolls the nearest scroll container of start that can move
// in the requested direction, else the viewport. It reports whether
// anything scrolled.
func (ds *docState) scrollBy(start *dom.Node, dx, dy float64) bool {
	return ds.scrollByOpts(start, dx, dy, false)
}

func (ds *docState) scrollByOpts(start *dom.Node, dx, dy float64, fromWheel bool) bool {
	ds.cancelRestoreScroll() // the user scrolls: a pending restoration would jump
	t := ds.layoutTree()
	if t == nil {
		return false
	}
	root, body := ds.doc.DocumentElement(), ds.doc.Body()
	depth := 0
	for n := start; n != nil && depth < 1000; n = n.Parent {
		depth++
		if n.Type != dom.ElementNode || n == root || n == body && !t.IsScrollContainer(n) {
			// body scrolls itself only when its overflow was not
			// propagated to the viewport (root overflow not visible)
			continue
		}
		cs := ds.res.Style(n)
		if cs == nil {
			continue
		}
		sw, sh, cw, ch := t.ScrollInfo(n)
		x, y := t.ScrollPosition(n)
		lb := n.IsHTMLElement("select") && isListBox(n) // list boxes scroll their rows (listbox.go)
		canY := (scrollableStyle(cs.OverflowY) || lb) && sh > ch+0.5 && (dy > 0 && y < sh-ch-0.5 || dy < 0 && y > 0.5)
		canX := scrollableStyle(cs.OverflowX) && sw > cw+0.5 && (dx > 0 && x < sw-cw-0.5 || dx < 0 && x > 0.5)
		if canY || canX {
			ds.setElementScroll(n, x+dx, y+dy)
			ds.noteUserScroll(n) // touchind.go: overlay scroll indicators
			return true
		}
		// overscroll-behavior contain/none on a scroll container stops
		// scroll chaining to its ancestors on that axis
		if t.IsScrollContainer(n) {
			if cs.OverscrollBehaviorY != css.OverscrollBehaviorAuto {
				dy = 0
			}
			if cs.OverscrollBehaviorX != css.OverscrollBehaviorAuto {
				dx = 0
			}
			if dx == 0 && dy == 0 {
				ds.cancelSmoothScroll(n, true)
				return true // contained: consumed
			}
		}
	}
	// A user scroll reaching the viewport interrupts any programmatic
	// smooth scroll on the viewport, even if this axis is already at its
	// limit (e.g. pressing Left at scrollLeft == 0).
	progMoved := ds.cancelSmoothScroll(nil, false)
	// the viewport: not user-scrollable on an axis whose (propagated)
	// overflow is hidden/clip, nor in a frame with scrolling=no (the
	// delta then chains to the embedding document)
	ux, uy := ds.viewportUserScrollable(t)
	if !ux {
		dx = 0
	}
	if !uy {
		dy = 0
	}
	baseY := ds.scrollY
	hadWheelAnim := false
	if fromWheel && ds.parent == nil && ds == ds.p.cur {
		// If a compositor wheel smooth scroll or pending wheel offset is
		// in flight, add to its target instead of cancelling it mid-flight
		// and losing its remaining distance.
		baseY, hadWheelAnim = ds.p.comp.takeWheelAnimTarget(ds, ds.scrollY)
	}
	if dx == 0 && dy == 0 && !hadWheelAnim {
		if progMoved {
			ds.pendingScrollEnd(nil)
		}
		return false
	}
	ox, oy := ds.scrollX, ds.scrollY
	ds.applyViewportScroll(t, ds.scrollX+dx, baseY+dy, true, progMoved || hadWheelAnim)
	if ds.scrollX != ox || ds.scrollY != oy {
		ds.noteUserScroll(nil) // touchind.go
		return true
	}
	if hadWheelAnim {
		// takeWheelAnimTarget cleared the compositor's running wheel
		// animation and any un-synced pend; ensure the screen returns
		// to the true offset even if the combined delta landed back at oy.
		ds.p.scrolled = true
		ds.p.mainScrolled()
		return true
	}
	// a frame's root overscroll-behavior keeps the delta from chaining
	// to the embedding document
	if root != nil && ds.parent != nil {
		if cs := ds.res.Style(root); cs != nil &&
			(dy != 0 && cs.OverscrollBehaviorY != css.OverscrollBehaviorAuto || dx != 0 && cs.OverscrollBehaviorX != css.OverscrollBehaviorAuto) {
			return true
		}
	}
	return false
}

// viewportUserScrollable reports per axis whether the user (wheel,
// keyboard) may scroll the viewport; script scrolling is not affected.
func (ds *docState) viewportUserScrollable(t *layout.Tree) (x, y bool) {
	if ds.frameEl != nil {
		if v, ok := ds.frameEl.GetAttribute("scrolling"); ok && strings.EqualFold(strings.TrimSpace(v), "no") {
			return false, false
		}
	}
	if t == nil || t.Root == nil || t.Root.Style == nil {
		return true, true
	}
	cs := t.Root.Style
	hidden := func(o css.Overflow) bool { return o == css.OverflowHidden || o == css.OverflowClip }
	return !hidden(cs.OverflowX), !hidden(cs.OverflowY)
}

// handleWheel dispatches a wheel event and scrolls by its delta. It
// reports whether the event was consumed: cancelled, or something
// scrolled. A frame that consumes nothing chains the scroll to its
// embedding document (scroll chaining: the wheel over an ad or embed with
// nothing to scroll scrolls the page).
func (ds *docState) handleWheel(e platform.WheelEvent) bool {
	in := &ds.in
	dpr := ds.p.dpr
	in.mx, in.my = float64(e.X)/dpr, float64(e.Y)/dpr
	if ds.popupWheel(e) { // selectkeys.go: the wheel scrolls the open popup
		return true
	}
	if in.popup != nil {
		in.popup = nil
		ds.p.dirty = true
	}
	if child, r := ds.frameAt(in.mx, in.my); child != nil {
		ce := e
		ce.X = e.X - int(math.Round(r.Min.X*dpr))
		ce.Y = e.Y - int(math.Round(r.Min.Y*dpr))
		child.in.mods = e.Mods
		el := child.frameEl
		if child.handleWheel(ce) || !ds.current() || el == nil || !el.IsConnected() {
			return true
		}
		// the frame had nothing to scroll: the frame element's scroll
		// containers, then this viewport, take the delta (no wheel event
		// is dispatched in this document, as in browsers)
		dx, dy := ds.wheelDelta(e)
		moved := ds.scrollByOpts(el, dx, dy, true)
		ds.updateCursorStatus()
		return moved
	}
	target, local := ds.hit(in.mx, in.my)
	dx, dy := ds.wheelDelta(e)
	d := ds.mouseDetail(0, local)
	d.DeltaX, d.DeltaY, d.DeltaMode = e.DX, e.DY, e.DeltaMode
	ev := mouseEvent("wheel", true, true, d, "WheelEvent")
	if !ds.dispatch(target, ev) || !ds.current() {
		return true
	}
	if ds.parent == nil && ds == ds.p.cur && ds.p.threadedScroll() && ds.p.comp.ackedWheel(ds, e) {
		// not canceled: the compositor shows the scroll now
		// (compositor.go); the document takes it at once, as from any
		// compositor scroll
		ds.cancelSmoothScroll(nil, false)
		ds.p.syncCompositorScroll()
		ds.updateCursorStatus()
		return true
	}
	moved := ds.scrollByOpts(target, dx, dy, true)
	ds.updateCursorStatus()
	return moved
}

// wheelDelta converts a wheel event's delta to CSS px of this document.
func (ds *docState) wheelDelta(e platform.WheelEvent) (dx, dy float64) {
	dx, dy = e.DX, e.DY
	switch e.DeltaMode {
	case platform.DeltaLine:
		dx, dy = dx*lineScroll, dy*lineScroll
	case platform.DeltaPage:
		vp := ds.viewport()
		dx, dy = dx*vp.W, dy*vp.H
	}
	return dx, dy
}

// startScrollbarDrag starts dragging a scrollbar thumb (or pages on a
// track click) if the pointer is on one. Returns true if consumed.
func (ds *docState) startScrollbarDrag() bool {
	t := ds.layoutTree()
	if t == nil {
		return false
	}
	in := &ds.in
	vp := ds.viewport()
	docW, docH := t.DocumentSize()
	rootCS := ds.res.Style(ds.doc.DocumentElement())
	hidden := func(o css.Overflow) bool { return o == css.OverflowHidden || o == css.OverflowClip }
	if docH > vp.H+0.5 && in.mx >= vp.W-scrollbarHitW && (rootCS == nil || !hidden(rootCS.OverflowY)) {
		return ds.barPress(nil, true, in.my, vp.H, docH, ds.scrollY, 0)
	}
	if docW > vp.W+0.5 && in.my >= vp.H-scrollbarHitW && (rootCS == nil || !hidden(rootCS.OverflowX)) {
		return ds.barPress(nil, false, in.mx, vp.W, docW, ds.scrollX, 0)
	}
	// element scrollbars
	target, _ := ds.hit(in.mx, in.my)
	px, py := in.mx+ds.scrollX, in.my+ds.scrollY
	for n := target; n != nil; n = n.Parent {
		if n.Type != dom.ElementNode || n == ds.doc.DocumentElement() || n == ds.doc.Body() {
			continue
		}
		cs := ds.res.Style(n)
		if cs == nil {
			continue
		}
		sw, sh, cw, ch := t.ScrollInfo(n)
		bb, ok := t.BorderBox(n)
		if !ok {
			continue
		}
		pad := bb.Inset(cs.BorderTopWidth, cs.BorderRightWidth, cs.BorderBottomWidth, cs.BorderLeftWidth)
		x, y := t.ScrollPosition(n)
		if scrollableStyle(cs.OverflowY) && sh > ch+0.5 && px >= pad.Max.X-scrollbarHitW && px <= pad.Max.X && py >= pad.Min.Y && py <= pad.Max.Y {
			return ds.barPress(n, true, py-pad.Min.Y, pad.H(), sh, y, x)
		}
		if scrollableStyle(cs.OverflowX) && sw > cw+0.5 && py >= pad.Max.Y-scrollbarHitW && py <= pad.Max.Y && px >= pad.Min.X && px <= pad.Max.X {
			return ds.barPress(n, false, px-pad.Min.X, pad.W(), sw, x, y)
		}
	}
	return false
}

// barPress handles a press at pos along a scrollbar of length track for
// content size total and current scroll cur.
func (ds *docState) barPress(n *dom.Node, vertical bool, pos, track, total, cur, other float64) bool {
	if total <= track {
		return false
	}
	th := math.Max(20, track*track/total)
	tpos := (track - th) * cur / (total - track)
	in := &ds.in
	apply := func(v float64) {
		if n == nil {
			if vertical {
				ds.scrollTo(ds.scrollX, v)
			} else {
				ds.scrollTo(v, ds.scrollY)
			}
		} else if vertical {
			ds.setElementScroll(n, other, v)
		} else {
			ds.setElementScroll(n, v, other)
		}
	}
	if pos >= tpos && pos <= tpos+th {
		ptr := in.my
		if !vertical {
			ptr = in.mx
		}
		in.drag = &scrollDrag{node: n, vertical: vertical, startPos: ptr, startScr: cur, ratio: (total - track) / math.Max(1, track-th)}
		return true
	}
	page := track * 0.875
	if pos < tpos {
		apply(cur - page)
	} else {
		apply(cur + page)
	}
	return true
}

func (ds *docState) dragScroll() {
	ds.cancelRestoreScroll()
	d := ds.in.drag
	ptr := ds.in.my
	if !d.vertical {
		ptr = ds.in.mx
	}
	v := d.startScr + (ptr-d.startPos)*d.ratio
	if d.node == nil {
		ox, oy := ds.scrollX, ds.scrollY
		if d.vertical {
			ds.scrollTo(ds.scrollX, v)
		} else {
			ds.scrollTo(v, ds.scrollY)
		}
		if ds.scrollX != ox || ds.scrollY != oy {
			d.moved = true
		}
		return
	}
	t := ds.layoutTree()
	if t == nil {
		return
	}
	x, y := t.ScrollPosition(d.node)
	if d.vertical {
		ds.setElementScroll(d.node, x, v)
	} else {
		ds.setElementScroll(d.node, v, y)
	}
	if nx, ny := t.ScrollPosition(d.node); nx != x || ny != y {
		d.moved = true
	}
}
