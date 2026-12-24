package engine

import (
	"cmp"
	"slices"
	"strings"

	"browser/dom"
	"browser/internal/geom"
	"browser/webapi"
)

// Lazy-loaded images (<img loading=lazy>, HTML "lazy loading
// attributes"): with scripting enabled, the fetch of a lazy image is
// deferred until a rendering step finds its box within lazyImageMargin
// of the viewport (Chrome's distance-from-viewport threshold for fast
// connections); images without a box (display:none) wait. Until then
// the element has no current request and does not delay the load event.
// Once started, an element loads eagerly from then on.
//
// Lifetime: pending holds connected elements only (nodeRemoved drops an
// element, insertion runs updateImage again), and the "started" flag
// lives on the element itself (node user data naming the document), so
// neither keeps removed or never-inserted elements alive.

const lazyImageMargin = 1250 // CSS px around the viewport

// lazyStartedKey is the node user data key of the started flag; its value
// is the *nodeOwner of the document the element started loading in.
const lazyStartedKey = "engine.lazyStarted"

// lazyState is a document's set of deferred lazy images.
type lazyState struct {
	pending map[*dom.Node]struct{} // connected elements waiting for the viewport
	due     bool                   // pending changed since the last rendering step checked
	// starting: updateImage runs for a lazy image whose load starts
	// now; it does not delay the load event (Chrome never lets lazy
	// images delay it)
	starting bool
}

// startLazy starts loading the deferred image n.
func (ds *docState) startLazy(n *dom.Node) {
	delete(ds.lazy.pending, n)
	n.SetUserData(lazyStartedKey, ds.nodeOwner())
	ds.lazy.starting = true
	defer func() { ds.lazy.starting = false }()
	ds.updateImage(n)
}

// lazyStarted reports whether n started loading as a lazy image of ds.
func (ds *docState) lazyStarted(n *dom.Node) bool {
	o, _ := n.UserData(lazyStartedKey).(*nodeOwner)
	return o != nil && o == ds.owner
}

// deferLazyImage reports whether updateImage must wait for n to come
// near the viewport, recording it if so.
func (ds *docState) deferLazyImage(n *dom.Node) bool {
	if !ds.scripting || ds.unloaded {
		return false
	}
	v, ok := n.GetAttribute("loading")
	if !ok || !strings.EqualFold(strings.TrimSpace(v), "lazy") {
		return false
	}
	if ds.lazyStarted(n) {
		return false
	}
	if raw := ds.selectImageSource(n); raw != "" {
		// HTML "update the image data": an image in the list of
		// available images is used at once, lazy or not
		if e := ds.images[imageKey(raw, webapi.CrossOriginSetting(n))]; e != nil && e.state == imgOK {
			return false
		}
	}
	if !n.IsConnected() {
		return true // inserting it runs updateImage again
	}
	if ds.lazy.pending == nil {
		ds.lazy.pending = map[*dom.Node]struct{}{}
	}
	ds.lazy.pending[n] = struct{}{}
	ds.lazy.due = true
	return true
}

// maxLazyStartPerPass bounds how many deferred lazy images one check
// starts on a hostile page.
const maxLazyStartPerPass = 5000

// startNearLazyImages starts the deferred images whose boxes are near
// the viewport of the current layout (a rendering step, after layout).
func (ds *docState) startNearLazyImages() {
	if len(ds.lazy.pending) == 0 || ds.tree == nil || ds.unloaded {
		ds.lazy.due = false
		return
	}
	ds.lazy.due = false
	vp := ds.viewport()
	area := geom.RectXYWH(ds.scrollX-lazyImageMargin, ds.scrollY-lazyImageMargin,
		vp.W+2*lazyImageMargin, vp.H+2*lazyImageMargin)
	ds.startLazyImagesIn(area)
}

// startLazyImagesIn starts the deferred images of ds whose layout boxes
// intersect area (in document coordinates), in visual order, returning
// how many started. Images without a box (display:none) stay deferred.
func (ds *docState) startLazyImagesIn(area geom.Rect) int {
	if len(ds.lazy.pending) == 0 || ds.tree == nil || ds.unloaded {
		return 0
	}
	type near struct {
		n *dom.Node
		r geom.Rect
	}
	var start []near
	for n := range ds.lazy.pending {
		if !n.IsConnected() {
			delete(ds.lazy.pending, n) // insertion runs updateImage again
			continue
		}
		r, ok := ds.tree.BorderBox(n)
		if !ok || r.Min.X > area.Max.X || r.Max.X < area.Min.X || r.Min.Y > area.Max.Y || r.Max.Y < area.Min.Y {
			continue
		}
		start = append(start, near{n, r})
	}
	// in visual order (map order is random)
	slices.SortFunc(start, func(a, b near) int {
		if c := cmp.Compare(a.r.Min.Y, b.r.Min.Y); c != 0 {
			return c
		}
		return cmp.Compare(a.r.Min.X, b.r.Min.X)
	})
	if len(start) > maxLazyStartPerPass {
		start = start[:maxLazyStartPerPass]
	}
	for _, s := range start {
		ds.startLazy(s.n)
	}
	return len(start)
}

// frameInCaptureArea reports whether nested document ds's frame box lies
// within top-level document rectangle area (used by full-page capture to
// trigger lazy images inside iframes that appear in the captured region).
func (ds *docState) frameInCaptureArea(area geom.Rect) bool {
	child := ds
	var r geom.Rect
	first := true
	for depth := 0; child.parent != nil && depth < maxThrottleDepth; depth++ {
		par := child.parent
		t := par.tree
		if t == nil || par.unloaded || child.frameEl == nil {
			return false
		}
		bb, ok := t.BorderBox(child.frameEl)
		if !ok {
			return false
		}
		if first {
			r, first = bb, false
		} else {
			off := bb.Min
			if cr, ok := par.frameContentRect(child.frameEl); ok {
				off = cr.Min
			}
			r = r.Translate(off.X, off.Y)
		}
		if par.parent != nil {
			r = r.Translate(-par.scrollX, -par.scrollY)
			if r.Max.X < 0 || r.Max.Y < 0 || r.Min.X > par.frameW || r.Min.Y > par.frameH {
				return false
			}
			r = geom.Rect{Min: geom.Pt(max(r.Min.X, 0), max(r.Min.Y, 0)), Max: geom.Pt(min(r.Max.X, par.frameW), min(r.Max.Y, par.frameH))}
		} else {
			return r.Min.X <= area.Max.X && r.Max.X >= area.Min.X && r.Min.Y <= area.Max.Y && r.Max.Y >= area.Min.Y
		}
		child = par
	}
	return false
}

// lazyDeferred reports whether n waits as a deferred lazy image: layout
// asking for its image must not run updateImage again (a relevant
// mutation does, and may find the image available).
func (ds *docState) lazyDeferred(n *dom.Node) bool {
	_, ok := ds.lazy.pending[n]
	return ok
}

// lazyCheckDue reports whether a deferred lazy image waits for a
// rendering step to decide whether it loads (idle detection).
func (ds *docState) lazyCheckDue() bool {
	return ds.lazy.due && len(ds.lazy.pending) > 0
}
