package layout

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"runtime/debug"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/filter"
	"browser/internal/geom"
)

// painter carries the state of one Paint call.
type painter struct {
	t     *Tree
	c     *gfx.Canvas
	base  geom.Matrix
	gen   int
	dirty geom.Rect

	// currently applied (spatial, clip) state for drawing items
	applied  bool
	curSp    *spatial
	curClip  *clipNode
	effects  []effect
	skipping int // depth of culled effect groups

	items  []ditem          // display items of this paint (paintRange)
	groups map[int]groupInk // device-space ink bounds of effect groups by dPush index

	sel      selRange // Tree.Selection resolved for this paint
	selCache map[*dom.Node]selColors
	emph     map[*css.ComputedStyle]*emphMark // shaped text-emphasis marks (emphasis.go)
	hl       *hlIndex                         // Tree.Highlights resolved (nil: none)

	lo int // index of items[0] in the tree's display list

	// relative sprite painting (companim.go): spatial nodes stop at relStop
	// (identity there) and clip chains stop at clipStop; excluding skips
	// subtrees during compositor backdrop capture (must not hit/poison cache).
	relStop   *spatial
	clipStop  *clipNode
	excluding bool

	isoMemo map[int]*image.RGBA // isolated group images by item index, across occluded passes
}

type effect struct {
	it      *ditem
	pushed  bool
	clipped bool
	// filtered layer cache (filtercache.go): store keeps the result under
	// fkey (shifted by foff) at pop
	store bool
	fkey  filterKey
	foff  image.Point
}

// Paint paints the part of the document intersecting dirty (document
// coordinates, CSS px) onto c. The caller sets the canvas transform for the
// device pixel ratio and the viewport scroll offset; Paint draws in document
// coordinates.
func (t *Tree) Paint(c *gfx.Canvas, dirty geom.Rect) {
	if t == nil || c == nil || t.displayList() == nil {
		return
	}
	t.paintRange(c, dirty, 0, len(t.dl.items))
}

// paintRange paints display items [lo, hi). The range must not split an
// effect group (see layerSplit).
func (t *Tree) paintRange(c *gfx.Canvas, dirty geom.Rect, lo, hi int) {
	t.paintLayer(c, dirty, lo, hi, nil, false)
}

// paintLayer is paintRange for the items i with vp[i] == want (all of
// them when vp is nil). Effect groups hold items of one layer only.
func (t *Tree) paintLayer(c *gfx.Canvas, dirty geom.Rect, lo, hi int, vp []bool, want bool) {
	defer func() {
		if r := recover(); r != nil {
			// never let a painting bug take down the browser
			t.err = fmt.Errorf("paint panic: %v\n%s", r, debug.Stack())
		}
	}()
	p := &painter{t: t, c: c, base: c.Transform(), gen: t.nextGen(), dirty: dirty}
	if s := t.Selection; s != nil {
		p.sel = t.resolveRange(s.StartNode, s.StartOffset, s.EndNode, s.EndOffset)
	}
	p.hl = t.highlights()
	if !finiteRect(dirty) || dirty.Empty() {
		p.dirty = geom.Rect{Min: geom.Pt(-1e7, -1e7), Max: geom.Pt(1e7, 1e7)}
	}
	c.Save()
	depth := c.SaveDepth()
	items := t.dl.items[lo:hi]
	if vp != nil {
		vp = vp[lo:hi]
	}
	p.items, p.lo = items, lo
	if o, ok := p.planOcclusion(items, vp, want); ok {
		p.paintOccluded(items, vp, want, o) // occlude.go
	} else {
		p.paintItems(items, vp, want, nil)
	}
	for c.SaveDepth() > depth {
		c.Restore()
	}
	c.Restore()
	c.SetTransform(p.base)
}

