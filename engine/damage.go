package engine

import (
	"image"
	"math"
	"sync/atomic"

	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout"
)

// Damage-tracked direct painting.
//
// When the tile cache cannot be used (tiles.go: the display list does not
// split into a scrolling and a viewport layer at this scroll offset, or
// the offset is not a whole number of device pixels), frames are painted
// directly into p.frame. Between two such frames with the same viewport
// scroll offset, only what changed is repainted: the display items that
// may paint in the viewport are summarised per frame (layout.ViewItems:
// a hash per item, both layers, with its effect groups), and the
// rectangles of the items that differ (layout.DiffBandItems) are
// repainted, with the items whose pixels come from outside the tree
// (layout.ViewVolatile: canvas, frames, form controls, inline SVG), the
// animated image boxes (animRect) and selection changes. A page that
// animates a few boxes forever (skeleton loaders, spinners) then repaints
// those boxes instead of the viewport. Damaged frames are pixel-identical
// to full paints (TestTileCacheRandomMutations, direct mode): a region
// touching a group with a blur or drop-shadow filter (its pixels depend
// on what is around), a large damage area, editing overlays that cannot
// be bounded (select popups; overlaydmg.go), a horizontal or large
// scroll, a viewport or DPR change and image arrivals (ds.loadGen) all
// repaint the whole frame. A
// vertical scroll by whole device rows shifts the frame instead
// (scrollBlit).

// directCache describes the content of p.frame after a direct paint.
type directCache struct {
	valid   bool
	ds      *docState
	sx, sy  float64 // viewport scroll offset of the frame (also when not valid)
	dpr     float64
	w, h    int
	loadGen uint64
	tree    *layout.Tree
	dgen    int    // tree.DisplayGen() of items
	escGen  uint64 // ds.elemScrollGen of items
	items   []layout.BandItem
	fragile []geom.Rect
	sel     []geom.Rect
	vsigs   map[layout.VolatileRect]bool
	ovl     []geom.Rect // overlay bounds painted (overlaydmg.go)
	ovlPh   int         // caret blink phase painted
	ovlSt   overlayState
}

// damageMaxArea is the fraction of the viewport above which a damaged
// frame is painted whole (one walk of the display list either way).
const damageMaxArea = 0.6

// forceDirectPaint makes paintTiled decline every frame (tests of the
// damage-tracked direct path). Atomic: tests set it while page loops
// paint.
var forceDirectPaint atomic.Bool

// overlaysActive reports whether engine overlays that the item hashes do
// not describe may be painted (text field caret and selection, IME
// preedit, contenteditable caret, select popup).
func (ds *docState) overlaysActive() bool {
	in := &ds.in
	return in.editNode != nil || in.ceHost != nil || in.cb || in.popup != nil || ds.p.plat.ime.active || ds.spellMarkersActive()
}

// directView is the document rectangle a direct paint culls with (as
// paintInto).
func (p *Page) directView(ds *docState) geom.Rect {
	vw, vh := float64(p.devW)/p.dpr, float64(p.devH)/p.dpr
	return geom.RectXYWH(ds.scrollX, ds.scrollY-layout.BandMargin, vw, vh+2*layout.BandMargin)
}

