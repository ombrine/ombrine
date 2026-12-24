package engine

import (
	"image"
	"math"
	"slices"

	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout"
)

// Stationary tiled frames.
//
// A tiled frame (tiles.go) is composited from the cached bands of the
// scrolling layer and the viewport layer (position:fixed content,
// viewport scrollbars), which used to be painted whole on every frame. A
// page that keeps rendering without its fixed content changing (an
// offscreen CSS animation under a fixed cookie dialog that is an iframe:
// theguardian.com and spiegel.de repainted their consent frame ~20 times
// a second for as long as the page was open) paid for the whole viewport
// layer every time.
//
// When the previous frame was tiled at the same scroll offset, viewport
// size and DPR, and nothing else wrote p.frame since, p.frame still holds
// it, and the new frame differs from it only in
//   - the band regions repainted this frame (missing, invalid and dirty
//     parts of the visible bands),
//   - the viewport items that changed (layout.Tree.ViewportItems: hashes
//     of the items with their effect groups, compared in order with
//     layout.DiffBandItems),
//   - viewport-layer content painted from outside the tree
//     (layout.Tree.ViewportVolatile: canvases, form controls, inline SVG,
//     frames; frames have a signature of their document's state, see
//     FrameState), animated image boxes and selection changes.
// Only those device rectangles are recomposited: band pixels copied
// again and the viewport layer painted clipped to them, which gives the
// pixels of a whole recomposition except inside viewport-layer groups
// with region-reading filters (blur, drop-shadow: "fragile"), where the
// frame is recomposited whole. Nothing changed: nothing is painted.
// Engine overlays (caret, IME, popups) and large damage also recomposite
// whole.

// vpCache describes p.frame after a tiled frame.
type vpCache struct {
	valid   bool
	ds      *docState
	frame   *image.RGBA
	w, h    int
	dpr     float64
	sx, sy  float64 // viewport scroll offset (CSS px)
	loadGen uint64
	tree    *layout.Tree
	dgen    int    // tree.ViewportGen() of items
	escGen  uint64 // ds.elemScrollGen of items
	items   []layout.BandItem
	fragile []geom.Rect
	vsigs   map[layout.VolatileRect]bool
	sel     []geom.Rect
	// engine overlays painted (text field caret and selection...:
	// overlaydmg.go): their bounds, blink phase and state
	ovl   []geom.Rect
	ovlPh int
	ovlSt overlayState
	// vpSame: the last tiled frame was recomposited in place and none of
	// its viewport-layer content changed (commitCompositor keeps its
	// viewport layer capture)
	vpSame bool
	// vpChanged: the last stationary recomposite repainted viewport-layer
	// content (reset by commitCompositor)
	vpChanged bool
}

// stationaryFrames enables partial recomposition of stationary tiled
// frames and frame-document signatures (a variable for tests and
// comparisons).
var stationaryFrames = true

// vpDamageMax is the fraction of the frame above which a stationary
// frame is recomposited whole.
const vpDamageMax = 0.6

// invalidate forgets the frame description (p.frame was painted by
// another path, or the frame will be recomposited whole).
func (vc *vpCache) invalidate() {
	vc.valid, vc.vpSame, vc.items, vc.vsigs, vc.fragile, vc.sel, vc.tree = false, false, nil, nil, nil, nil, nil
}

// bandDamage returns the device rectangles of p.frame (viewport at device
// row syDev) that ensureAll is about to repaint in the visible bands
// first..last; ok is false when that is most of the frame.
func (p *Page) bandDamage(tc *tileCache, first, last, syDev int) (devs []image.Rectangle, ok bool) {
	fr := image.Rect(0, 0, p.devW, p.devH)
	area := 0
	add := func(i int, r image.Rectangle) {
		d := r.Add(image.Pt(0, i*tileBandDev-syDev)).Intersect(fr)
		if !d.Empty() {
			devs = addDisjoint(devs, d)
		}
	}
	for sl := 0; sl < max(tc.nScroll, 1); sl++ {
		for i := first; i <= last; i++ {
			b := tc.bands[bandKey(sl, i)]
			switch {
			case b == nil || !b.valid:
				add(i, image.Rect(0, 0, tc.w, tileBandDev))
			default:
				for _, r := range b.dirty {
					add(i, r)
				}
			}
		}
	}
	for _, d := range devs {
		area += d.Dx() * d.Dy()
	}
	return devs, float64(area) <= vpDamageMax*float64(p.devW*p.devH)
}

// view returns the document rectangle the viewport layer is painted with
// (as paintTiled).
func (p *Page) vpView(ds *docState) geom.Rect {
	vw, vh := float64(p.devW)/p.dpr, float64(p.devH)/p.dpr
	return geom.RectXYWH(ds.scrollX, ds.scrollY-layout.BandMargin, vw, vh+2*layout.BandMargin)
}

