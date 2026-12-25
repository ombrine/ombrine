package engine

import (
	"math"
	"time"

	"browser/css"
	"browser/dom"
	"browser/layout"
	"browser/webapi"
)

// Programmatic CSSOM View smooth scrolling (scroll-behavior: smooth and
// {behavior: "smooth"} on scroll/scrollTo/scrollBy/scrollIntoView,
// scrollTop/scrollLeft setters, fragment navigation and same-document
// history traversal) and scrollend event delivery.
//
// Each active smooth scroll is keyed by its scroll container node (nil
// for the document's viewport) in docState.smoothScrolls. When no smooth
// scroll is running the map is empty and costs nothing per frame.

// maxSmoothScrollsPerDoc bounds concurrent element smooth scroll
// animations in one document against hostile scripts.
const maxSmoothScrollsPerDoc = 256

// progScrollAnim is a running programmatic 2D smooth scroll of one
// scrolling box (viewport or element).
type progScrollAnim struct {
	fromX, fromY   float64
	toX, toY       float64
	start          time.Time
	dur            time.Duration
	slopeX, slopeY float64
	moved          bool
}

// progSmoothDuration returns Chromium's DELTA_BASED smooth-scroll
// duration for a scroll by (dx, dy) CSS px: sqrt(max(|dx|, |dy|)) frames
// at 60 Hz, clamped to [3, 25] frames (50..417 ms).
func progSmoothDuration(dx, dy float64) time.Duration {
	const minFrames, maxFrames = 3.0, 25.0
	d := math.Max(math.Abs(dx), math.Abs(dy))
	f := math.Max(minFrames, math.Min(math.Sqrt(d), maxFrames))
	return time.Duration(f / 60.0 * float64(time.Second))
}

func evalScrollCurve(slope, t float64) float64 {
	if slope == 0 {
		return cubicBezier(0.42, 0, 0.58, 1, t) // ease-in-out
	}
	// Cubic Hermite: initial normalized slope in [0, 3], ending at rest.
	return (t*t*t-2*t*t+t)*slope + (-2*t*t*t + 3*t*t)
}

func (a *progScrollAnim) at(now time.Time) (x, y float64, done bool) {
	t := float64(now.Sub(a.start)) / float64(a.dur)
	if !(t < 1) || a.dur <= 0 {
		return a.toX, a.toY, true
	}
	if t < 0 {
		t = 0
	}
	fx := evalScrollCurve(a.slopeX, t)
	fy := evalScrollCurve(a.slopeY, t)
	return a.fromX + (a.toX-a.fromX)*fx, a.fromY + (a.toY-a.fromY)*fy, false
}

func (a *progScrollAnim) velocity(now time.Time) (vx, vy float64) {
	const h = 4 * time.Millisecond
	x0, y0, _ := a.at(now.Add(-h))
	x1, y1, _ := a.at(now)
	return (x1 - x0) / h.Seconds(), (y1 - y0) / h.Seconds()
}

func clampScrollAxis(v, maxV float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if maxV < 0 {
		maxV = 0
	}
	if v > maxV {
		return maxV
	}
	return v
}

// viewportSmoothBehavior reports whether the document's viewport has
// CSS scroll-behavior: smooth. Per CSSOM View, only the root element's
// scroll-behavior propagates to the viewport (never body's).
func (ds *docState) viewportSmoothBehavior() bool {
	if ds.doc == nil || ds.res == nil {
		return false
	}
	root := ds.doc.DocumentElement()
	if root == nil {
		return false
	}
	cs := ds.res.Style(root)
	return cs != nil && cs.ScrollBehavior == css.ScrollBehaviorSmooth
}

// elementSmoothBehavior reports whether element n has computed
// scroll-behavior: smooth.
func (ds *docState) elementSmoothBehavior(n *dom.Node) bool {
	if n == nil || ds.res == nil {
		return false
	}
	cs := ds.res.Style(n)
	return cs != nil && cs.ScrollBehavior == css.ScrollBehaviorSmooth
}