// paintDamaged repaints the parts of p.frame that changed since the last
// direct paint. It reports false when the frame must be painted whole
// (then recordDirect describes the new frame).
func (p *Page) paintDamaged(ds *docState, tree *layout.Tree, content bool, animRect geom.Rect, animFull bool) bool {
	dc := &p.direct
	w, h, dpr := p.devW, p.devH, p.dpr
	if !dc.valid || dc.ds != ds || dc.sx != ds.scrollX || dc.dpr != dpr || dc.w != w || dc.h != h ||
		dc.loadGen != ds.loadGen || animFull || p.cfg.NoTileCache || p.frame == nil || p.frame.Rect.Dx() != w ||
		p.frame.Rect.Dy() != h {
		return false
	}
	ovl, ok := ds.overlayBounds(tree) // (overlaydmg.go)
	if !ok {
		return false
	}
	// a vertical scroll by a whole number of device rows shifts the
	// frame (scrollBlit)
	dyDev := 0
	if dc.sy != ds.scrollY {
		d := (ds.scrollY - dc.sy) * dpr
		if !scrollBlit || d != math.Trunc(d) || math.Abs(d) >= damageMaxArea*float64(h) || ds.scrollY*dpr != math.Trunc(ds.scrollY*dpr) {
			return false
		}
		dyDev = int(d)
	}
	view := p.directView(ds)
	items, fragile := dc.items, dc.fragile
	var rects []geom.Rect
	if dyDev != 0 || tree != dc.tree || tree.DisplayGen() != dc.dgen || dc.dgen == 0 || ds.elemScrollGen != dc.escGen {
		var ok bool
		items, fragile, ok = tree.ViewItems(view)
		if !ok {
			return false
		}
		if dyDev != 0 && (len(fragile) > 0 || len(dc.fragile) > 0) {
			// a blurred group near the frame's edges reads what the
			// viewport clipped: not shift-invariant
			return false
		}
		rs, ok := layout.DiffBandItems(dc.items, items)
		if !ok {
			return false
		}
		rects = append(rects, rs...)
	}
	var vsigs map[layout.VolatileRect]bool
	if content || tree != dc.tree {
		vsigs = map[layout.VolatileRect]bool{}
		for _, v := range tree.ViewVolatile(view) {
			if v.Sig == 0 || !dc.vsigs[v] {
				rects = append(rects, v.Rect)
			}
			if v.Sig != 0 {
				vsigs[v] = true
			}
		}
	}
	if !animRect.Empty() {
		rects = append(rects, animRect)
	}
	rects = append(rects, dc.overlayDamage(ds, ovl)...) // (overlaydmg.go)
	ds.syncSelection(tree)
	sel := selectionRects(tree)
	rects = append(rects, rectsChanged(dc.sel, sel)...) // (find.go)
	// device rectangles inside the frame
	var devs []image.Rectangle
	area := 0
	if dyDev > 0 {
		devs = append(devs, image.Rect(0, h-dyDev, w, h)) // exposed at the bottom
	} else if dyDev < 0 {
		devs = append(devs, image.Rect(0, 0, w, -dyDev))
	}
	for _, r := range rects {
		if r.Empty() || !finiteRectE(r) {
			continue
		}
		for _, f := range fragile {
			if rectsIntersectE(r, f) {
				return false
			}
		}
		for _, f := range dc.fragile {
			if rectsIntersectE(r, f) {
				return false
			}
		}
		d := image.Rect(int(math.Floor(math.Max((r.Min.X-ds.scrollX)*dpr, -1e9)))-1, int(math.Floor(math.Max((r.Min.Y-ds.scrollY)*dpr, -1e9)))-1,
			int(math.Ceil(math.Min((r.Max.X-ds.scrollX)*dpr, 1e9)))+1, int(math.Ceil(math.Min((r.Max.Y-ds.scrollY)*dpr, 1e9)))+1).Intersect(p.frame.Rect)
		if d.Empty() {
			continue
		}
		if dyDev != 0 {
			devs = addLoose(devs, d)
		} else {
			devs = addDisjoint(devs, d)
		}
	}
	for _, d := range devs {
		area += d.Dx() * d.Dy()
	}
	if float64(area) > damageMaxArea*float64(w*h) {
		return false
	}
	if dyDev != 0 {
		shiftRows(p.frame, dyDev)
		p.tiles.stats.blits++
	}
	if len(devs) > 0 {
		p.paintDevRects(ds, tree, devs)
		if len(ovl) > 0 {
			p.paintOverlaysIn(ds, devs)
		}
		p.tiles.stats.damaged++
		p.tiles.stats.regionPixels += area
	}
	if dyDev == 0 {
		p.setFrameDamage(devs)
	}
	dc.sy = ds.scrollY
	dc.tree, dc.dgen, dc.escGen = tree, tree.DisplayGen(), ds.elemScrollGen
	dc.items, dc.fragile, dc.sel, dc.ovl, dc.ovlPh = items, fragile, sel, ovl, ds.in.blinkPhase()
	if vsigs != nil {
		dc.vsigs = vsigs
	}
	return true
}