// recompositeStationary updates p.frame for a tiled frame at the offset
// of the previous one: band holds the device rectangles of the repainted
// band regions (bandDamage, computed before they were repainted). It
// reports false when the frame must be recomposited whole (then
// recordStationary describes the result).
func (p *Page) recompositeStationary(ds *docState, tree *layout.Tree, band []image.Rectangle, bandOK bool, animRect geom.Rect) bool {
	vc := &p.vpc
	tc := &p.tiles
	w, h, dpr := p.devW, p.devH, p.dpr
	vc.vpSame = false
	if !stationaryFrames || !vc.valid || !bandOK || vc.ds != ds || vc.frame != p.frame || p.frame == nil || vc.w != w || vc.h != h || vc.dpr != dpr ||
		vc.sx != ds.scrollX || vc.sy != ds.scrollY || vc.loadGen != ds.loadGen || p.cfg.NoTileCache {
		return false
	}
	// engine overlays: repainted inside their old and new bounds when
	// they changed, and over whatever else is repainted (overlaydmg.go)
	ovl, ok := ds.overlayBounds(tree)
	if !ok {
		return false
	}
	view := p.vpView(ds)
	items, fragile := vc.items, vc.fragile
	var rects []geom.Rect
	if tree != vc.tree || tree.ViewportGen() != vc.dgen || vc.dgen == 0 || ds.elemScrollGen != vc.escGen {
		var ok bool
		items, fragile, ok = tree.ViewportItems(view)
		if !ok {
			return false
		}
		rs, ok := layout.DiffBandItems(vc.items, items)
		if !ok {
			return false
		}
		rects = append(rects, rs...)
	}
	vsigs := map[layout.VolatileRect]bool{}
	for _, v := range tree.ViewportVolatile(view) {
		if v.Sig == 0 || !vc.vsigs[v] {
			rects = append(rects, v.Rect)
		}
		if v.Sig != 0 {
			vsigs[v] = true
		}
	}
	sel := selectionRects(tree)
	rects = append(rects, rectsChanged(vc.sel, sel)...) // (find.go)
	ovlSt := ds.overlayState()
	if ds.in.blinkPhase() != vc.ovlPh || !slices.Equal(ovl, vc.ovl) || ovlSt != vc.ovlSt {
		rects = append(append(rects, vc.ovl...), ovl...)
	}
	// vpSame: no viewport-layer change inside the frame (the compositor's
	// capture of the layer is the frame's size)
	vpSame := true
	devs := append([]image.Rectangle(nil), band...)
	frameR := p.frame.Rect
	// (animated images: a viewport-layer change only where a viewport
	// item painting an image is; one in the scrolling content, the usual
	// case, keeps the compositor's capture)
	if !animRect.Empty() {
		rects = append(rects, animRect)
	}
	animAt := len(rects) - 1
	if animRect.Empty() {
		animAt = -1
	}
	for j, r := range rects {
		if r.Empty() || !finiteRectE(r) {
			continue
		}
		d := image.Rect(int(math.Floor(math.Max((r.Min.X-ds.scrollX)*dpr, -1e9)))-1, int(math.Floor(math.Max((r.Min.Y-ds.scrollY)*dpr, -1e9)))-1,
			int(math.Ceil(math.Min((r.Max.X-ds.scrollX)*dpr, 1e9)))+1, int(math.Ceil(math.Min((r.Max.Y-ds.scrollY)*dpr, 1e9)))+1).Intersect(frameR)
		if d.Empty() {
			continue
		}
		devs = addDisjoint(devs, d)
		if j != animAt {
			vpSame = false
			continue
		}
		if tree.ViewportImagesIn(r) {
			vpSame = false
		}
	}
	// backdrop-filter groups of the viewport layer (layout/vpbackdrop.go)
	// read the whole border box under them: damage touching one
	// recomposites whole
	if len(devs) > 0 {
		base := geom.Scale(dpr, dpr).Mul(geom.Translate(-ds.scrollX, -ds.scrollY))
		var bds []image.Rectangle
		for _, sg := range tree.ViewportSegments(base) {
			if sg.Backdrop != nil {
				bds = append(bds, sg.Backdrop.Dev())
			}
		}
		if tc.nScroll > 1 {
			// (and those of the layers in paint order, scrolling content's)
			for _, l := range tc.plan {
				for _, bd := range tree.LayerBackdrops(l, base) {
					bds = append(bds, bd.Dev())
				}
			}
		}
		for _, bd := range bds {
			for _, d := range devs {
				if d.Overlaps(bd) {
					return false
				}
			}
		}
	}
	area := 0
	for _, d := range devs {
		area += d.Dx() * d.Dy()
		// fragile groups (old and new) touching the damage: whole
		dr := geom.Rect{Min: geom.Pt(float64(d.Min.X)/dpr+ds.scrollX, float64(d.Min.Y)/dpr+ds.scrollY),
			Max: geom.Pt(float64(d.Max.X)/dpr+ds.scrollX, float64(d.Max.Y)/dpr+ds.scrollY)}
		for _, f := range fragile {
			if rectsIntersectE(dr, f) {
				return false
			}
		}
		for _, f := range vc.fragile {
			if rectsIntersectE(dr, f) {
				return false
			}
		}
	}
	if float64(area) > vpDamageMax*float64(w*h) {
		return false
	}
	if len(devs) > 0 {
		p.recomposite(ds, tree, devs)
		if len(ovl) > 0 || len(vc.ovl) > 0 || ds.overlaysActive() {
			p.paintOverlaysIn(ds, devs) // (overlaydmg.go)
		}
		tc.stats.vpRegions++
	} else {
		tc.stats.vpSkipped++
	}
	p.setFrameDamage(devs)
	vc.tree, vc.dgen, vc.escGen = tree, tree.ViewportGen(), ds.elemScrollGen
	vc.items, vc.fragile, vc.vsigs, vc.sel = items, fragile, vsigs, sel
	vc.ovl, vc.ovlPh, vc.ovlSt = ovl, ds.in.blinkPhase(), ovlSt
	vc.vpSame, vc.vpChanged = vpSame, !vpSame
	return true
}