// paintItems paints items (the items i with vp[i] == want when vp is not
// nil). With occ, the items before occ.idx are hidden under the video
// (occlude.go): their draws and the effect groups not around the video
// are skipped.
func (p *painter) paintItems(items []ditem, vp []bool, want bool, occ *occlusion) {
	for i := range items {
		it := &items[i]
		if vp != nil && vp[i] != want {
			continue
		}
		hidden := occ != nil && i < occ.idx
		switch it.kind {
		case dPush:
			if hidden && !occ.encl[i] {
				// a culled group, as push does for one that paints nothing
				if p.skipping > 0 {
					p.skipping++
				} else {
					p.unapply()
					p.skipping = 1
					p.effects = append(p.effects, effect{it: it})
				}
				continue
			}
			p.push(it, i)
		case dPop:
			p.pop()
		case dHit:
		default:
			if p.skipping > 0 || hidden {
				continue
			}
			if !p.visibleItem(it) {
				continue
			}
			p.apply(it.sp, it.clip)
			p.draw(it)
		}
	}
	p.unapply()
	for len(p.effects) > 0 {
		p.pop()
	}
}

func finiteRect(r geom.Rect) bool {
	return finite(r.Min.X) && finite(r.Min.Y) && finite(r.Max.X) && finite(r.Max.Y)
}

// world returns the base transform combined with sp's world matrix.
func (p *painter) world(sp *spatial) geom.Matrix {
	if p.relStop != nil {
		m, _ := spatialRelative(sp, p.relStop)
		return p.base.Mul(m)
	}
	return p.base.Mul(sp.worldMatrix(p.gen))
}

// docRect maps a rect in sp's space to document coordinates (bounding box).
func (p *painter) docRect(sp *spatial, r geom.Rect) geom.Rect {
	return xformRect(sp.worldMatrix(p.gen), r)
}

func (p *painter) visibleItem(it *ditem) bool {
	if it.kind == dCanvas {
		return true
	}
	r := it.rect
	m := inkMargin(it)
	r = geom.Rect{Min: geom.Pt(r.Min.X-m, r.Min.Y-m), Max: geom.Pt(r.Max.X+m, r.Max.Y+m)}
	d := p.docRect(it.sp, r)
	return rectsIntersect(d, p.dirty)
}

// inkMargin returns how far an item may paint outside its rect
// (memoized in the item: items are rebuilt whenever styles change).
func inkMargin(it *ditem) float64 {
	if it.inkP1 == 0 {
		it.inkP1 = computeInkMargin(it) + 1
	}
	return it.inkP1 - 1
}

// xformRect is m.TransformRect(r), without the corner products for the
// translations that most items' spaces are (same result).
func xformRect(m geom.Matrix, r geom.Rect) geom.Rect {
	if m.A == 1 && m.B == 0 && m.C == 0 && m.D == 1 && finiteRect(r) {
		return geom.Rect{Min: geom.Pt(r.Min.X+m.E, r.Min.Y+m.F), Max: geom.Pt(r.Max.X+m.E, r.Max.Y+m.F)}
	}
	return m.TransformRect(r)
}

func computeInkMargin(it *ditem) float64 {
	b := it.box
	if b == nil {
		return 0
	}
	cs := b.Style
	m := 2.0
	switch it.kind {
	case dBox:
		for _, s := range cs.BoxShadow {
			if !s.Inset {
				m = math.Max(m, math.Abs(s.OffsetX)+math.Abs(s.OffsetY)+s.Blur*1.5+math.Max(0, s.Spread))
			}
		}
	case dText, dInlineBox:
		cs = it.fr.style
		if cs == nil {
			cs = b.Style
		}
		for _, s := range cs.TextShadow {
			m = math.Max(m, math.Abs(s.OffsetX)+math.Abs(s.OffsetY)+s.Blur*1.5)
		}
		if it.fr.font != nil {
			m += it.fr.font.size // glyph overhang and decorations
		}
		if sw := cs.WebkitTextStrokeWidth; sw > 0 && !math.IsInf(sw, 0) {
			m += 2 * sw // stroke half-width, miter joins up to limit 4
		}
		for _, s := range cs.BoxShadow {
			m = math.Max(m, math.Abs(s.OffsetX)+math.Abs(s.OffsetY)+s.Blur*1.5+math.Max(0, s.Spread))
		}
	case dOutline:
		m += cs.OutlineWidth + math.Abs(cs.OutlineOffset)
	case dReplaced:
		if b.repl != nil && b.repl.kind == replRange {
			m = math.Max(m, 8) // the 16px thumb overhangs a thin track
		}
	}
	return m
}