// recordDirect describes p.frame after a whole direct paint, for the
// next frame's paintDamaged. Frames painted while the viewport scrolls
// are described only when the next one may shift them (scrollBlit).
func (p *Page) recordDirect(ds *docState, tree *layout.Tree) {
	dc := &p.direct
	still := dc.ds == ds && dc.sx == ds.scrollX && (dc.sy == ds.scrollY || scrollBlit) && dc.dpr == p.dpr
	dc.valid = false
	dc.ds, dc.sx, dc.sy, dc.dpr, dc.w, dc.h, dc.loadGen = ds, ds.scrollX, ds.scrollY, p.dpr, p.devW, p.devH, ds.loadGen
	dc.tree, dc.items, dc.fragile, dc.sel, dc.vsigs, dc.ovl = nil, nil, nil, nil, nil, nil
	if !still || p.cfg.NoTileCache || tree == nil {
		return
	}
	ovl, ok := ds.overlayBounds(tree) // (overlaydmg.go)
	if !ok {
		return
	}
	dc.ovl, dc.ovlPh, dc.ovlSt = ovl, ds.in.blinkPhase(), ds.overlayState()
	view := p.directView(ds)
	items, fragile, ok := tree.ViewItems(view)
	if !ok {
		return
	}
	vsigs := map[layout.VolatileRect]bool{}
	for _, v := range tree.ViewVolatile(view) {
		if v.Sig != 0 {
			vsigs[v] = true
		}
	}
	dc.tree, dc.dgen, dc.escGen = tree, tree.DisplayGen(), ds.elemScrollGen
	dc.items, dc.fragile, dc.vsigs = items, fragile, vsigs
	dc.sel = selectionRects(tree)
	dc.valid = true
}

// scrollBlit enables shifting a direct frame for a vertical scroll
// (repainting the exposed rows, what moves with the viewport and what
// changed) instead of painting it whole. The summaries of the display
// items at both offsets (layout.Tree.ViewItems) tell what moves with the
// viewport: fixed and viewport-sticky content, the viewport scrollbars
// and fixed backgrounds hash differently at another offset, so their
// old and new rectangles are repainted with the other changes. Painting
// is invariant under whole device pixel translations (the tile cache
// relies on it too), except for groups with region-reading filters
// (fragile), which decline.
var scrollBlit = true

// shiftRows moves the content of img up by dy rows for a viewport
// scrolled down by dy device rows (row y takes row y+dy; a negative dy
// moves it down).
func shiftRows(img *image.RGBA, dy int) {
	h := img.Rect.Dy()
	n := 4 * img.Rect.Dx()
	if dy > 0 {
		for y := 0; y+dy < h; y++ {
			copy(img.Pix[y*img.Stride:y*img.Stride+n], img.Pix[(y+dy)*img.Stride:(y+dy)*img.Stride+n])
		}
		return
	}
	for y := h - 1; y+dy >= 0; y-- {
		copy(img.Pix[y*img.Stride:y*img.Stride+n], img.Pix[(y+dy)*img.Stride:(y+dy)*img.Stride+n])
	}
}

// addLoose adds r to the rectangles rs, merging it only with those it
// overlaps when their bounding box wastes little (a scroll repaints the
// exposed rows, the fixed header and the scrollbar strip along the right
// edge: a bounding box of those would be the whole frame). The result
// may overlap; past maxDirtyRects it falls back to addDisjoint.
func addLoose(rs []image.Rectangle, r image.Rectangle) []image.Rectangle {
	area := func(r image.Rectangle) int { return r.Dx() * r.Dy() }
	for {
		merged := false
		for i := 0; i < len(rs); i++ {
			d := rs[i]
			if r.In(d) {
				return rs
			}
			if !r.Overlaps(d) {
				continue
			}
			if u := r.Union(d); area(u) <= area(r)+area(d) {
				r = u
				rs[i] = rs[len(rs)-1]
				rs = rs[:len(rs)-1]
				merged = true
				break
			}
		}
		if !merged {
			break
		}
	}
	rs = append(rs, r)
	if len(rs) > maxDirtyRects {
		var out []image.Rectangle
		for _, d := range rs {
			out = addDisjoint(out, d)
		}
		return out
	}
	return rs
}

