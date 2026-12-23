package engine

import (
	"bytes"
	"image"
	"math"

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
//   - selection changes: the old and new selection rectangles;
//   - animated images: their boxes (animRect); background animations and
//     subresource arrivals (ds.loadGen) drop the whole cache;
//   - content that painting reads outside the layout tree (canvas
//     bitmaps, frame documents, form control values, inline SVG):
//     layout.Tree.VolatileRects, on every content change and new tree;
//   - viewport size, zoom and horizontal scroll changes drop the cache.
//
// When the display list cannot be split (fixed content interleaved with
// scrolling content, filters, background-attachment: fixed) or the scroll
// offset is not a whole number of device pixels, the frame is painted
// directly as before. Cached rendering is pixel-identical to direct
// rendering (TestTileCachePixelEquality).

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
	dirty image.Rectangle // band-local region to repaint (valid bands)
	used  uint64

	// layout tree and element scroll generation the hash was computed
	// for (painting happens with the same state), and the band's items
	// then (to repaint only what a new tree changes)
	tree      *layout.Tree
	scrollGen uint64
	items     []layout.BandItem
}

type tileCache struct {
	ds      *docState
	w       int
	dpr     float64
	sxDev   int
	loadGen uint64
	bands   map[int]*tileBand
	bytes   int
	clock   uint64
	sel     []geom.Rect
	// vtree is the last tree whose volatile rects were invalidated
	vtree *layout.Tree

	// statistics (tests and benchmarks)
	stats tileStats
}

type tileStats struct {
	frames, direct            int // tiled / directly painted frames
	bandsPainted, bandsReused int
	regionsPainted            int
	regionPixels              int // device pixels of the painted regions
}

func (tc *tileCache) reset() {
	stats := tc.stats
	*tc = tileCache{stats: stats}
}