// apply sets the canvas transform and clip for drawing in spatial node sp
// with clip chain clip.
func (p *painter) apply(sp *spatial, clip *clipNode) {
	if p.applied && p.curSp == sp && p.curClip == clip {
		p.c.SetTransform(p.world(sp))
		return
	}
	p.unapply()
	p.c.Save()
	p.applied = true
	p.curSp, p.curClip = sp, clip
	p.applyClipChain(clip, p.clipFloor())
	p.c.SetTransform(p.world(sp))
}

// clipFloor returns the clip node already applied by the innermost pushed
// effect (clips at or above it need not be applied again).
func (p *painter) clipFloor() *clipNode {
	for i := len(p.effects) - 1; i >= 0; i-- {
		if p.effects[i].pushed {
			return p.effects[i].it.clip
		}
	}
	return p.clipStop
}

func (p *painter) applyClipChain(clip, floor *clipNode) {
	var chain []*clipNode
	for c := clip; c != nil; c = c.parent {
		if c == floor {
			break
		}
		chain = append(chain, c)
		if len(chain) > 256 {
			break
		}
	}
	for i := len(chain) - 1; i >= 0; i-- {
		cn := chain[i]
		p.c.SetTransform(p.world(cn.sp))
		if cn.path != nil {
			p.c.ClipPath(cn.path, cn.rule)
		} else if cn.radii.IsZero() {
			p.c.ClipRect(cn.rect)
		} else if p.roundedClipIsRect(cn, p.c.Transform()) {
			p.c.ClipRect(cn.rect) // the clip box is away from its corners (occlude.go)
		} else {
			path := gfx.NewPath()
			path.RoundRect(cn.rect.Min.X, cn.rect.Min.Y, cn.rect.W(), cn.rect.H(), cn.radii)
			p.c.ClipPath(path, gfx.NonZero)
		}
	}
}

func (p *painter) unapply() {
	if p.applied {
		p.c.Restore()
		p.applied = false
		p.curSp, p.curClip = nil, nil
	}
}

