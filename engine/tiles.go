package engine

import (
	"bytes"
	"encoding/binary"
	"image"
	"math"
	"runtime"
	"slices"
	"time"

	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout"
)

// Tiled paint cache.
//
// The scrolling layer of the top-level document (layout.PaintScrollLayer:
// everything that does not move with the viewport) is cached in
// document-space bands of tileBandDev device pixels × the viewport width.
// A frame copies the visible bands into the frame buffer, painting only
// bands that are missing or invalid, then paints the viewport layer
// (position:fixed and viewport-sticky content, viewport scrollbars) and the
// engine overlays (text field caret/selection, popups) on top. Scrolling
// therefore costs a memcpy plus the newly exposed bands.
//
// Invalidation:
//   - a new layout tree or an element scroll: per-band hashes of the display
//     list (layout.Tree.BandItemsFor) are compared, for visible bands only
//     (others when they come into view); in a changed band only the items
//     that changed are repainted (layout.DiffBandItems: the rectangles of
//     the items not matched in order between the band's old and new item
//     lists), or the whole band when that is most of it;
//   - a paint-only restyle patching the display list in place (a CSS
//     animation: RestylePaint) rechecks the cached bands the same way;
//     the layout tree's band scan memo then looks again only at the
//     items patched since its last scan (layout bandmemo.go);
//   - selection changes: the old and new selection rectangles;
//   - animated images: their boxes (animRect); background animations and
//     subresource arrivals (ds.loadGen) drop the whole cache;
//   - content that painting reads outside the layout tree (canvas
//     bitmaps, frame documents, form control values, inline SVG):
//     layout.Tree.VolatileItems, on every content change and new tree
//     (form controls only when their rectangle or state signature
//     changed);
//   - viewport size, zoom and horizontal scroll changes drop the cache.
//
// Fixed content interleaved with scrolling content (a fixed flyout inside
// a header whose later content paints over it) is painted in the viewport
// layer, on top, when nothing painted after it overlaps it at any scroll
// offset. When something does (a fixed column border under a feed painted
// later), the display list is cut into more layers in paint order
// (layout.Tree.PaintLayers): scrolling layers above the first are cached
// in bands of their own, painted on transparent pixels, and composited in
// order with the viewport layers between them (composeLayers; band keys
// carry the scrolling layer: bandKey). When the display list cannot be
// split (effect groups mixing both kinds, unisolated filters,
// background-attachment: fixed, too many layers) or the scroll offset is
// not a whole number of device pixels, the frame is painted directly as
// before. Cached rendering is pixel-identical to direct rendering
// (TestTileCachePixelEquality; within a level per channel where
// translucent content overlaps inside an upper layer).

const (
	tileBandDev = 256 // band height in device pixels
	selInk      = 8.0 // CSS px of glyph overhang around selection rects
)

// tileBudget bounds the band pixels of a page (bytes; a variable for tests).
var tileBudget = 128 << 20

type tileBand struct {
	img   *image.RGBA // (0,0)-(w,tileBandDev)
	hash  uint64
	valid bool
	dirty []image.Rectangle // band-local disjoint regions to repaint (valid bands; addDirty)
	used  uint64

	// layout tree and element scroll generation the hash was computed
	// for (painting happens with the same state), and the band's items
	// then (to repaint only what a new tree changes)
	tree      *layout.Tree
	scrollGen uint64
	items     []layout.BandItem // nil past maxBandItems
	// the last paint's parallel rasterization failed (ensureAll)
	failed bool
	// shared: img was published to the compositor (compositor.go) and
	// must not be written again; own() replaces it before a repaint
	shared bool
}

// own makes the band's image writable before a repaint: a shared image
// is replaced by a copy (partial repaints keep the other pixels) or, for
// a full repaint, a fresh image.
func (tc *tileCache) own(b *tileBand, full bool, cp *compositor) {
	if !b.shared {
		return
	}
	old := b.img
	if old.Rect.Empty() { // (emptyBand)
		b.img, b.shared = image.NewRGBA(image.Rect(0, 0, tc.w, tileBandDev)), false
		return
	}
	b.img = tc.takeRetired(old.Rect, cp)
	if b.img == nil {
		b.img = image.NewRGBA(old.Rect)
	} else if full {
		clear(b.img.Pix)
	}
	if !full {
		copy(b.img.Pix, old.Pix)
	}
	b.shared = false
	// old may still be read by the compositor (commits up to the
	// current generation hold it): reusable once it no longer can
	if cp != nil && len(tc.retired) < maxRetired {
		cp.mu.Lock()
		gen := cp.gen
		cp.mu.Unlock()
		tc.retired = append(tc.retired, retiredBand{old, gen})
	}
}

// maxRetired bounds the band images kept for reuse after the compositor
// let go of them (an animated page repaints bands every frame: each
// repaint of a published band used to allocate a fresh image).
const maxRetired = 8

type retiredBand struct {
	img *image.RGBA
	gen uint64 // compositor generation when it was replaced
}

