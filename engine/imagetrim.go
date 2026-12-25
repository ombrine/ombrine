package engine

import (
	"time"
	"weak"
)

// Discarding decoded images far from the viewport of a quiet page.
//
// A long page keeps the decoded bitmap of every image it has loaded
// (within the image budget, which most pages never reach), and the
// reductions and resampled copies that painting made of them
// (paintcache.go). A hidden page drops them (hiddentrim.go). A visible
// page whose viewport has stayed where it is for imageFarQuiet discards
// the bitmaps of the still images that only show further than
// imageFarViewports viewports away, with their cached paint: like the
// bands of the tile cache (tiletrim.go), they are made again when the
// page scrolls back to them. The encoded bytes are kept, as for every
// discarded bitmap (imagebudget.go).
//
// Nothing visible changes while the page stays where it is. When it
// scrolls, prepareImages decodes the discarded bitmaps on worker
// goroutines as they come within imageAheadViewports viewports of the
// viewport, before anything shows them. After a jump further than that
// (End, a fragment link, scrollTo) the page shows what one that reached
// its image budget shows: small bitmaps are decoded in the frame, large
// ones appear a frame or two later.
//
// Kept: animations, images used by CSS or SVG (their place is not known
// by a box), images that no connected <img> element shows (script may
// draw them), bitmaps under imageFarMin and bitmaps without encoded
// bytes. Paint that is not a frame of the viewport gets its bitmaps
// whatever they cost: a full-page snapshot (prepareImages decodes for a
// region that reaches beyond what the trim keeps) and a print layout
// (noteMipSource; no trim runs during a print session).

var (
	// imageFarQuiet is how long the viewport of a visible page stays
	// where it is before the bitmaps far from it are discarded (ns;
	// <= 0: never; tests change it).
	imageFarQuiet = newAtomicInt64(int64(30 * time.Second))
)

const (
	// imageFarViewports is how far from the viewport, in viewports, a
	// bitmap is kept by the quiet-time trim.
	imageFarViewports = 2
	// imageAheadViewports is how far from the viewport discarded
	// bitmaps are decoded again (less than imageFarViewports, so that a
	// small scroll back and forth discards and decodes nothing).
	imageAheadViewports = 1.5
	// imageFarMin is the smallest bitmap worth discarding (bytes).
	imageFarMin = 16 << 10
)

// imageTrim is the state of the quiet-time trim (pageMem.far; loop
// goroutine).
type imageTrim struct {
	doc   uint64    // docState.gen of the top-level document last painted
	x, y  float64   // its scroll position then
	esc   uint64    // and its element scroll generation
	moved time.Time // when one of them last changed
	timer bool      // a check is scheduled
	// statistics (tests, diagnostics)
	passes int
	n      int
	bytes  int64
}

// noteImageViewport records where the top-level document ds is painted
// and schedules a trim check (prepareImages).
func (p *Page) noteImageViewport(ds *docState) {
	q := time.Duration(imageFarQuiet.Load())
	if q <= 0 || ds != p.cur {
		return
	}
	ft := &p.mem.far
	if ft.moved.IsZero() || ft.doc != ds.gen || ft.x != ds.scrollX || ft.y != ds.scrollY || ft.esc != ds.elemScrollGen {
		ft.doc, ft.x, ft.y, ft.esc, ft.moved = ds.gen, ds.scrollX, ds.scrollY, ds.elemScrollGen, time.Now()
	}
	if !ft.timer {
		ft.timer = true
		p.scheduleImageTrim(q)
	}
}

func (p *Page) scheduleImageTrim(d time.Duration) {
	// (a weak reference: a pending check must not keep a closed page)
	wp := weak.Make(p)
	time.AfterFunc(d, func() {
		if p := wp.Value(); p != nil {
			p.post("rendering", p.trimFarImages)
		}
	})
}

// trimFarImages discards the bitmaps far from the viewport if it has not
// moved for imageFarQuiet (loop goroutine). The next paint schedules the
// next check.
func (p *Page) trimFarImages() {
	ft := &p.mem.far
	q := time.Duration(imageFarQuiet.Load())
	ds := p.cur
	if q <= 0 || p.hidden || ds == nil || ds.unloaded || ds.gen != ft.doc || p.printDoc != nil {
		// (a print session paints its laid-out job later: nothing it
		// shows is discarded meanwhile)
		ft.timer = false
		return
	}
	if ft.x != ds.scrollX || ft.y != ds.scrollY || ft.esc != ds.elemScrollGen {
		// scrolled since the last paint
		ft.x, ft.y, ft.esc, ft.moved = ds.scrollX, ds.scrollY, ds.elemScrollGen, time.Now()
	}
	if since := time.Since(ft.moved); since < q {
		p.scheduleImageTrim(q - since)
		return
	}
	if !ds.layoutCurrent() {
		// a change waits for the next frame: the boxes may be elsewhere
		// then; checked again after that frame
		p.scheduleImageTrim(max(q/8, 10*time.Millisecond))
		return
	}
	ft.timer = false
	ft.passes++
	n, b := ds.evictFarStills(imageFarViewports)
	ft.n += n
	ft.bytes += b
}

// layoutCurrent reports whether ds's layout tree is the layout of the
// document as it is now (layoutTree would return it unchanged).
func (ds *docState) layoutCurrent() bool {
	return ds.tree != nil && !ds.layoutBusy && ds.treeVer == ds.renderVer() && ds.treeRes == ds.resGen &&
		ds.treeSheets == ds.sheetGen && ds.treeVP == ds.viewport()
}

// evictFarStills discards the decoded bitmaps of ds's still images whose
// <img> elements are all further than margin viewports above or below
// its viewport, with the paint cached from them. They are decoded again
// before they are painted (prepareImages). It returns how many bitmaps
// and bytes went. Loop goroutine; callers decide when (trimFarImages for
// a quiet page; a page asked to give memory back may call it at once).
// margin is at least imageAheadViewports: nearer bitmaps would be decoded
// again by the next paint. Nothing is discarded while the layout is not
// up to date (where the images are is then not known) or the document
// is being printed.
func (ds *docState) evictFarStills(margin float64) (n int, freed int64) {
	t := ds.tree
	if t == nil || ds.unloaded || !ds.layoutCurrent() || len(ds.imgNodes) == 0 || ds.printMedia != nil || ds.p.printDoc == ds {
		return 0, 0
	}
	vp := ds.viewport()
	if !(vp.W > 0 && vp.H > 0) {
		return 0, 0
	}
	if !(margin >= imageAheadViewports) {
		margin = imageAheadViewports
	}
	// (vertical distance only, as prepareImages decides what to decode
	// again: a bitmap far to the side of the viewport stays)
	top, bottom := ds.scrollY-margin*vp.H, ds.scrollY+(1+margin)*vp.H
	for u, e := range ds.images {
		if e.rgba == nil || e.evicted || e.decoding || e.enc == nil || e.anim != nil || e.state != imgOK ||
			e.cost < imageFarMin || e.bgUse {
			continue
		}
		shown, far := false, true
		for node := range ds.imgNodesOf(u) {
			if !node.IsConnected() {
				continue
			}
			r, ok := t.BorderBox(node)
			if !ok {
				continue // no box: not shown
			}
			shown = true
			if ds.imgPaintable(node, r) && !(r.Max.Y < top || r.Min.Y > bottom) {
				far = false
				break
			}
		}
		if !shown || !far {
			continue
		}
		cost := e.cost
		ds.evictImage(e)
		if e.evicted {
			n++
			freed += cost
		}
	}
	return n, freed
}
