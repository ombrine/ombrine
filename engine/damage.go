package engine

import (
	"image"
	"math"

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
// on what is around), a large damage area, editing overlays (caret, IME,
// select popups), a scroll, a viewport or DPR change and image arrivals
// (ds.loadGen) all repaint the whole frame.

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
}

// damageMaxArea is the fraction of the viewport above which a damaged
// frame is painted whole (one walk of the display list either way).
const damageMaxArea = 0.6

// forceDirectPaint makes paintTiled decline every frame (tests of the
// damage-tracked direct path).
var forceDirectPaint = false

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
	if !dc.valid || dc.ds != ds || dc.sx != ds.scrollX || dc.sy != ds.scrollY || dc.dpr != dpr || dc.w != w || dc.h != h ||
		dc.loadGen != ds.loadGen || animFull || p.cfg.NoTileCache || p.frame == nil || p.frame.Rect.Dx() != w ||
		p.frame.Rect.Dy() != h || ds.overlaysActive() {
		return false
	}
	view := p.directView(ds)
	items, fragile := dc.items, dc.fragile
	var rects []geom.Rect
	if tree != dc.tree || tree.DisplayGen() != dc.dgen || dc.dgen == 0 || ds.elemScrollGen != dc.escGen {
		var ok bool
		items, fragile, ok = tree.ViewItems(view)
		if !ok {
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
	ds.syncSelection(tree)
	sel := selectionRects(tree)
	rects = append(rects, rectsChanged(dc.sel, sel)...) // (find.go)
	// device rectangles inside the frame
	var devs []image.Rectangle
	area := 0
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
		devs = addDisjoint(devs, d)
	}
	for _, d := range devs {
		area += d.Dx() * d.Dy()
	}
	if float64(area) > damageMaxArea*float64(w*h) {
		return false
	}
	if len(devs) > 0 {
		p.paintDevRects(ds, tree, devs)
		p.tiles.stats.damaged++
		p.tiles.stats.regionPixels += area
	}
	p.setFrameDamage(devs)
	dc.tree, dc.dgen, dc.escGen = tree, tree.DisplayGen(), ds.elemScrollGen
	dc.items, dc.fragile, dc.sel = items, fragile, sel
	if vsigs != nil {
		dc.vsigs = vsigs
	}
	return true
}

// recordDirect describes p.frame after a whole direct paint, for the
// next frame's paintDamaged. Frames painted while the viewport scrolls
// are not described (the next frame is painted whole anyway).
func (p *Page) recordDirect(ds *docState, tree *layout.Tree) {
	dc := &p.direct
	still := dc.ds == ds && dc.sx == ds.scrollX && dc.sy == ds.scrollY && dc.dpr == p.dpr
	dc.valid = false
	dc.ds, dc.sx, dc.sy, dc.dpr, dc.w, dc.h, dc.loadGen = ds, ds.scrollX, ds.scrollY, p.dpr, p.devW, p.devH, ds.loadGen
	dc.tree, dc.items, dc.fragile, dc.sel, dc.vsigs = nil, nil, nil, nil, nil
	if !still || p.cfg.NoTileCache || ds.overlaysActive() || tree == nil {
		return
	}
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
	whiten(devs)
	var u image.Rectangle
	for _, d := range devs {
		u = u.Union(d)
	}
	ds.syncAnimBuffers()
	docU := geom.Rect{Min: geom.Pt(float64(u.Min.X)/dpr+sx, float64(u.Min.Y)/dpr+sy), Max: geom.Pt(float64(u.Max.X)/dpr+sx, float64(u.Max.Y)/dpr+sy)}
	ds.prepareImages(docU)
	ds.syncSelection(tree)
	for _, cl := range clusterRects(devs) {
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