// takeRetired returns a retired band image of rectangle r that the
// compositor can no longer read (pixels undefined), or nil.
func (tc *tileCache) takeRetired(r image.Rectangle, cp *compositor) *image.RGBA {
	if cp == nil || len(tc.retired) == 0 {
		return nil
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	for i, rb := range tc.retired {
		if !cp.releasedLocked(rb.gen) {
			continue
		}
		last := len(tc.retired) - 1
		tc.retired[i] = tc.retired[last]
		tc.retired[last] = retiredBand{}
		tc.retired = tc.retired[:last]
		if rb.img.Rect == r && rb.img.Stride == 4*r.Dx() {
			return rb.img
		}
		return nil // another size (resize): let it go
	}
	return nil
}

// maxBandItems bounds the display items kept per band for partial
// repaints (layout.BandItem is 40 bytes); a band with more is repainted
// whole when it changes.
const maxBandItems = 4096

func bandItemBytes(items []layout.BandItem) int { return 40 * cap(items) }

type tileCache struct {
	ds    *docState
	w     int
	dpr   float64
	sxDev int
	syDev int  // offset of the last tiled frame (device px)
	up    bool // the last scroll went up (prepainted bands go first that way)
	// speed: recent scroll speed (device px/s, smoothed) as of speedAt;
	// fast scrolls prepaint further ahead (prepaintAhead)
	speed   float64
	speedAt time.Time
	ptree   *layout.Tree // tree of the last tiled frame
	loadGen uint64
	bands   map[int]*tileBand
	bytes   int
	clock   uint64
	sel     []geom.Rect
	// vtree is the last tree whose volatile rects were invalidated, vsigs
	// its form control items (painted with that state)
	vtree *layout.Tree
	vsigs map[layout.VolatileRect]bool
	// iso: document extents of the isolated filter groups of isoTree
	// (layout.Tree.IsolatedRects) at display generation isoGen and
	// element scroll generation isoEsc; invalidate grows a rectangle
	// meeting one to all of it
	iso     []geom.Rect
	isoTree *layout.Tree
	isoGen  int
	isoEsc  uint64
	// scratch backs the image of multi-region paints (paintRegions)
	scratch []uint8
	// free holds band images of the bands dropped by the last
	// invalidation reset (recycle), cleared and reused by newBand
	free []*image.RGBA
	// retired: images of published (shared) bands replaced by own(),
	// reused once the compositor cannot read them any more
	retired []retiredBand

	// more: bands remain to prepaint while the page is idle (wantsFrame
	// asks for another rendering step); moreSteps bounds those steps
	more      bool
	moreSteps int
	// plan: the layers in paint order of the last tiled frame
	// (layout.Tree.PaintLayers), planID its identity; nScroll its
	// scrolling layers (1: one scrolling layer, the viewport layers over
	// it, painted as one)
	plan   []layout.PaintLayer
	planID uint64
	// planLo, planHi: the root scroll offsets the plan holds for
	// (CSS px; the compositor keeps to them)
	planLo, planHi float64
	nScroll        int
	// trim: trimming the cache of a quiet page (tiletrim.go; kept
	// across resets)
	trim tileTrim
	// low: low-resolution bands by index (lowres.go)
	low map[int]*lowBand
	// fling: measured costs of fling raster steps (tilefling.go);
	// noPresent: the last tiled frame left presentation to the compositor
	// (requestFrame); skipPresent: the compositor already presented the
	// exact complete frame for this offset (no present or requestFrame).
	fling       flingCosts
	noPresent   bool
	skipPresent bool

	// statistics (tests and benchmarks)
	stats tileStats
}

type tileStats struct {
	frames, direct            int // tiled / directly painted frames
	damaged                   int // direct frames that repainted only what changed (damage.go)
	blits                     int // direct frames shifted for a scroll (damage.go scrollBlit)
	bandsPainted, bandsReused int
	regionsPainted            int
	regionPixels              int // device pixels of the painted regions
	// stationary tiled frames (vpcache.go): recomposited in part, and
	// unchanged (nothing painted)
	vpRegions, vpSkipped int
	trims                int // quiet-page trims (tiletrim.go)
	flingSteps           int // fling raster steps (tilefling.go)
	lowPainted           int // low-resolution bands painted (lowres.go)
	// fallback counts the frames not painted from the tile cache (and
	// so without compositor scrolling) by reason
	fallback map[string]int
}

// countFallback records why a frame was not tiled.
func (s *tileStats) countFallback(why string) {
	if s.fallback == nil {
		s.fallback = map[string]int{}
	}
	if len(s.fallback) < 64 {
		s.fallback[why]++
	}
}

func (tc *tileCache) reset() {
	stats, trim := tc.stats, tc.trim
	*tc = tileCache{stats: stats, trim: trim}
}

// maxFreeBands bounds the band images kept across a recycle.
const maxFreeBands = 8

// recycle is reset for a cache about to be refilled (the page is being
// painted): up to maxFreeBands band images and the scratch buffer are kept
// for reuse instead of being allocated again. They hold pixels of the
// previous state, possibly of another document: newBand clears a band
// image before use, and paintRegions overwrites the scratch fully.
func (tc *tileCache) recycle() {
	free, scratch, w, retired := tc.free, tc.scratch, tc.w, tc.retired
	for _, b := range tc.bands {
		if len(free) >= maxFreeBands {
			break
		}
		if b.img != nil && !b.shared {
			free = append(free, b.img)
		}
	}
	tc.reset()
	tc.free, tc.scratch, tc.w, tc.retired = free, scratch, w, retired
}

// newBand returns a new invalid band of the cache's width, reusing a
// recycled image (cleared) when one fits.
func (tc *tileCache) newBand() *tileBand {
	r := image.Rect(0, 0, tc.w, tileBandDev)
	for len(tc.free) > 0 {
		img := tc.free[len(tc.free)-1]
		tc.free[len(tc.free)-1] = nil
		tc.free = tc.free[:len(tc.free)-1]
		if img.Rect == r && img.Stride == 4*tc.w {
			clear(img.Pix)
			return &tileBand{img: img}
		}
	}
	return &tileBand{img: image.NewRGBA(r)}
}

// bandLayerShift places the scrolling layer of a band in its key (the
// bands of the first scrolling layer are keyed by their index).
const bandLayerShift = 24

// bandKey is the tileCache.bands key of band i of scrolling layer sl.
func bandKey(sl, i int) int { return sl<<bandLayerShift | i }

// bandOf returns the scrolling layer and band index of key.
func bandOf(key int) (sl, i int) { return key >> bandLayerShift, key & (1<<bandLayerShift - 1) }

// scrollLayer returns the plan's scrolling layer sl.
func (tc *tileCache) scrollLayer(sl int) layout.PaintLayer {
	for _, l := range tc.plan {
		if l.Scroll == sl {
			return l
		}
	}
	return layout.PaintLayer{}
}

// verified reports whether band i is rasterized for tree and element
// scroll generation esc in every scrolling layer, with nothing dirty.
func (tc *tileCache) verified(i int, tree *layout.Tree, esc uint64) bool {
	for sl := 0; sl < max(tc.nScroll, 1); sl++ {
		b := tc.bands[bandKey(sl, i)]
		if b == nil || !b.valid || len(b.dirty) > 0 || b.tree != tree || b.scrollGen != esc {
			return false
		}
	}
	return true
}

// bandItems hashes the listed bands of scrolling layer sl.
func (tc *tileCache) bandItems(tree *layout.Tree, sl int, bandCSS float64, bands []int) ([]uint64, [][]layout.BandItem) {
	if tc.nScroll <= 1 {
		return tree.BandItemsFor(bandCSS, bands)
	}
	return tree.LayerBandItemsFor(tc.scrollLayer(sl), bandCSS, bands)
}

// paintScroll paints scrolling layer sl of the part of the document in
// dirty (the band canvas set up).
func (tc *tileCache) paintScroll(c *gfx.Canvas, tree *layout.Tree, sl int, dirty geom.Rect) {
	if tc.nScroll <= 1 {
		tree.PaintScrollLayer(c, dirty)
		return
	}
	// (a backdrop-filter group starting the layer is painted without
	// its backdrop: applied over the layers below when compositing)
	tree.PaintLayerTo(c, dirty, tc.scrollLayer(sl), false)
}

// emptyBand is the image of the bands of upper scrolling layers that
// hold no item (most of them, usually): nothing to paint or composite.
// Never written (shared).
var emptyBand = image.NewRGBA(image.Rectangle{})

// bandFill is the background a band of scrolling layer sl is painted on:
// white for the first, transparent for the layers composited over it.
func bandFill(sl int) uint8 {
	if sl == 0 {
		return 0xff
	}
	return 0
}

// fillBytes sets every byte of b to v at copy speed (a byte loop costs
// about a nanosecond per byte: a video frame's region every frame).
func fillBytes(b []byte, v byte) {
	if len(b) == 0 {
		return
	}
	b[0] = v
	for n := 1; n < len(b); n *= 2 {
		copy(b[n:], b[:n])
	}
}

// paintTiled renders the frame of ds from the tile cache into p.frame.
// content reports changes other than viewport scrolling since the last
// frame. ok is false when the frame must be painted directly.
func (p *Page) paintTiled(ds *docState, tree *layout.Tree, content bool, animRect geom.Rect, animFull bool) bool {
	tc := &p.tiles
	dpr := p.dpr
	w, h := p.devW, p.devH
	sxf, syf := wholeDev(ds.scrollX*dpr), wholeDev(ds.scrollY*dpr)
	why := ""
	var layers []layout.PaintLayer
	var planLo, planHi float64
	switch {
	case p.cfg.NoTileCache || forceDirectPaint.Load():
		why = "disabled"
	case w <= 0 || h <= 0 || !(dpr > 0):
		why = "empty viewport"
	case sxf != math.Trunc(sxf) || syf != math.Trunc(syf) || sxf < 0 || syf < 0 || sxf > 1<<28 || syf > 1<<28:
		why = "fractional scroll offset"
	case int64(w)*tileBandDev*4 > int64(tileBudget)/4:
		why = "viewport too wide"
	default:
		// layers in paint order valid at every scroll offset: the plan
		// does not change while the page scrolls
		_, sh, _, ch := tree.ScrollInfo(nil)
		view := geom.RectXYWH(ds.scrollX, ds.scrollY, float64(w)/dpr, float64(h)/dpr)
		maxY := math.Max(0, sh-ch)
		planLo, planHi = 0, maxY
		var ok bool
		if layers, ok = tree.PaintLayers(view, ds.scrollY, maxY-ds.scrollY); !ok && ch > 0 {
			// else valid over a range around the offset (fixed content
			// sweeping over a blended image further down, too many layers
			// over the whole range), the compositor keeping to it: the
			// larger of a few viewports around the offset and the range
			// where the fixed content stays over all the scrolling content
			// (layout HoistRange: amazon's blended product images below a
			// sticky bar painted before them), then the other, last this
			// offset alone (tiled frames, no compositor scrolls). Bounds
			// are aligned to the viewport height so that the plan, and
			// its memo, hold while the offset moves within a viewport.
			sy := ds.scrollY
			wlo := math.Max(0, math.Floor(sy/ch)*ch-ch)
			whi := math.Min(maxY, wlo+3*ch)
			hlo, hhi := sy, sy
			if up, down := tree.HoistRange(view, sy, maxY-sy); up > 0 || down > 0 {
				hlo = math.Min(sy, math.Max(0, math.Ceil((sy-up)/ch)*ch))
				hhi = math.Max(sy, math.Min(maxY, math.Floor((sy+down)/ch)*ch))
			}
			cands := [3][2]float64{{wlo, whi}, {hlo, hhi}, {sy, sy}}
			if hhi-hlo > whi-wlo {
				cands[0], cands[1] = cands[1], cands[0]
			}
			for _, c := range cands {
				lo, hi := c[0], c[1]
				if !(lo <= sy && sy <= hi) || ok {
					continue
				}
				if layers, ok = tree.PaintLayers(view, sy-lo, hi-sy); ok {
					planLo, planHi = lo, hi
				}
			}
		}
		if !ok {
			why = tree.SplitFailure()
			if why == "" {
				why = "no layer split"
			}
		}
	}
	if why != "" {
		tc.stats.countFallback(why)
		tc.reset()
		p.comp.invalidate()
		p.vpc.invalidate() // (vpcache.go)
		return false
	}
	sxDev, syDev := int(sxf), int(syf)
	if tc.ds != ds || tc.w != w || tc.dpr != dpr || tc.sxDev != sxDev || tc.loadGen != ds.loadGen || animFull || tc.bands == nil {
		tc.recycle()
		tc.ds, tc.w, tc.dpr, tc.sxDev, tc.loadGen = ds, w, dpr, sxDev, ds.loadGen
		tc.bands = map[int]*tileBand{}
	}
	tc.planLo, tc.planHi = planLo, planHi
	nS := 0
	for _, l := range layers {
		if !l.Viewport {
			nS++
		}
	}
	if id := layers[0].Plan(); id != tc.planID {
		// items moved between layers: bands of layers that are gone are
		// dropped, the others verified again (their hashes cover the
		// items of their layer only)
		if nS > 1 || tc.nScroll > 1 {
			for key, b := range tc.bands {
				if sl, _ := bandOf(key); sl >= nS {
					tc.bytes -= len(b.img.Pix) + bandItemBytes(b.items)
					delete(tc.bands, key)
				} else {
					b.tree = nil
				}
			}
		}
		tc.planID = id
	}
	tc.plan, tc.nScroll = layers, nS
	bandCSS := float64(tileBandDev) / dpr
	if tc.isoTree != tree || tc.isoGen != tree.DisplayGen() || tc.isoEsc != ds.elemScrollGen {
		tc.iso, tc.isoTree, tc.isoGen, tc.isoEsc = tree.IsolatedRects(), tree, tree.DisplayGen(), ds.elemScrollGen
	}
	if content || tc.vtree != tree {
		// canvas, frame, form control and inline SVG content is not
		// covered by the band hashes: repaint it whenever it may have
		// changed (any new layout included), except form controls whose
		// rectangle and state signature are those of the last frame
		vs := tree.VolatileItems()
		seen := make(map[layout.VolatileRect]bool, len(vs))
		for _, v := range vs {
			if v.Sig == 0 || !tc.vsigs[v] {
				tc.invalidate(v.Rect)
			}
			if v.Sig != 0 {
				seen[v] = true
			}
		}
		tc.vsigs = seen
		tc.vtree = tree
	}
	if !animRect.Empty() {
		tc.invalidate(animRect)
	}
	ds.syncSelection(tree)
	sel := selectionRects(tree)
	for _, r := range rectsChanged(tc.sel, sel) { // (find.go)
		tc.invalidate(r)
	}
	tc.sel = sel

	if p.frame == nil || p.frame.Rect.Dx() != w || p.frame.Rect.Dy() != h {
		p.frame = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	ds.syncAnimBuffers()
	// bitmaps discarded by the image budget, in the bands about to be shown
	// (not the bands prepainted for the compositor: pinning their images
	// would starve the budget; under image pressure a prepainted band may
	// hold placeholders until its images are decoded again, which
	// invalidates it)
	ds.prepareImages(geom.RectXYWH(ds.scrollX, ds.scrollY-bandCSS, float64(w)/dpr, float64(h)/dpr+2*bandCSS))
	ds.framesPainted = map[*dom.Node]bool{}
	first, last := syDev/tileBandDev, (syDev+h-1)/tileBandDev
	tc.clock++
	frame := p.frame
	// Bands around the viewport are kept rasterized for compositor-side
	// scrolling (compositor.go): at most prepaintPerFrame of them are
	// painted per frame, nearest first, in the direction of the last
	// scroll first.
	now := time.Now()
	scrolled := syDev != tc.syDev
	if scrolled {
		up := syDev < tc.syDev
		if dt := now.Sub(tc.speedAt).Seconds(); dt > 0 && dt < 0.5 && up == tc.up {
			v := math.Abs(float64(syDev-tc.syDev)) / math.Max(dt, 0.008)
			tc.speed = 0.5*tc.speed + 0.5*v
		} else {
			tc.speed = 0
		}
		tc.speedAt = now
		tc.up = up
		tc.syDev = syDev
	} else if now.Sub(tc.speedAt) > 500*time.Millisecond {
		tc.speed = 0
	}
	nAhead := prepaintAhead(tc.speed)
	var pre []int
	// while layout keeps changing (loading), bands verified against the
	// previous tree must be hashed again: one band per frame, ahead only;
	// a page that may render no more frames (no task queued) prepaints
	// more at once
	budget, ahead := prepaintPerFrame, false
	if tree != tc.ptree {
		budget, ahead = 1, true
		tc.ptree = tree
	}
	idle := p.queueLen() == 0
	if idle {
		budget = prepaintIdle
		// an idle page prepaints far ahead, a few bands per rendering
		// step (tc.more asks for the next one): a long script may come
		// next, and the compositor can only show what is rasterized
		nAhead = max(nAhead, prepaintIdleAhead)
	}
	if nAhead > prepaintBands {
		// a fast scroll outruns one band per frame
		budget = max(budget, prepaintPerFrame)
	}
	tc.more = false
	lowJob := -1
	if p.threadedScroll() && ds.parent == nil && prepaintOn {
		_, docH := tree.DocumentSize()
		lastDoc := int(math.Ceil(docH*dpr)) / tileBandDev
		// ahead: prepaintBands bands; behind (usually just scrolled
		// past): one
		fwd, back := last+1, first-1
		step := 1
		if tc.up {
			fwd, back, step = first-1, last+1, -1
		}
		var cand [prepaintMaxAhead + 1]int
		cand[0], cand[1] = fwd, back
		for d := 1; d < nAhead; d++ {
			cand[d+1] = fwd + d*step
		}
		// bands not rasterized at all first, then those to verify or
		// repaint (an animation dirtying the bands just ahead every
		// frame used to take the whole budget, and the bands further
		// ahead were never painted)
		for pass := 0; pass < 2; pass++ {
			for j, i := range cand[:nAhead+1] {
				if i < 0 || i > lastDoc || ahead && j == 1 || len(pre) >= budget {
					continue
				}
				if pass == 0 && !tc.rasterized(i) || pass == 1 && tc.rasterized(i) && !tc.verified(i, tree, ds.elemScrollGen) {
					pre = append(pre, i)
				}
			}
		}
		// bands left to prepaint within prepaintIdleAhead: another
		// rendering step once the page is idle (wantsFrame), at most
		// maxPrepaintSteps in a row without a scroll or content change
		if content || scrolled {
			tc.moreSteps = 0
		}
		if tc.moreSteps < maxPrepaintSteps {
			for d := 0; d < prepaintIdleAhead && !tc.more; d++ {
				i := fwd + d*step
				if i < 0 || i > lastDoc || slices.Contains(pre, i) {
					continue
				}
				// (only bands not rasterized at all: one an animation
				// keeps dirtying, or rasterized for an earlier tree, is
				// shown stale meanwhile and repainted when in view;
				// counting those kept an animated page from ever
				// finishing its prepaint and painting low bands)
				if !tc.rasterized(i) {
					tc.more = true
				}
			}
		}
		// an idle page with its bands ahead prepainted paints low
		// bands further out (lowres.go), one per step
		if idle && lowFill && !tc.more && !slices.ContainsFunc(pre, func(i int) bool { return !tc.rasterized(i) }) && tc.moreSteps < 4*maxPrepaintSteps {
			if lowJob = tc.nextLow(tree, syDev, h, int(math.Ceil(docH*dpr))); lowJob >= 0 {
				tc.more = true
			}
		}
		if tc.more {
			tc.moreSteps++
		}
	}
	// a fling raster step (tilefling.go) paints the bands the
	// compositor is heading for instead of those visible at the loop's
	// offset, and presents no frame of its own
	vFirst, vLast := first, last
	var fstep flingStep
	fling := false
	if _, docH := tree.DocumentSize(); true {
		fstep, fling = p.flingPlan(ds, tree, h, int(math.Ceil(docH*dpr)), now)
	}
	if fling {
		vFirst, vLast = 0, -1
		pre, lowJob = fstep.full, -1
	}
	// Visible bands not verified against this tree and element scroll
	// state are hashed: a cached band whose hash changed is repainted, a
	// band about to be painted records its hash. Bands out of view are
	// verified lazily when they come into view again.
	for sl := 0; sl < nS; sl++ {
		var check []int
		for i := vFirst; i <= vLast; i++ {
			if b := tc.bands[bandKey(sl, i)]; b == nil || !b.valid || b.tree != tree || b.scrollGen != ds.elemScrollGen {
				check = append(check, i)
			}
		}
		for _, i := range pre {
			if b := tc.bands[bandKey(sl, i)]; b == nil || !b.valid || b.tree != tree || b.scrollGen != ds.elemScrollGen {
				check = append(check, i)
			}
		}
		if len(check) == 0 {
			continue
		}
		slices.Sort(check)
		hs, its := tc.bandItems(tree, sl, bandCSS, check)
		for j, i := range check {
			key := bandKey(sl, i)
			b := tc.bands[key]
			if b == nil {
				if sl > 0 {
					b = &tileBand{img: emptyBand, shared: true}
				} else {
					b = tc.newBand()
				}
				tc.bands[key] = b
				tc.bytes += len(b.img.Pix)
			}
			var h uint64
			var items []layout.BandItem
			if j < len(hs) {
				h, items = hs[j], its[j]
			}
			if sl > 0 {
				// an upper layer's band without items has no pixels
				if len(items) == 0 {
					tc.bytes -= len(b.img.Pix) + bandItemBytes(b.items)
					b.img, b.shared, b.valid, b.dirty = emptyBand, true, true, b.dirty[:0]
					b.hash, b.tree, b.scrollGen, b.items = h, tree, ds.elemScrollGen, nil
					continue
				}
				if b.img == emptyBand {
					b.img, b.shared, b.valid = image.NewRGBA(image.Rect(0, 0, tc.w, tileBandDev)), false, false
					tc.bytes += len(b.img.Pix)
				}
			}
			if b.valid && h != b.hash {
				// repaint what changed: the items not matched between
				// the band's old and new item lists
				rects, ok := layout.DiffBandItems(b.items, items)
				if ok && b.items != nil {
					for _, r := range rects {
						tc.invalidateBand(i, b, r)
					}
					if dirtyArea(b.dirty) > b.img.Rect.Dx()*b.img.Rect.Dy()*3/4 {
						b.valid = false
					}
				} else {
					b.valid = false
				}
			}
			if len(items) > maxBandItems {
				items = nil
			}
			tc.bytes += bandItemBytes(items) - bandItemBytes(b.items)
			b.hash, b.tree, b.scrollGen, b.items = h, tree, ds.elemScrollGen, items
		}
	}
	if fling {
		p.flingFinish(ds, tree, fstep, !content && animRect.Empty() && !animFull, first, last, h, nAhead, now)
		return true
	}
	// what the visible bands repaint: with the viewport items that
	// changed, all that differs from the previous frame when it was tiled
	// at this offset (vpcache.go)
	bandDevs, bandOK := p.bandDamage(tc, first, last, syDev)
	visDirty := false
	for sl := 0; sl < nS && !visDirty; sl++ {
		for i := first; i <= last; i++ {
			b := tc.bands[bandKey(sl, i)]
			if b == nil || !b.valid || len(b.dirty) > 0 {
				visDirty = true
				break
			}
		}
	}
	tc.ensureAll(ds, tree, first, last, pre)
	if lowJob >= 0 {
		tc.paintLow(ds, tree, lowJob)
	}
	for sl := 0; sl < nS; sl++ {
		for i := first; i <= last; i++ {
			tc.bands[bandKey(sl, i)].used = tc.clock
		}
	}
	evictFirst, evictLast := first, last
	if p.threadedScroll() && ds.parent == nil && prepaintOn {
		// (bands prepainted in earlier frames stay too)
		evictFirst, evictLast = first-prepaintBands, last+prepaintBands
		if tc.up {
			evictFirst = first - nAhead
		} else {
			evictLast = last + nAhead
		}
	}
	scrollOnly := !content && animRect.Empty() && !animFull
	if mode := p.trySkipLoopPresent(ds, tree, scrollOnly, visDirty); mode != 0 {
		tc.evict(evictFirst, evictLast)
		tc.stats.frames++
		p.noteTiledFrame()
		p.vpc.invalidate()
		p.direct.valid = false
		p.commitCompositor(ds, tree, scrollOnly)
		if mode == skipLoopAlreadyShown {
			tc.skipPresent = true
		} else {
			tc.noPresent = true
		}
		return true
	}
	if p.recompositeStationary(ds, tree, bandDevs, bandOK, animRect) {
		tc.evict(evictFirst, evictLast)
		tc.stats.frames++
		p.noteTiledFrame()
		p.direct.valid = false
		p.commitCompositor(ds, tree, scrollOnly)
		return true
	}
	for i := first; i <= last; i++ {
		b := tc.bands[i]
		y0, y1 := max(i*tileBandDev, syDev), min((i+1)*tileBandDev, syDev+h)
		if frame.Stride == 4*w && b.img.Stride == 4*w {
			copy(frame.Pix[(y0-syDev)*frame.Stride:(y1-syDev)*frame.Stride],
				b.img.Pix[(y0-i*tileBandDev)*b.img.Stride:(y1-i*tileBandDev)*b.img.Stride])
		} else {
			for y := y0; y < y1; y++ {
				fo := (y - syDev) * frame.Stride
				bo := (y - i*tileBandDev) * b.img.Stride
				copy(frame.Pix[fo:fo+4*w], b.img.Pix[bo:bo+4*w])
			}
		}
	}
	tc.evict(evictFirst, evictLast)

	// viewport layer and overlays, as in paintInto
	vw, vh := float64(w)/dpr, float64(h)/dpr
	m := geom.Scale(dpr, dpr).Mul(geom.Translate(-ds.scrollX, -ds.scrollY))
	c := gfx.NewCanvas(frame)
	c.SetMipCache(ds.mipCache())
	c.SetTransform(m)
	if nS > 1 {
		p.composeLayers(ds, tree, nil)
	} else if vc := &p.vlLast; scrollOnly && len(ds.frames) == 0 && vc.valid && !vc.stale && vc.ok && len(vc.segs) == 0 &&
		vc.tree == tree && vc.dgen == tree.DisplayGen() && vc.escGen == ds.elemScrollGen && vc.planID == tc.planID &&
		vc.loadGen == ds.loadGen && vc.sx == ds.scrollX && vc.w == w && vc.h == h && vc.dpr == dpr &&
		ds.scrollY >= vc.lo && ds.scrollY <= vc.hi {
		// reuse the cached viewport layer bitmap (and modelled scrollbar)
		// instead of re-rasterizing sticky/fixed text on every scroll step
		if vc.vl != nil {
			at := vc.at
			if vc.sticky.on {
				at.Y += int(math.Round((vc.sticky.vpY(ds.scrollY) - vc.sticky.refY) * dpr))
			}
			compositeOver(frame, vc.vl, at)
		}
		if vc.bar.show {
			vc.bar.paint(gfx.NewCanvas(frame), dpr, ds.scrollX, ds.scrollY)
		}
		if vc.bar.hbar != nil {
			compositeOver(frame, vc.bar.hbar, vc.bar.hbarAt)
		}
	} else {
		c.Save()
		tree.PaintViewportLayer(c, geom.RectXYWH(ds.scrollX, ds.scrollY-layout.BandMargin, vw, vh+2*layout.BandMargin))
		c.Restore()
	}
	ds.paintFrames(c)
	c = gfx.NewCanvas(frame)
	c.SetTransform(m)
	ds.paintEditing(c)
	c = gfx.NewCanvas(frame)
	c.SetTransform(geom.Scale(dpr, dpr))
	ds.paintPopup(c)
	tc.stats.frames++
	p.noteTiledFrame()
	p.recordStationary(ds, tree) // (vpcache.go)
	p.direct.valid = false       // frame no longer what a direct paint left (damage.go)
	p.commitCompositor(ds, tree, scrollOnly)
	return true
}

// ensureAll paints the missing, invalid and dirty parts of bands
// first..last. Everything to repaint is painted with one layout paint
// (one display-list walk, one parallel rasterization) over a scratch
// image spanning those bands, clipped to the union of the regions.
func (tc *tileCache) ensureAll(ds *docState, tree *layout.Tree, first, last int, extra []int) {
	var jobs []bandRegion
	idx := make([]int, 0, last-first+1+len(extra))
	for i := first; i <= last; i++ {
		idx = append(idx, i)
	}
	idx = append(idx, extra...)
	slices.Sort(idx)
	for sl := 0; sl < max(tc.nScroll, 1); sl++ {
		for _, i := range idx {
			key := bandKey(sl, i)
			b := tc.bands[key]
			if b == nil {
				b = tc.newBand()
				tc.bands[key] = b
				tc.bytes += len(b.img.Pix)
			}
			switch {
			case !b.valid:
				tc.own(b, true, &ds.p.comp)
				jobs = append(jobs, bandRegion{sl, i, b, b.img.Rect})
				tc.stats.bandsPainted++
			case len(b.dirty) > 0:
				full := len(b.dirty) == 1 && b.dirty[0] == b.img.Rect
				tc.own(b, full, &ds.p.comp)
				for _, r := range b.dirty {
					jobs = append(jobs, bandRegion{sl, i, b, r})
					tc.stats.regionsPainted++
					tc.stats.regionPixels += r.Dx() * r.Dy()
				}
			default:
				tc.stats.bandsReused++
			}
		}
	}
	var failed []bandRegion
	for lo := 0; lo < len(jobs); {
		// one batch per scrolling layer
		hi := lo + 1
		for hi < len(jobs) && jobs[hi].sl == jobs[lo].sl {
			hi++
		}
		batch := jobs[lo:hi]
		switch {
		case len(batch) == 1 || !batchBandPaints:
			for _, j := range batch {
				if !tc.paintBand(ds, tree, j.sl, j.i, j.b, j.r, rasterWorkers()) {
					failed = append(failed, j)
				}
			}
		default:
			if !tc.paintRegions(ds, tree, batch) {
				failed = append(failed, batch...)
			}
		}
		lo = hi
	}
	for _, j := range jobs {
		j.b.valid, j.b.dirty = true, j.b.dirty[:0]
	}
	// A panic while rasterizing in parallel leaves a region partially
	// painted: repaint it directly (where the painter contains panics as
	// in an uncached frame) and paint the band again in the next frame,
	// once; if that fails too, the direct paint is kept.
	retry := map[*tileBand]bool{}
	for _, j := range failed {
		tc.paintBand(ds, tree, j.sl, j.i, j.b, j.r, 1)
		retry[j.b] = !j.b.failed
	}
	for _, j := range jobs {
		b := j.b
		r, ok := retry[b]
		b.failed = ok && r
		if b.failed {
			b.valid = false
		}
	}
}

// replayFailed reports whether a canvas' parallel rasterization panicked
// (a variable for tests).
var replayFailed = (*gfx.Canvas).ReplayFailed

// batchBandPaints makes ensureAll paint all regions of a frame at once
// (a variable for tests and comparisons).
var batchBandPaints = true

// bandRegion is a region (band-local device pixels) of band i of
// scrolling layer sl to repaint.
type bandRegion struct {
	sl, i int
	b     *tileBand
	r     image.Rectangle
}

// paintRegions paints several band regions (in band order) with one
// layout paint into tc.scratch, then copies them into their bands.
// ok is false when rasterization failed (the regions may be partially
// painted).
func (tc *tileCache) paintRegions(ds *docState, tree *layout.Tree, jobs []bandRegion) (ok bool) {
	i0, i1 := jobs[0].i, jobs[len(jobs)-1].i
	w, hh := tc.w, (i1-i0+1)*tileBandDev
	if n := 4 * w * hh; cap(tc.scratch) < n {
		tc.scratch = make([]uint8, n)
	}
	img := &image.RGBA{Pix: tc.scratch[:4*w*hh], Stride: 4 * w, Rect: image.Rect(0, 0, w, hh)}
	sl := jobs[0].sl
	fill := bandFill(sl)
	var clip gfx.Path
	var u image.Rectangle
	area := 0
	for _, j := range jobs {
		r := j.r.Intersect(j.b.img.Rect).Add(image.Pt(0, (j.i-i0)*tileBandDev))
		if r.Empty() {
			continue
		}
		clip.Rect(float64(r.Min.X), float64(r.Min.Y), float64(r.Dx()), float64(r.Dy()))
		u = u.Union(r)
		area += r.Dx() * r.Dy()
	}
	if u.Empty() {
		return true
	}
	rectClip := area == u.Dx()*u.Dy()
	if !rectClip {
		// Non-rectangular union: seed scratch with the bands' existing
		// pixels so painting sees the surrounding band pixels outside
		// the dirty sub-regions.
		for i := i0; i <= i1; i++ {
			rows := img.Pix[(i-i0)*tileBandDev*img.Stride : (i-i0+1)*tileBandDev*img.Stride]
			if b := tc.bands[bandKey(sl, i)]; b != nil && len(b.img.Pix) == len(rows) {
				copy(rows, b.img.Pix)
			} else {
				fillBytes(rows, fill)
			}
		}
		for _, j := range jobs {
			r := j.r.Intersect(j.b.img.Rect).Add(image.Pt(0, (j.i-i0)*tileBandDev))
			for y := r.Min.Y; y < r.Max.Y; y++ {
				fillBytes(img.Pix[img.PixOffset(r.Min.X, y):img.PixOffset(r.Max.X, y)], fill)
			}
		}
	} else if u == img.Rect {
		fillBytes(img.Pix, fill)
	} else {
		// Disjoint regions tile their bounding rectangle u and c.ClipRect(u)
		// confines all reads and writes to u: skip copying unchanged bands.
		for y := u.Min.Y; y < u.Max.Y; y++ {
			fillBytes(img.Pix[img.PixOffset(u.Min.X, y):img.PixOffset(u.Max.X, y)], fill)
		}
	}
	dpr := tc.dpr
	c := gfx.NewCanvas(img)
	c.SetMipCache(ds.mipCache())
	switch {
	case rectClip && u == img.Rect:
	case rectClip:
		// the regions (disjoint) tile their bounds: a rectangle
		c.ClipRect(geom.Rect{Min: geom.Pt(float64(u.Min.X), float64(u.Min.Y)), Max: geom.Pt(float64(u.Max.X), float64(u.Max.Y))})
	default:
		c.ClipPath(&clip, gfx.NonZero)
	}
	c.SetTransform(geom.Matrix{A: dpr, D: dpr, E: -float64(tc.sxDev), F: -float64(i0 * tileBandDev)})
	top := float64(i0*tileBandDev+u.Min.Y) / dpr
	bot := float64(i0*tileBandDev+u.Max.Y) / dpr
	left := float64(tc.sxDev+u.Min.X) / dpr
	right := float64(tc.sxDev+u.Max.X) / dpr
	c.BeginParallel(rasterWorkers())
	c.Save()
	tc.paintScroll(c, tree, sl, geom.Rect{Min: geom.Pt(left, top-layout.BandMargin), Max: geom.Pt(right, bot+layout.BandMargin)})
	c.Restore()
	c.Flush()
	if replayFailed(c) {
		return false
	}
	for _, j := range jobs {
		r := j.r.Intersect(j.b.img.Rect)
		off := (j.i - i0) * tileBandDev
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(j.b.img.Pix[j.b.img.PixOffset(r.Min.X, y):j.b.img.PixOffset(r.Max.X, y)],
				img.Pix[img.PixOffset(r.Min.X, y+off):img.PixOffset(r.Max.X, y+off)])
		}
	}
	return true
}

// paintBand paints region (band-local device pixels) of band i,
// rasterizing on up to workers goroutines. ok is false when parallel
// rasterization failed (the region may be partially painted).
func (tc *tileCache) paintBand(ds *docState, tree *layout.Tree, sl, i int, b *tileBand, region image.Rectangle, workers int) (ok bool) {
	img := b.img
	region = region.Intersect(img.Rect)
	if region.Empty() {
		return true
	}
	fill := bandFill(sl)
	for y := region.Min.Y; y < region.Max.Y; y++ {
		row := img.Pix[img.PixOffset(region.Min.X, y):img.PixOffset(region.Max.X, y)]
		for j := range row {
			row[j] = fill
		}
	}
	dpr := tc.dpr
	c := gfx.NewCanvas(img)
	c.SetMipCache(ds.mipCache())
	if region != img.Rect {
		c.ClipRect(geom.Rect{Min: geom.Pt(float64(region.Min.X), float64(region.Min.Y)), Max: geom.Pt(float64(region.Max.X), float64(region.Max.Y))})
	}
	// the same matrix as scale(dpr)·translate(-scroll) for a scroll offset
	// of i*tileBandDev device pixels (exact: whole numbers)
	c.SetTransform(geom.Matrix{A: dpr, D: dpr, E: -float64(tc.sxDev), F: -float64(i * tileBandDev)})
	top := float64(i*tileBandDev+region.Min.Y) / dpr
	bot := float64(i*tileBandDev+region.Max.Y) / dpr
	left := float64(tc.sxDev+region.Min.X) / dpr
	right := float64(tc.sxDev+region.Max.X) / dpr
	c.BeginParallel(workers)
	c.Save()
	tc.paintScroll(c, tree, sl, geom.Rect{Min: geom.Pt(left, top-layout.BandMargin), Max: geom.Pt(right, bot+layout.BandMargin)})
	c.Restore()
	c.Flush()
	return workers < 2 || !replayFailed(c)
}

// parallelRaster enables striped parallel rasterization of band and
// frame paints (gfx.Canvas.BeginParallel: layout records the band's
// drawing on the event loop, then the stripes are rasterized on all
// cores; pixel-identical to direct painting). A variable for tests.
var parallelRaster = true

// rasterWorkers returns the rasterization goroutines for one paint.
func rasterWorkers() int {
	if !parallelRaster {
		return 1
	}
	return runtime.GOMAXPROCS(0)
}

// recheck makes the next tiled frame of ds verify every cached band's
// hash again (the tree was updated in place, e.g. by RestylePaint).
func (tc *tileCache) recheck(ds *docState) {
	if tc.ds != ds {
		return
	}
	for _, b := range tc.bands {
		b.tree = nil
	}
	tc.vtree = nil
}

// invalidate marks the document rectangle r for repainting.
func (tc *tileCache) invalidate(r geom.Rect) {
	if len(tc.bands) == 0 || r.Empty() || !finiteRectE(r) {
		return
	}
	for _, e := range tc.iso {
		// a change inside an isolated filter group (a canvas, an
		// animated image, a selection) changes its whole filtered extent
		if r.Min.X < e.Max.X && e.Min.X < r.Max.X && r.Min.Y < e.Max.Y && e.Min.Y < r.Max.Y {
			r = r.Union(e)
		}
	}
	for key, b := range tc.bands {
		if b.valid {
			_, i := bandOf(key)
			tc.invalidateBand(i, b, r)
		}
	}
}

// invalidateBand marks the part of document rectangle r in band i for
// repainting.
func (tc *tileCache) invalidateBand(i int, b *tileBand, r geom.Rect) {
	if r.Empty() || !finiteRectE(r) {
		return
	}
	dpr := tc.dpr
	x0 := int(math.Floor(math.Max(r.Min.X*dpr, -1e9))) - tc.sxDev - 1
	x1 := int(math.Ceil(math.Min(r.Max.X*dpr, 1e9))) - tc.sxDev + 1
	y0 := int(math.Floor(math.Max(r.Min.Y*dpr, -1e9))) - 1
	y1 := int(math.Ceil(math.Min(r.Max.Y*dpr, 1e9))) + 1
	top := i * tileBandDev
	if y1 <= top || y0 >= top+tileBandDev {
		return
	}
	local := image.Rect(x0, y0-top, x1, y1-top).Intersect(b.img.Rect)
	if !local.Empty() {
		b.addDirty(local)
	}
}

// maxDirtyRects bounds the separately repainted regions of a band.
const maxDirtyRects = 8

// addDirty adds r to the band's dirty regions, keeping them disjoint:
// regions r overlaps (or touches) are merged with it, and past
// maxDirtyRects the two regions whose union adds the least area are.
// Repainting a few small regions costs less than their bounding box
// (hover changes far apart in one band, form controls in a row).
func (b *tileBand) addDirty(r image.Rectangle) {
	for {
		merged := false
		for i := 0; i < len(b.dirty); i++ {
			d := b.dirty[i]
			if d.Min.X <= r.Max.X && r.Min.X <= d.Max.X && d.Min.Y <= r.Max.Y && r.Min.Y <= d.Max.Y {
				r = r.Union(d)
				b.dirty[i] = b.dirty[len(b.dirty)-1]
				b.dirty = b.dirty[:len(b.dirty)-1]
				merged = true
				break
			}
		}
		if !merged {
			break
		}
	}
	b.dirty = append(b.dirty, r)
	for len(b.dirty) > maxDirtyRects {
		bi, bj, best := 0, 1, -1
		for i := range b.dirty {
			for j := i + 1; j < len(b.dirty); j++ {
				u := b.dirty[i].Union(b.dirty[j])
				if add := u.Dx()*u.Dy() - b.dirty[i].Dx()*b.dirty[i].Dy() - b.dirty[j].Dx()*b.dirty[j].Dy(); best < 0 || add < best {
					bi, bj, best = i, j, add
				}
			}
		}
		u := b.dirty[bi].Union(b.dirty[bj])
		b.dirty[bj] = b.dirty[len(b.dirty)-1]
		b.dirty = b.dirty[:len(b.dirty)-1]
		b.dirty[bi] = b.dirty[len(b.dirty)-1]
		b.dirty = b.dirty[:len(b.dirty)-1]
		b.addDirty(u) // the union may overlap others
	}
}

func dirtyArea(rs []image.Rectangle) int {
	a := 0
	for _, r := range rs {
		a += r.Dx() * r.Dy()
	}
	return a
}

func finiteRectE(r geom.Rect) bool {
	for _, v := range [4]float64{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}

// evict drops least recently used bands outside [first, last] until the
// cache fits its budget.
func (tc *tileCache) evict(first, last int) {
	for tc.bytes > tileBudget {
		victim, oldest := 0, uint64(math.MaxUint64)
		found := false
		for key, b := range tc.bands {
			if _, i := bandOf(key); i >= first && i <= last {
				continue
			}
			if b.used < oldest {
				victim, oldest, found = key, b.used, true
			}
		}
		if !found {
			return
		}
		tc.bytes -= len(tc.bands[victim].img.Pix) + bandItemBytes(tc.bands[victim].items)
		delete(tc.bands, victim)
	}
}

// selectionRects returns the document rectangles painted by the tree's
// selection highlight (grown by the glyph overhang), followed by those of
// the find-in-page highlights (find.go; a cached slice when there is no
// selection: callers must not modify the result).
func selectionRects(t *layout.Tree) []geom.Rect {
	s := t.Selection
	if s == nil {
		return t.HighlightDamage(1)
	}
	rs := t.RangeRects(s.StartNode, s.StartOffset, s.EndNode, s.EndOffset)
	for i, r := range rs {
		rs[i] = r.Inset(-selInk, -selInk, -selInk, -selInk)
	}
	return append(rs, t.HighlightDamage(1)...)
}

func rectsEqual(a, b []geom.Rect) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// diffRect returns the bounding box of the pixels of f that differ from
// prev (same bounds).
func diffRect(prev, f *image.RGBA) image.Rectangle {
	return diffRectIn(prev, f, f.Rect)
}

// diffRectIn is diffRect for the pixels inside r only (prev and f have
// the same bounds, with their origin at 0,0).
func diffRectIn(prev, f *image.RGBA, r image.Rectangle) image.Rectangle {
	r = r.Intersect(f.Rect)
	if r.Empty() {
		return image.Rectangle{}
	}
	w := r.Dx()
	n := 4 * w
	xOff := 4 * r.Min.X
	y0 := -1
	for y := r.Min.Y; y < r.Max.Y; y++ {
		fo := y*f.Stride + xOff
		po := y*prev.Stride + xOff
		if !bytes.Equal(f.Pix[fo:fo+n], prev.Pix[po:po+n]) {
			y0 = y
			break
		}
	}
	if y0 < 0 {
		return image.Rectangle{}
	}
	y1 := y0 + 1
	for y := r.Max.Y - 1; y > y0; y-- {
		fo := y*f.Stride + xOff
		po := y*prev.Stride + xOff
		if !bytes.Equal(f.Pix[fo:fo+n], prev.Pix[po:po+n]) {
			y1 = y + 1
			break
		}
	}
	x0, x1 := w, 0
	for y := y0; y < y1; y++ {
		fo := y*f.Stride + xOff
		po := y*prev.Stride + xOff
		row := f.Pix[fo : fo+n]
		prow := prev.Pix[po : po+n]
		if x0 > 0 {
			lim := x0 * 4
			if !bytes.Equal(row[:lim], prow[:lim]) {
				x0 = firstDiffByte(row[:lim], prow[:lim]) / 4
			}
		}
		if x1 < w {
			start := x1 * 4
			if !bytes.Equal(row[start:n], prow[start:n]) {
				x1 = (start+lastDiffByte(row[start:n], prow[start:n]))/4 + 1
			}
		}
		if x0 == 0 && x1 == w {
			break
		}
	}
	return image.Rect(r.Min.X+x0, y0, r.Min.X+x1, y1)
}

func firstDiffByte(a, b []byte) int {
	i := 0
	for ; i+8 <= len(a); i += 8 {
		if binary.LittleEndian.Uint64(a[i:]) != binary.LittleEndian.Uint64(b[i:]) {
			break
		}
	}
	for i < len(a) && a[i] == b[i] {
		i++
	}
	return i
}

func lastDiffByte(a, b []byte) int {
	j := len(a)
	for ; j >= 8; j -= 8 {
		if binary.LittleEndian.Uint64(a[j-8:j]) != binary.LittleEndian.Uint64(b[j-8:j]) {
			break
		}
	}
	for j--; j >= 0 && a[j] == b[j]; j-- {
	}
	return j
}