func (p *painter) push(it *ditem, idx int) {
	if p.skipping > 0 {
		p.skipping++
		return
	}
	p.unapply()
	e := effect{it: it}
	if it.opacity <= 0 && len(it.filters) == 0 {
		// fully transparent group: skip its content
		p.skipping = 1
		p.effects = append(p.effects, e)
		return
	}
	var ink geom.Rect
	bounded := false
	if boundEffectLayers {
		var has bool
		ink, has, bounded = p.groupBounds(idx)
		if bounded && !has {
			// nothing in the group paints
			p.skipping = 1
			p.effects = append(p.effects, e)
			return
		}
	}
	p.c.Save()
	e.clipped = true
	p.applyClipChain(it.clip, p.clipFloor())
	if itemBackdrop(it) {
		p.applyBackdrop(it) // backdrop.go
	}
	var preClip, layerR geom.Rect
	if bounded {
		// The layer covers the current clip region: shrink it to the
		// group's ink (grown for its filters), pixel-aligned so that
		// ClipRect stays mask-free. Outside it the layer would be
		// transparent and compositing it a no-op.
		preClip = p.c.ClipBounds()
		r := geom.Rect{
			Min: geom.Pt(math.Max(preClip.Min.X, math.Floor(ink.Min.X)-1), math.Max(preClip.Min.Y, math.Floor(ink.Min.Y)-1)),
			Max: geom.Pt(math.Min(preClip.Max.X, math.Ceil(ink.Max.X)+1), math.Min(preClip.Max.Y, math.Ceil(ink.Max.Y)+1)),
		}
		if r.Max.X <= r.Min.X || r.Max.Y <= r.Min.Y {
			r = geom.Rect{Min: preClip.Min, Max: preClip.Min}
		}
		layerR = r
		p.c.SetTransform(geom.Identity)
		p.c.ClipRect(r)
	}
	p.c.SetTransform(p.world(it.sp))
	var mask *image.Alpha
	if it.mask {
		var hidden bool
		mask, hidden = p.groupMask(it)
		if hidden {
			p.c.Restore()
			e.clipped = false
			p.skipping = 1
			p.effects = append(p.effects, e)
			return
		}
	}
	// a blur or drop-shadow group is painted isolated (isolate.go):
	// filtered over its whole extent, whatever the canvas clip
	var isoDev image.Rectangle
	var isoExt geom.Rect
	isoEnd := 0
	isolate := false
	if isolatePaint && len(it.filters) > 0 && len(p.effects) < 16 && p.c.VectorSink() == nil && spreads(it) {
		if info := p.t.isolated(p.lo+idx, p.gen); info.iso {
			isoEnd = info.end - p.lo
			isoDev, isoExt, isolate = p.isoDevRect(idx)
		}
	}
	drawCached := func(img *image.RGBA) {
		r := geom.Rect{Min: geom.Pt(float64(img.Rect.Min.X), float64(img.Rect.Min.Y)),
			Max: geom.Pt(float64(img.Rect.Max.X), float64(img.Rect.Max.Y))}
		if mask == nil {
			// Composite directly onto the canvas without pushing a layer or
			// flushing deferred parallel rasterization.
			p.c.SetTransform(geom.Identity)
			p.c.SetGlobalAlpha(it.opacity)
			p.c.SetCompositeOp(gfx.CompositeOp(it.blend))
			p.c.DrawImage(img, r, r, false)
			p.skipping = 1
			p.effects = append(p.effects, e)
			return
		}
		p.c.PushLayerWith(gfx.LayerOptions{Opacity: it.opacity, Op: gfx.CompositeOp(it.blend), Mask: mask})
		e.pushed = true
		p.c.SetTransform(geom.Identity)
		p.c.SetGlobalAlpha(1)
		p.c.SetCompositeOp(gfx.Copy)
		p.c.DrawImage(img, r, r, false)
		p.skipping = 1
		p.effects = append(p.effects, e)
	}
	if isolate {
		if img := p.isoImage(it, idx, isoEnd, isoDev, isoExt); img != nil {
			drawCached(img)
			return
		}
	}
	var fp filterPlan
	cacheable := false
	if bounded && len(it.filters) > 0 && !isolate && p.c.VectorSink() == nil && len(buildFilterStages(it.filters, p.world(it.sp))) > 0 {
		fp, cacheable = p.filterPlanFor(it, idx, ink, preClip, layerR)
	}
	if cacheable {
		if img := p.filterCacheLookup(fp); img != nil {
			drawCached(img)
			return
		}
		if fp.storeFull {
			e.store, e.fkey, e.foff = true, fp.fullKey, fp.off
		} else if fp.useClip {
			e.store, e.fkey, e.foff = true, fp.clipKey, fp.off
		}
	}
	p.c.PushLayerWith(gfx.LayerOptions{Opacity: it.opacity, Op: gfx.CompositeOp(it.blend), Mask: mask})
	e.pushed = true
	p.effects = append(p.effects, e)
}

// boundEffectLayers sizes effect-group layers by the ink bounds of the
// group instead of the whole clip region (tests turn it off to compare).
var boundEffectLayers = true

// groupInk is the device-space ink extent of an effect group.
type groupInk struct {
	r   geom.Rect
	has bool // r is meaningful (something in the group may paint)
	ok  bool // the extent is known
	end int  // index of the matching dPop
}

func (g *groupInk) add(r geom.Rect, has, ok bool) {
	if !ok {
		g.ok = false
	}
	if !has || !g.ok {
		return
	}
	if !g.has {
		g.r, g.has = r, true
		return
	}
	g.r = g.r.Union(r)
}