// shouldSmooth resolves CSSOM View ScrollBehavior against boxSmooth and
// prefers-reduced-motion. Page-requested smooth scrolls follow the spec
// regardless of the wheel Smooth scrolling preference, unless reduced
// motion is enabled.
func (ds *docState) shouldSmooth(boxSmooth bool, b webapi.ScrollBehavior) bool {
	if ds.p.mediaPrefs.ReducedMotion {
		return false
	}
	switch b {
	case webapi.ScrollBehaviorSmooth:
		return true
	case webapi.ScrollBehaviorInstant:
		return false
	default:
		return boxSmooth
	}
}

func (ds *docState) isViewportScrollNode(n *dom.Node, t *layout.Tree) bool {
	if n == nil || ds.doc == nil {
		return true
	}
	if n == ds.doc.DocumentElement() {
		return true
	}
	if n == ds.doc.Body() && ds.doc.Mode == dom.Quirks {
		return t == nil || !t.IsScrollContainer(n)
	}
	return false
}

func (ds *docState) viewportMaxScroll(t *layout.Tree) (maxX, maxY float64) {
	sw, sh, cw, ch := t.ScrollInfo(nil)
	if cw <= 0 || ch <= 0 {
		vp := ds.viewport()
		cw, ch = vp.W, vp.H
	}
	return math.Max(0, sw-cw), math.Max(0, sh-ch)
}

// scrollViewportOpts performs a CSSOM View scroll of the document's
// viewport, returning the clamped target offset (which equals the new
// position for instant scrolls or the animation target for smooth ones).
func (ds *docState) scrollViewportOpts(x, y float64, hasX, hasY, rel bool, b webapi.ScrollBehavior) (float64, float64) {
	t := ds.layoutTree()
	if t == nil {
		return ds.scrollX, ds.scrollY
	}
	smooth := ds.shouldSmooth(ds.viewportSmoothBehavior(), b)
	curAnim := ds.smoothScrolls[nil]
	ox, oy := ds.scrollX, ds.scrollY
	nx, ny := ox, oy
	if hasX {
		if rel {
			nx = ox + x
		} else {
			nx = x
		}
	} else if smooth && curAnim != nil {
		nx = curAnim.toX
	}
	if hasY {
		if rel {
			ny = oy + y
		} else {
			ny = y
		}
	} else if smooth && curAnim != nil {
		ny = curAnim.toY
	}
	maxX, maxY := ds.viewportMaxScroll(t)
	tx := clampScrollAxis(nx, maxX)
	ty := clampScrollAxis(ny, maxY)
	if !smooth {
		moved := ds.cancelSmoothScroll(nil, false)
		ds.applyViewportScroll(t, tx, ty, true, moved)
		return ds.scrollX, ds.scrollY
	}
	return ds.startSmoothScroll(nil, ox, oy, tx, ty)
}

// scrollElementOpts performs a CSSOM View scroll of element n (or the
// viewport when n is the viewport scrolling element), returning the
// clamped target offset.
func (ds *docState) scrollElementOpts(n *dom.Node, x, y float64, hasX, hasY, rel bool, b webapi.ScrollBehavior) (float64, float64) {
	t := ds.layoutTree()
	if t == nil {
		return 0, 0
	}
	if ds.isViewportScrollNode(n, t) {
		return ds.scrollViewportOpts(x, y, hasX, hasY, rel, b)
	}
	if !t.IsScrollContainer(n) && !(n.IsHTMLElement("select") && isListBox(n)) {
		return t.ScrollPosition(n)
	}
	smooth := ds.shouldSmooth(ds.elementSmoothBehavior(n), b)
	curAnim := ds.smoothScrolls[n]
	ox, oy := t.ScrollPosition(n)
	nx, ny := ox, oy
	if hasX {
		if rel {
			nx = ox + x
		} else {
			nx = x
		}
	} else if smooth && curAnim != nil {
		nx = curAnim.toX
	}
	if hasY {
		if rel {
			ny = oy + y
		} else {
			ny = y
		}
	} else if smooth && curAnim != nil {
		ny = curAnim.toY
	}
	sw, sh, cw, ch := t.ScrollInfo(n)
	tx := clampScrollAxis(nx, math.Max(0, sw-cw))
	ty := clampScrollAxis(ny, math.Max(0, sh-ch))
	if !smooth {
		moved := ds.cancelSmoothScroll(n, false)
		ds.applyElementScroll(t, n, tx, ty, true, moved)
		return t.ScrollPosition(n)
	}
	return ds.startSmoothScroll(n, ox, oy, tx, ty)
}