// paintTiled renders the frame of ds from the tile cache into p.frame.
// content reports changes other than viewport scrolling since the last
// frame. ok is false when the frame must be painted directly.
func (p *Page) paintTiled(ds *docState, tree *layout.Tree, content bool, animRect geom.Rect, animFull bool) bool {
	tc := &p.tiles
	dpr := p.dpr
	w, h := p.devW, p.devH
	sxf, syf := ds.scrollX*dpr, ds.scrollY*dpr
	if p.cfg.NoTileCache || w <= 0 || h <= 0 || !(dpr > 0) ||
		sxf != math.Trunc(sxf) || syf != math.Trunc(syf) || sxf < 0 || syf < 0 || sxf > 1<<28 || syf > 1<<28 ||
		int64(w)*tileBandDev*4 > int64(tileBudget)/4 || !tree.ScrollLayerSplit() {
		tc.reset()
		return false
	}
	sxDev, syDev := int(sxf), int(syf)
	if tc.ds != ds || tc.w != w || tc.dpr != dpr || tc.sxDev != sxDev || tc.loadGen != ds.loadGen || animFull || tc.bands == nil {
		tc.reset()
		tc.ds, tc.w, tc.dpr, tc.sxDev, tc.loadGen = ds, w, dpr, sxDev, ds.loadGen
		tc.bands = map[int]*tileBand{}
	}
	bandCSS := float64(tileBandDev) / dpr
	if content || tc.vtree != tree {
		// canvas, frame, form control and inline SVG content is not
		// covered by the band hashes: repaint it whenever it may have
		// changed (any new layout included)
		for _, r := range tree.VolatileRects() {
			tc.invalidate(r)
		}
		tc.vtree = tree
	}
	if !animRect.Empty() {
		tc.invalidate(animRect)
	}
	ds.syncSelection(tree)
	sel := selectionRects(tree)
	if !rectsEqual(sel, tc.sel) {
		for _, r := range tc.sel {
			tc.invalidate(r)
		}
		for _, r := range sel {
			tc.invalidate(r)
		}
		tc.sel = sel
	}

	if p.frame == nil || p.frame.Rect.Dx() != w || p.frame.Rect.Dy() != h {
		p.frame = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	ds.syncAnimBuffers()
	// bitmaps discarded by the image budget, in the bands about to be shown
	ds.prepareImages(geom.RectXYWH(ds.scrollX, ds.scrollY-bandCSS, float64(w)/dpr, float64(h)/dpr+2*bandCSS))
	ds.framesPainted = map[*dom.Node]bool{}
	first, last := syDev/tileBandDev, (syDev+h-1)/tileBandDev
	tc.clock++
	frame := p.frame
	// Visible bands not verified against this tree and element scroll
	// state are hashed: a cached band whose hash changed is repainted, a
	// band about to be painted records its hash. Bands out of view are
	// verified lazily when they come into view again.
	var check []int
	for i := first; i <= last; i++ {
		if b := tc.bands[i]; b == nil || !b.valid || b.tree != tree || b.scrollGen != ds.elemScrollGen {
			check = append(check, i)
		}
	}
	if len(check) > 0 {
		hs, its := tree.BandItemsFor(bandCSS, check)
		for j, i := range check {
			b := tc.bands[i]
			if b == nil {
				b = &tileBand{img: image.NewRGBA(image.Rect(0, 0, tc.w, tileBandDev))}
				tc.bands[i] = b
				tc.bytes += len(b.img.Pix)
			}
			var h uint64
			var items []layout.BandItem
			if j < len(hs) {
				h, items = hs[j], its[j]
			}
			if b.valid && h != b.hash {
				// repaint what changed: the items not matched between
				// the band's old and new item lists
				rects, ok := layout.DiffBandItems(b.items, items)
				if ok && b.items != nil {
					for _, r := range rects {
						tc.invalidateBand(i, b, r)
					}
					if b.dirty.Dx()*b.dirty.Dy() > b.img.Rect.Dx()*b.img.Rect.Dy()*3/4 {
						b.valid = false
					}
				} else {
					b.valid = false
				}
			}
			b.hash, b.tree, b.scrollGen, b.items = h, tree, ds.elemScrollGen, items
		}
	}
	for i := first; i <= last; i++ {
		b := tc.ensure(ds, tree, i)
		b.used = tc.clock
		y0, y1 := max(i*tileBandDev, syDev), min((i+1)*tileBandDev, syDev+h)
		for y := y0; y < y1; y++ {
			fo := (y - syDev) * frame.Stride
			bo := (y - i*tileBandDev) * b.img.Stride
			copy(frame.Pix[fo:fo+4*w], b.img.Pix[bo:bo+4*w])
		}
	}
	tc.evict(first, last)

	// viewport layer and overlays, as in paintInto
	vw, vh := float64(w)/dpr, float64(h)/dpr
	m := geom.Scale(dpr, dpr).Mul(geom.Translate(-ds.scrollX, -ds.scrollY))
	c := gfx.NewCanvas(frame)
	c.SetMipCache(ds.mipCache())
	c.SetTransform(m)
	c.Save()
	tree.PaintViewportLayer(c, geom.RectXYWH(ds.scrollX, ds.scrollY-layout.BandMargin, vw, vh+2*layout.BandMargin))
	c.Restore()
	ds.paintFrames(c)
	c = gfx.NewCanvas(frame)
	c.SetTransform(m)
	ds.paintEditing(c)
	c.SetTransform(geom.Scale(dpr, dpr))
	ds.paintPopup(c)
	tc.stats.frames++
	return true
}

// ensure returns band i, painted and up to date.
func (tc *tileCache) ensure(ds *docState, tree *layout.Tree, i int) *tileBand {
	b := tc.bands[i]
	if b == nil {
		b = &tileBand{img: image.NewRGBA(image.Rect(0, 0, tc.w, tileBandDev))}
		tc.bands[i] = b
		tc.bytes += len(b.img.Pix)
	}
	if !b.valid {
		tc.paintBand(ds, tree, i, b, b.img.Rect)
		b.valid, b.dirty = true, image.Rectangle{}
		tc.stats.bandsPainted++
		return b
	}
	if !b.dirty.Empty() {
		tc.paintBand(ds, tree, i, b, b.dirty)
		tc.stats.regionsPainted++
		tc.stats.regionPixels += b.dirty.Dx() * b.dirty.Dy()
		b.dirty = image.Rectangle{}
		return b
	}
	tc.stats.bandsReused++
	return b
}

// paintBand paints region (band-local device pixels) of band i.
func (tc *tileCache) paintBand(ds *docState, tree *layout.Tree, i int, b *tileBand, region image.Rectangle) {
	img := b.img
	region = region.Intersect(img.Rect)
	if region.Empty() {
		return
	}
	for y := region.Min.Y; y < region.Max.Y; y++ {
		row := img.Pix[img.PixOffset(region.Min.X, y):img.PixOffset(region.Max.X, y)]
		for j := range row {
			row[j] = 0xff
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
	c.Save()
	tree.PaintScrollLayer(c, geom.Rect{Min: geom.Pt(left, top-layout.BandMargin), Max: geom.Pt(right, bot+layout.BandMargin)})
	c.Restore()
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
	for i, b := range tc.bands {
		if b.valid {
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
		b.dirty = b.dirty.Union(local)
	}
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
		for i, b := range tc.bands {
			if i >= first && i <= last {
				continue
			}
			if b.used < oldest {
				victim, oldest, found = i, b.used, true
			}
		}
		if !found {
			return
		}
		tc.bytes -= len(tc.bands[victim].img.Pix)
		delete(tc.bands, victim)
	}
}

// selectionRects returns the document rectangles painted by the tree's
// selection highlight (grown by the glyph overhang).
func selectionRects(t *layout.Tree) []geom.Rect {
	s := t.Selection
	if s == nil {
		return nil
	}
	rs := t.RangeRects(s.StartNode, s.StartOffset, s.EndNode, s.EndOffset)
	for i, r := range rs {
		rs[i] = r.Inset(-selInk, -selInk, -selInk, -selInk)
	}
	return rs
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

// frameDiff returns the bounding box of the pixels of p.frame that differ
// from the last delivered frame and records the frame as delivered.
func (p *Page) frameDiff() image.Rectangle {
	f := p.frame
	if p.prevFrame == nil || p.prevFrame.Rect != f.Rect {
		p.prevFrame = image.NewRGBA(f.Rect)
		copy(p.prevFrame.Pix, f.Pix)
		return f.Rect
	}
	prev := p.prevFrame
	w, h := f.Rect.Dx(), f.Rect.Dy()
	n := 4 * w
	y0, y1, x0, x1 := -1, -1, w, 0
	for y := 0; y < h; y++ {
		row := f.Pix[y*f.Stride : y*f.Stride+n]
		prow := prev.Pix[y*prev.Stride : y*prev.Stride+n]
		if bytes.Equal(row, prow) {
			continue
		}
		if y0 < 0 {
			y0 = y
		}
		y1 = y + 1
		if x0 > 0 {
			i := 0
			for i < n && row[i] == prow[i] {
				i++
			}
			x0 = min(x0, i/4)
		}
		if x1 < w {
			j := n - 1
			for j >= 0 && row[j] == prow[j] {
				j--
			}
			x1 = max(x1, j/4+1)
		}
	}
	if y0 < 0 {
		return image.Rectangle{}
	}
	r := image.Rect(x0, y0, x1, y1)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		o := y*f.Stride + 4*r.Min.X
		copy(prev.Pix[o:o+4*r.Dx()], f.Pix[o:o+4*r.Dx()])
	}
	return r
}