// groupBounds returns the device-space bounds of everything effect group
// p.items[i] (a dPush) may paint, including filter growth: has reports
// whether anything paints at all, ok whether the bounds are known. Nested
// groups are computed in the same pass and memoized, so the total cost
// per paint is linear in the number of items inside effect groups.
func (p *painter) groupBounds(i int) (r geom.Rect, has, ok bool) {
	if g, found := p.groups[i]; found {
		return g.r, g.has, g.ok
	}
	if p.groups == nil {
		p.groups = make(map[int]groupInk)
	}
	type frame struct {
		idx int
		g   groupInk
	}
	stack := []frame{{idx: i, g: groupInk{ok: true}}}
	for k := i + 1; k < len(p.items) && len(stack) > 0; k++ {
		it := &p.items[k]
		top := &stack[len(stack)-1].g
		switch it.kind {
		case dPush:
			if g, found := p.groups[k]; found && g.end > k {
				top.add(g.r, g.has, g.ok)
				k = g.end
				continue
			}
			stack = append(stack, frame{idx: k, g: groupInk{ok: true}})
		case dPop:
			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			g := f.g
			g.end = k
			if g.ok && g.has {
				g.r, g.ok = p.growFilters(&p.items[f.idx], g.r)
			}
			if g.ok && itemBackdrop(&p.items[f.idx]) {
				// the filtered backdrop paints the whole border box
				r, ok := p.backdropDevRect(&p.items[f.idx])
				g.add(r, true, ok)
			}
			p.groups[f.idx] = g
			if len(stack) > 0 {
				stack[len(stack)-1].g.add(g.r, g.has, g.ok)
			}
		case dHit:
		case dCanvas:
			top.ok = false
		default:
			if !top.ok {
				continue
			}
			ir, iok := p.itemInk(it)
			top.add(ir, true, iok)
		}
	}
	for _, f := range stack {
		// unterminated group (range ends): unknown
		p.groups[f.idx] = groupInk{end: len(p.items)}
	}
	g := p.groups[i]
	return g.r, g.has, g.ok
}

// itemInk returns a conservative device-space bounding box of what item it
// paints (its rect grown by inkMargin plus slack).
func (p *painter) itemInk(it *ditem) (geom.Rect, bool) {
	r := it.rect
	m := inkMargin(it) + 4
	switch it.kind {
	case dReplaced:
		if b := it.box; b != nil && b.repl != nil && b.repl.kind == replVideo {
			return geom.Rect{}, false // the poster is not clipped to the box (object-fit)
		}
	case dTableBorders:
		// collapsed borders straddle the grid lines
		if b := it.box; b != nil && b.tableRes() != nil {
			w := 0.0
			for _, s := range b.tableRes().res.Borders {
				w = math.Max(w, s.Width)
			}
			m += w
		}
	}
	if !(m < 1e6) {
		return geom.Rect{}, false
	}
	r = geom.Rect{Min: geom.Pt(r.Min.X-m, r.Min.Y-m), Max: geom.Pt(r.Max.X+m, r.Max.Y+m)}
	d := p.world(it.sp).TransformRect(r)
	if !finiteRect(d) || !(d.W() < 1e7) || !(d.H() < 1e7) {
		return geom.Rect{}, false
	}
	return d, true
}

// growFilters grows device-space ink bounds r by how far the filters of
// group it can spread ink (blur, drop-shadow; color filters keep
// transparent pixels transparent). Mirrors applyFilters.
func (p *painter) growFilters(it *ditem, r geom.Rect) (geom.Rect, bool) {
	if len(it.filters) == 0 {
		return r, true
	}
	m := p.world(it.sp)
	scale := math.Sqrt(math.Abs(m.A*m.D - m.B*m.C))
	if !(scale > 0) {
		scale = 1
	}
	for _, f := range it.filters {
		g := 0.0
		switch f.Kind {
		case css.FilterBlur:
			if f.Amount > 0 {
				s := f.Amount * scale
				if !(s < 1e4) {
					return r, false
				}
				g = float64(filter.BlurMargin(s)) + 2
			}
		case css.FilterDropShadow:
			s := f.Shadow
			dx, dy := m.A*s.OffsetX+m.C*s.OffsetY, m.B*s.OffsetX+m.D*s.OffsetY
			sd := s.Blur / 2 * scale
			off := math.Abs(dx) + math.Abs(dy)
			if !(sd < 1e4) || !(off < 1e6) {
				return r, false
			}
			g = float64(filter.BlurMargin(sd)) + off + 2
		}
		r = geom.Rect{Min: geom.Pt(r.Min.X-g, r.Min.Y-g), Max: geom.Pt(r.Max.X+g, r.Max.Y+g)}
	}
	return r, true
}