// startSmoothScroll starts or retargets a programmatic smooth scroll on
// n (nil: viewport) from (ox, oy) to clamped target (tx, ty).
func (ds *docState) startSmoothScroll(n *dom.Node, ox, oy, tx, ty float64) (float64, float64) {
	cur := ds.smoothScrolls[n]
	// A repeat smooth scroll to the same destination is a no-op so it
	// does not reset an ongoing smooth scroll's curve.
	if cur != nil && math.Abs(cur.toX-tx) < 0.5 && math.Abs(cur.toY-ty) < 0.5 {
		return cur.toX, cur.toY
	}
	if math.Abs(tx-ox) < 1e-6 && math.Abs(ty-oy) < 1e-6 {
		if cur != nil {
			ds.cancelSmoothScroll(n, true)
		}
		return ox, oy
	}
	if n == nil && ds.parent == nil {
		ds.p.comp.cancelAnim()
	}
	now := time.Now()
	dur := progSmoothDuration(tx-ox, ty-oy)
	var sx, sy float64
	var moved bool
	if cur != nil {
		vx, vy := cur.velocity(now)
		slopeFor := func(v, delta float64) float64 {
			if delta == 0 || (v > 0) != (delta > 0) {
				return 0
			}
			return math.Max(0, math.Min(v*dur.Seconds()/delta, 3))
		}
		sx = slopeFor(vx, tx-ox)
		sy = slopeFor(vy, ty-oy)
		moved = cur.moved
	}
	if ds.smoothScrolls == nil {
		ds.smoothScrolls = map[*dom.Node]*progScrollAnim{}
	}
	if cur == nil && len(ds.smoothScrolls) >= maxSmoothScrollsPerDoc {
		// Bounded: fall back to an instant scroll past the per-document cap.
		if t := ds.layoutTree(); t != nil {
			if n == nil {
				ds.applyViewportScroll(t, tx, ty, true, false)
				return ds.scrollX, ds.scrollY
			}
			ds.applyElementScroll(t, n, tx, ty, true, false)
			return t.ScrollPosition(n)
		}
		return ox, oy
	}
	ds.smoothScrolls[n] = &progScrollAnim{
		fromX: ox, fromY: oy,
		toX: tx, toY: ty,
		start: now, dur: dur,
		slopeX: sx, slopeY: sy,
		moved: moved,
	}
	// A new scroll supersedes any pending scrollend on this target.
	delete(ds.in.scrollEndEvents, n)
	return tx, ty
}

// cancelSmoothScroll aborts any programmatic smooth scroll on n (nil:
// viewport). It reports whether an aborted animation had already moved
// the scroll position; if fireEndIfMoved is true and it had moved, a
// scrollend event is queued.
func (ds *docState) cancelSmoothScroll(n *dom.Node, fireEndIfMoved bool) bool {
	if len(ds.smoothScrolls) == 0 {
		return false
	}
	a, ok := ds.smoothScrolls[n]
	if !ok {
		return false
	}
	delete(ds.smoothScrolls, n)
	if fireEndIfMoved && a.moved {
		ds.pendingScrollEnd(n)
	}
	return a.moved
}

// finishAllSmoothScrolls completes every running programmatic smooth
// scroll immediately (e.g. when prefers-reduced-motion is turned on).
func (ds *docState) finishAllSmoothScrolls() {
	if len(ds.smoothScrolls) == 0 {
		return
	}
	t := ds.layoutTree()
	anims := ds.smoothScrolls
	ds.smoothScrolls = nil
	if t == nil {
		return
	}
	for n, a := range anims {
		if n == nil {
			ds.applyViewportScroll(t, a.toX, a.toY, true, a.moved)
		} else if n.IsConnected() {
			ds.applyElementScroll(t, n, a.toX, a.toY, true, a.moved)
		}
	}
}

func (ds *docState) hasSmoothScrolls() bool {
	return len(ds.smoothScrolls) > 0
}