// addDisjoint adds r to the disjoint rectangles rs, merging it with those
// it overlaps or touches; past maxDirtyRects, everything merges into the
// bounding box.
func addDisjoint(rs []image.Rectangle, r image.Rectangle) []image.Rectangle {
	for {
		merged := false
		for i := 0; i < len(rs); i++ {
			d := rs[i]
			if d.Min.X <= r.Max.X && r.Min.X <= d.Max.X && d.Min.Y <= r.Max.Y && r.Min.Y <= d.Max.Y {
				r = r.Union(d)
				rs[i] = rs[len(rs)-1]
				rs = rs[:len(rs)-1]
				merged = true
				break
			}
		}
		if !merged {
			break
		}
	}
	rs = append(rs, r)
	if len(rs) > maxDirtyRects {
		u := rs[0]
		for _, d := range rs[1:] {
			u = u.Union(d)
		}
		rs = append(rs[:0], u)
	}
	return rs
}

// paintDevRects repaints the disjoint device rectangles devs of p.frame
// with one layout paint clipped to them (as tileCache.paintRegions) per
// cluster of nearby rectangles (clusterRects: effect layers then cover a
// cluster, not the bounding box of far-apart regions).
func (p *Page) paintDevRects(ds *docState, tree *layout.Tree, devs []image.Rectangle) {
	img := p.frame
	dpr := p.dpr
	sx, sy := ds.scrollX, ds.scrollY
	whiten := func(rs []image.Rectangle) {
		for _, d := range rs {
			for y := d.Min.Y; y < d.Max.Y; y++ {
				row := img.Pix[img.PixOffset(d.Min.X, y):img.PixOffset(d.Max.X, y)]
				for i := range row {
					row[i] = 0xff
				}
			}
		}
	}
	var u image.Rectangle
	for _, d := range devs {
		u = u.Union(d)
	}
	ds.syncAnimBuffers()
	docU := geom.Rect{Min: geom.Pt(float64(u.Min.X)/dpr+sx, float64(u.Min.Y)/dpr+sy), Max: geom.Pt(float64(u.Max.X)/dpr+sx, float64(u.Max.Y)/dpr+sy)}
	ds.prepareImages(docU)
	ds.syncSelection(tree)
	for _, cl := range clusterRects(devs) {
		// (per cluster: rectangles of different clusters may overlap,
		// addLoose; a later cluster repaints the overlap from white)
		whiten(cl)
		var clip gfx.Path
		var cu image.Rectangle
		for _, d := range cl {
			clip.Rect(float64(d.Min.X), float64(d.Min.Y), float64(d.Dx()), float64(d.Dy()))
			cu = cu.Union(d)
		}
		docC := geom.Rect{Min: geom.Pt(float64(cu.Min.X)/dpr+sx, float64(cu.Min.Y)/dpr+sy), Max: geom.Pt(float64(cu.Max.X)/dpr+sx, float64(cu.Max.Y)/dpr+sy)}
		for workers := rasterWorkers(); ; workers = 1 {
			c := gfx.NewCanvas(img)
			c.SetMipCache(ds.mipCache())
			if len(cl) == 1 {
				c.ClipRect(geom.Rect{Min: geom.Pt(float64(cu.Min.X), float64(cu.Min.Y)), Max: geom.Pt(float64(cu.Max.X), float64(cu.Max.Y))})
			} else {
				c.ClipPath(&clip, gfx.NonZero)
			}
			c.SetTransform(geom.Scale(dpr, dpr).Mul(geom.Translate(-sx, -sy)))
			ds.framesPainted = map[*dom.Node]bool{}
			c.BeginParallel(workers)
			c.Save()
			m := float64(layout.BandMargin)
			tree.Paint(c, geom.Rect{Min: geom.Pt(docC.Min.X-m, docC.Min.Y-m), Max: geom.Pt(docC.Max.X+m, docC.Max.Y+m)})
			c.Restore()
			ds.paintFrames(c)
			c.Flush()
			if workers < 2 || !replayFailed(c) {
				break
			}
			// a panic in parallel rasterization (tiles.go): paint directly
			whiten(cl)
		}
	}
}

func rectsIntersectE(a, b geom.Rect) bool {
	return a.Min.X < b.Max.X && b.Min.X < a.Max.X && a.Min.Y < b.Max.Y && b.Min.Y < a.Max.Y
}