// recomposite copies the band pixels of the device rectangles devs into
// p.frame and paints the viewport layer clipped to them.
func (p *Page) recomposite(ds *docState, tree *layout.Tree, devs []image.Rectangle) {
	tc := &p.tiles
	frame := p.frame
	dpr := p.dpr
	syDev := int(ds.scrollY * dpr)
	var u image.Rectangle
	var clip gfx.Path
	for _, d := range devs {
		for y := d.Min.Y; y < d.Max.Y; y++ {
			i := (syDev + y) / tileBandDev
			b := tc.bands[i]
			fo := frame.PixOffset(d.Min.X, y)
			if b == nil {
				fillRow(frame.Pix[fo : fo+4*d.Dx()])
				continue
			}
			bo := b.img.PixOffset(d.Min.X, syDev+y-i*tileBandDev)
			copy(frame.Pix[fo:fo+4*d.Dx()], b.img.Pix[bo:bo+4*d.Dx()])
		}
		clip.Rect(float64(d.Min.X), float64(d.Min.Y), float64(d.Dx()), float64(d.Dy()))
		u = u.Union(d)
	}
	sx, sy := ds.scrollX, ds.scrollY
	c := gfx.NewCanvas(frame)
	c.SetMipCache(ds.mipCache())
	if len(devs) == 1 {
		c.ClipRect(geom.Rect{Min: geom.Pt(float64(u.Min.X), float64(u.Min.Y)), Max: geom.Pt(float64(u.Max.X), float64(u.Max.Y))})
	} else {
		c.ClipPath(&clip, gfx.NonZero)
	}
	c.SetTransform(geom.Scale(dpr, dpr).Mul(geom.Translate(-sx, -sy)))
	m := float64(layout.BandMargin)
	docU := geom.Rect{Min: geom.Pt(float64(u.Min.X)/dpr+sx-m, float64(u.Min.Y)/dpr+sy-m), Max: geom.Pt(float64(u.Max.X)/dpr+sx+m, float64(u.Max.Y)/dpr+sy+m)}
	if tc.nScroll > 1 {
		p.composeLayers(ds, tree, devs) // (layers in paint order: complayers.go)
	} else {
		c.Save()
		tree.PaintViewportLayer(c, docU.Intersect(p.vpView(ds)))
		c.Restore()
	}
	ds.paintFrames(c)
}

// recordStationary describes p.frame after a tiled frame recomposited
// whole, for the next frame's recompositeStationary.
func (p *Page) recordStationary(ds *docState, tree *layout.Tree) {
	vc := &p.vpc
	vc.invalidate()
	if p.cfg.NoTileCache || tree == nil || p.frame == nil {
		return
	}
	ovl, ok := ds.overlayBounds(tree) // (overlaydmg.go)
	if !ok {
		return
	}
	view := p.vpView(ds)
	items, fragile, ok := tree.ViewportItems(view)
	if !ok {
		return
	}
	vsigs := map[layout.VolatileRect]bool{}
	for _, v := range tree.ViewportVolatile(view) {
		if v.Sig != 0 {
			vsigs[v] = true
		}
	}
	*vc = vpCache{valid: true, ds: ds, frame: p.frame, w: p.devW, h: p.devH, dpr: p.dpr, sx: ds.scrollX, sy: ds.scrollY,
		loadGen: ds.loadGen, tree: tree, dgen: tree.ViewportGen(), escGen: ds.elemScrollGen,
		items: items, fragile: fragile, vsigs: vsigs, sel: selectionRects(tree),
		ovl: ovl, ovlPh: ds.in.blinkPhase(), ovlSt: ds.overlayState()}
}