// advanceSmoothScrolls advances all running programmatic smooth scrolls
// of ds to time now (called at the start of each rendering step, before
// scroll / scrollend events and animation frame callbacks).
func (ds *docState) advanceSmoothScrolls(now time.Time) {
	if len(ds.smoothScrolls) == 0 || ds.unloaded || ds.p.closing.Load() {
		return
	}
	t := ds.layoutTree()
	if t == nil {
		return
	}
	dpr := ds.p.dpr
	if dpr <= 0 {
		dpr = 1
	}
	for n, a := range ds.smoothScrolls {
		if n != nil && !n.IsConnected() {
			delete(ds.smoothScrolls, n)
			delete(ds.in.scrollEndEvents, n)
			continue
		}
		x, y, done := a.at(now)
		if !done && n == nil && ds.parent == nil {
			// Snap intermediate viewport frames to whole device pixels so
			// the tile cache composites bands instead of repainting whole
			// frames; the final frame lands on the exact target.
			x = math.Round(x*dpr) / dpr
			y = math.Round(y*dpr) / dpr
		}
		if n == nil {
			maxX, maxY := ds.viewportMaxScroll(t)
			clampedToX, clampedToY := clampScrollAxis(a.toX, maxX), clampScrollAxis(a.toY, maxY)
			ox, oy := ds.scrollX, ds.scrollY
			ds.applyViewportScroll(t, x, y, false, false)
			if ds.scrollX != ox || ds.scrollY != oy {
				a.moved = true
			} else if !done && math.Abs(ds.scrollX-clampedToX) < 1e-6 && math.Abs(ds.scrollY-clampedToY) < 1e-6 {
				done = true
			}
			if done {
				delete(ds.smoothScrolls, n)
				if a.moved {
					ds.pendingScrollEnd(nil)
				}
			}
		} else {
			if !t.IsScrollContainer(n) && !(n.IsHTMLElement("select") && isListBox(n)) {
				delete(ds.smoothScrolls, n)
				continue
			}
			sw, sh, cw, ch := t.ScrollInfo(n)
			clampedToX := clampScrollAxis(a.toX, math.Max(0, sw-cw))
			clampedToY := clampScrollAxis(a.toY, math.Max(0, sh-ch))
			ox, oy := t.ScrollPosition(n)
			ds.applyElementScroll(t, n, x, y, false, false)
			nx, ny := t.ScrollPosition(n)
			if nx != ox || ny != oy {
				a.moved = true
			} else if !done && math.Abs(nx-clampedToX) < 1e-6 && math.Abs(ny-clampedToY) < 1e-6 {
				done = true
			}
			if done {
				delete(ds.smoothScrolls, n)
				if a.moved {
					ds.pendingScrollEnd(n)
				}
			}
		}
	}
}

// scrollOngoing reports whether scrolling is still actively underway on
// target n (nil: viewport), in which case scrollend must wait.
func (ds *docState) scrollOngoing(n *dom.Node) bool {
	if ds.smoothScrolls[n] != nil {
		return true
	}
	if ds.in.drag != nil && ds.in.drag.node == n {
		return true
	}
	if n == nil && ds.parent == nil {
		if ds.p.comp.animating() || ds.p.comp.dragging() {
			return true
		}
	}
	return false
}

func (ds *docState) pendingScrollEnd(n *dom.Node) {
	if ds.in.scrollEndEvents == nil {
		ds.in.scrollEndEvents = map[*dom.Node]bool{}
	}
	ds.in.scrollEndEvents[n] = true
}

// fireScrollEndEvents dispatches pending scrollend events whose scroller
// is no longer scrolling and has no newly queued scroll event. Taking a
// snapshot bounds each rendering step against reentrant listeners that
// queue new scrollend events.
func (ds *docState) fireScrollEndEvents() {
	if len(ds.in.scrollEndEvents) == 0 || ds.unloaded || ds.p.closing.Load() {
		return
	}
	evs := ds.in.scrollEndEvents
	ds.in.scrollEndEvents = nil
	for n := range evs {
		if ds.unloaded || ds.p.closing.Load() {
			return
		}
		if ds.in.scrollEvents[n] || ds.scrollOngoing(n) {
			ds.pendingScrollEnd(n)
			continue
		}
		if n == nil {
			ds.dispatch(&ds.doc.Node, dom.NewEvent("scrollend", true, false))
			ds.checkpoint()
		} else if n.IsConnected() {
			ds.dispatch(n, dom.NewEvent("scrollend", false, false))
			ds.checkpoint()
		}
	}
}