func (p *painter) pop() {
	if p.skipping > 0 {
		p.skipping--
		if p.skipping > 0 {
			return
		}
		if n := len(p.effects); n > 0 {
			e := p.effects[n-1]
			p.effects = p.effects[:n-1]
			if e.pushed {
				p.c.PopLayer()
			}
			if e.clipped {
				p.c.Restore()
			}
		}
		return
	}
	n := len(p.effects)
	if n == 0 {
		return
	}
	e := p.effects[n-1]
	p.effects = p.effects[:n-1]
	p.unapply()
	if e.pushed {
		if len(e.it.filters) > 0 {
			p.applyFilters(e.it)
			if e.store {
				p.filterCacheStore(e.fkey, e.foff)
			}
		}
		p.c.PopLayer()
	}
	if e.clipped {
		p.c.Restore()
	}
}

// applyFilters applies CSS filter functions to the current layer image.
func (p *painter) applyFilters(it *ditem) {
	if p.c.VectorSink() != nil {
		return
	}
	m := p.world(it.sp)
	stages := buildFilterStages(it.filters, m)
	if len(stages) == 0 {
		return
	}
	img := p.c.Target()
	if img == nil || img.Rect.Empty() {
		return
	}
	cur := runFilterStages(img, img.Rect, stages, filter.EdgeNone, true)
	if cur != nil && cur != img {
		copyInto(img, cur)
	}
}

func copyInto(dst, src *image.RGBA) {
	r := dst.Rect.Intersect(src.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		di := dst.PixOffset(r.Min.X, y)
		si := src.PixOffset(r.Min.X, y)
		copy(dst.Pix[di:di+4*r.Dx()], src.Pix[si:si+4*r.Dx()])
	}
}

func nrgba(c css.Color) color.NRGBA { return color.NRGBA{c.R, c.G, c.B, c.A} }

func solid(c css.Color) gfx.Solid { return gfx.Solid{R: c.R, G: c.G, B: c.B, A: c.A} }

func blendOp(m css.BlendMode) gfx.CompositeOp {
	switch m {
	case css.BlendModeMultiply:
		return gfx.Multiply
	case css.BlendModeScreen:
		return gfx.Screen
	case css.BlendModeOverlay:
		return gfx.Overlay
	case css.BlendModeDarken:
		return gfx.Darken
	case css.BlendModeLighten:
		return gfx.Lighten
	case css.BlendModeColorDodge:
		return gfx.ColorDodge
	case css.BlendModeColorBurn:
		return gfx.ColorBurn
	case css.BlendModeHardLight:
		return gfx.HardLight
	case css.BlendModeSoftLight:
		return gfx.SoftLight
	case css.BlendModeDifference:
		return gfx.Difference
	case css.BlendModeExclusion:
		return gfx.Exclusion
	case css.BlendModeHue:
		return gfx.Hue
	case css.BlendModeSaturation:
		return gfx.Saturation
	case css.BlendModeColor:
		return gfx.Color
	case css.BlendModeLuminosity:
		return gfx.Luminosity
	case css.BlendModePlusLighter:
		return gfx.Lighter
	}
	return gfx.SourceOver
}

// draw paints one display item (transform and clip already applied).
func (p *painter) draw(it *ditem) {
	b := it.box
	switch it.kind {
	case dCanvas:
		p.paintCanvasBackground(it)
	case dBox:
		if !visible(b) {
			return
		}
		p.paintBoxDecorations(b, it.rect, it.opacity == -1)
	case dInlineBox:
		if !visible(b) {
			return
		}
		p.paintInlineBox(it)
	case dText:
		if it.fr.style != nil && it.fr.style.Visibility != css.VisibilityVisible {
			return
		}
		p.paintText(it)
	case dReplaced:
		if !visible(b) {
			return
		}
		p.paintReplaced(b)
	case dOutline:
		p.paintOutline(b, it.rect)
	case dTableBorders:
		if !visible(b) {
			return
		}
		p.paintTableBorders(b)
	case dScrollbars:
		if b != nil && !visible(b) {
			return
		}
		p.paintScrollbars(b)
	}
}

// deviceScale returns the current transform's uniform scale factor.
func (p *painter) deviceScale() float64 {
	m := p.c.Transform()
	s := math.Sqrt(math.Abs(m.A*m.D - m.B*m.C))
	if !(s > 0) || math.IsInf(s, 0) {
		return 1
	}
	return s
}