// FrameState implements layout.FrameStateProvider: the state of the
// document shown by frame element n, for the signatures of frame items
// (layout.VolatileRect.Sig). Its layout tree is a function of the
// generations mixed in (as layoutTree keys it); what it paints from
// outside the tree is covered by its own volatile items (form controls,
// inline SVG, nested frames, recursively: frame depth is bounded) and
// paintGen (animated images, SMIL). What changes pixels without any of
// these gives 0 (always repainted): canvases and media (volatile items
// without a signature), a caret, a selection, find highlights, engine
// overlays, images decoded since the last layout.
func (pr provider) FrameState(n *dom.Node) uint64 {
	ds := pr.ds
	child := ds.frames[n]
	if child == nil || child.unloaded || !stationaryFrames || child.tree == nil {
		return 0
	}
	if child.overlaysActive() || child.in.caretVisible() || len(child.imgDirty) > 0 ||
		ds.p.findSt.on && ds.p.findSt.ds == child {
		return 0
	}
	if r := child.doc.Selection().Range(); r != nil && !r.Collapsed() {
		return 0
	}
	h := uint64(14695981039346656037)
	mix := func(v uint64) {
		h ^= v
		h *= 1099511628211
	}
	mix(child.gen)
	mix(child.paintGen)
	mix(child.loadGen)
	mix(child.resGen)
	mix(child.doc.Version)
	mix(child.sheetGen)
	mix(child.imgGen)
	mix(child.fontGen)
	mix(child.elemScrollGen)
	mix(math.Float64bits(child.scrollX))
	mix(math.Float64bits(child.scrollY))
	if child.renderBlocked() {
		mix(1)
	}
	for _, v := range child.tree.VolatileItems() {
		if v.Sig == 0 {
			return 0
		}
		mix(v.Sig)
		mix(math.Float64bits(v.Rect.Min.X))
		mix(math.Float64bits(v.Rect.Min.Y))
		mix(math.Float64bits(v.Rect.Max.X))
		mix(math.Float64bits(v.Rect.Max.Y))
	}
	if h == 0 {
		h = 1
	}
	return h
}

// clusterDamage enables clusterRects (off: one paint for all rects).
var clusterDamage = true

// clusterRects groups disjoint device rectangles into clusters painted
// together: rectangles are merged while the bounding box of a merge
// stays within twice their area, or small (one layout paint walks the
// whole display list: tiny regions are not worth one each). A paint
// clipped to a union of rectangles sizes its effect layers by the clip's
// bounding box, so two far-apart regions (a ticker at the bottom of the
// viewport and a spinner at the top) would composite every layer over
// the whole space between them.
func clusterRects(devs []image.Rectangle) [][]image.Rectangle {
	type cluster struct {
		rs   []image.Rectangle
		box  image.Rectangle
		area int
	}
	if len(devs) > 64 || !clusterDamage {
		return [][]image.Rectangle{devs} // (quadratic merging below)
	}
	area := func(r image.Rectangle) int { return r.Dx() * r.Dy() }
	cs := make([]cluster, 0, len(devs))
	for _, d := range devs {
		if !d.Empty() {
			cs = append(cs, cluster{rs: []image.Rectangle{d}, box: d, area: area(d)})
		}
	}
	// at most maxClusters paints (each walks the display list): beyond,
	// the cheapest merges are made whatever their waste
	const small, maxClusters = 128 * 128, 3
	for len(cs) > 1 {
		bi, bj, best := -1, -1, 0
		for i := range cs {
			for j := i + 1; j < len(cs); j++ {
				u := area(cs[i].box.Union(cs[j].box))
				sum := cs[i].area + cs[j].area
				if u > 2*sum && u > small && len(cs) <= maxClusters {
					continue
				}
				if waste := u - sum; bi < 0 || waste < best {
					bi, bj, best = i, j, waste
				}
			}
		}
		if bi < 0 {
			break
		}
		cs[bi].rs = append(cs[bi].rs, cs[bj].rs...)
		cs[bi].box = cs[bi].box.Union(cs[bj].box)
		cs[bi].area += cs[bj].area
		cs = append(cs[:bj], cs[bj+1:]...)
	}
	out := make([][]image.Rectangle, len(cs))
	for i, c := range cs {
		out[i] = c.rs
	}
	return out
}
