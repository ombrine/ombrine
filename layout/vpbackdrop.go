package layout

import (
	"hash/maphash"
	"image"
	"math"
	"slices"
	"weak"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/filter"
	"browser/internal/geom"
)

// Backdrop-filter groups in the viewport layer.
//
// A fixed (or viewport-sticky) element with a backdrop-filter (a
// translucent blurred header) filters whatever scrolls under it, so it
// cannot be cached with the rest of the viewport layer. The display
// list still splits (computeSplit) when every backdrop-filter group is
// a top-level group of the viewport layer: a frame painting the
// viewport layer over the scrolling layer's pixels gives the right
// result (applyBackdrop reads them), and an embedder that composites
// the viewport layer from captured images (the compositor) captures it
// in segments separated by the backdrop groups (ViewportSegments,
// PaintViewportSegment) and applies each backdrop over its own pixels
// in between (ApplyBackdrop: the same drawing as applyBackdrop, from
// plain values that stay valid off the tree's goroutine).

// Backdrop is how a viewport-layer backdrop-filter group applies its
// backdrop, for ApplyBackdrop.
type Backdrop struct {
	clips   []clipStep // the group's clip chain (outermost first)
	box     geom.Rect  // border box (local)
	radii   gfx.CornerRadii
	m       geom.Matrix // canvas transform of the group's space
	filters []css.FilterFunc
	opacity float64
	cache   weak.Pointer[paintCacheT] // document paint cache (thread-safe, no tree ref)
}

type clipStep struct {
	m     geom.Matrix
	rect  geom.Rect
	radii gfx.CornerRadii
	path  *gfx.Path
	rule  gfx.FillRule
}

// Dev returns the device rectangle the backdrop reads and paints (its
// border box), rounded out.
func (b *Backdrop) Dev() image.Rectangle {
	d := b.m.TransformRect(b.box)
	if !finiteRect(d) || !(d.W() < 1e7) || !(d.H() < 1e7) {
		return image.Rectangle{}
	}
	return image.Rect(int(math.Floor(d.Min.X)), int(math.Floor(d.Min.Y)), int(math.Ceil(d.Max.X)), int(math.Ceil(d.Max.Y)))
}

// Translated returns b moved by dy device pixels (a backdrop of
// scrolling content composited at another scroll offset).
func (b *Backdrop) Translated(dy float64) *Backdrop {
	if b == nil || dy == 0 {
		return b
	}
	tr := geom.Translate(0, dy)
	nb := *b
	nb.m = tr.Mul(b.m)
	nb.clips = slices.Clone(b.clips)
	for i := range nb.clips {
		nb.clips[i].m = tr.Mul(nb.clips[i].m)
	}
	return &nb
}

// ViewportSegment is a part of the viewport layer: the items between
// two backdrop-filter groups (the first segment starts at the layer's
// start, each next one at a backdrop group, which it holds; the
// viewport scrollbars are not in any).
type ViewportSegment struct {
	lo, hi   int
	Backdrop *Backdrop // applied before the segment is composited (nil for the first)
}

// ViewportSegments returns the segments of the viewport layer for
// canvas transform base (the frame's: scale by the device pixel ratio,
// translate by the viewport scroll offset). One segment (without a
// backdrop) when the layer has no backdrop-filter group. Valid only when
// ScrollLayerSplit(In) is true.
func (t *Tree) ViewportSegments(base geom.Matrix) []ViewportSegment {
	k, ok := t.layerSplit()
	if !ok {
		return nil
	}
	items, vp := t.dl.items, t.split.vp
	lo := k
	if vp != nil {
		lo = t.split.first
	}
	n := len(items)
	if n > 0 && items[n-1].kind == dScrollbars && items[n-1].box == nil {
		n-- // the viewport scrollbars (PaintViewportLayerBar)
	}
	segs := []ViewportSegment{{lo: lo, hi: n}}
	if !t.split.vpBackdrop {
		return segs
	}
	gen := t.nextGen()
	depth := 0
	for i := lo; i < n; i++ {
		if vp != nil && !vp[i] {
			continue
		}
		it := &items[i]
		switch it.kind {
		case dPush:
			if depth == 0 && itemBackdrop(it) {
				segs[len(segs)-1].hi = i
				segs = append(segs, ViewportSegment{lo: i, hi: n, Backdrop: newBackdrop(it, base, gen, t.doc)})
			}
			depth++
		case dPop:
			depth--
		}
	}
	return segs
}

// newBackdrop returns the backdrop of backdrop group item it for canvas
// transform base.
func newBackdrop(it *ditem, base geom.Matrix, gen int, doc *dom.Document) *Backdrop {
	b := &Backdrop{box: it.rect, m: base.Mul(it.sp.worldMatrix(gen)), opacity: it.opacity,
		filters: slices.Clone(it.box.Style.BackdropFilter), radii: borderRadii(it.box.Style, it.rect.W(), it.rect.H()),
		cache: weak.Make(paintCacheOf(doc))}
	var chain []*clipNode
	for c := it.clip; c != nil && len(chain) <= 256; c = c.parent {
		chain = append(chain, c)
	}
	for j := len(chain) - 1; j >= 0; j-- {
		c := chain[j]
		st := clipStep{m: base.Mul(c.sp.worldMatrix(gen)), rect: c.rect, radii: c.radii, rule: c.rule}
		if c.path != nil {
			st.path = c.path.Clone()
		}
		b.clips = append(b.clips, st)
	}
	return b
}

// PaintViewportSegment paints segment s of the viewport layer (see
// ViewportSegments); a backdrop group at its start paints its content
// only (its backdrop is applied with ApplyBackdrop).
func (t *Tree) PaintViewportSegment(c *gfx.Canvas, dirty geom.Rect, s ViewportSegment) {
	if t == nil || c == nil || t.displayList() == nil {
		return
	}
	if _, ok := t.layerSplit(); !ok || s.lo < 0 || s.hi > len(t.dl.items) || s.lo > s.hi {
		return
	}
	t.split.noBackdrop = true
	defer func() { t.split.noBackdrop = false }()
	t.paintLayer(c, dirty, s.lo, s.hi, t.split.vp, true)
}

// ApplyBackdrop applies backdrop b to the pixels of c's target (as the
// group's push does while painting: applyBackdrop). Safe on any
// goroutine: b holds no reference to the tree.
func ApplyBackdrop(c *gfx.Canvas, b *Backdrop) {
	if b == nil || c.VectorSink() != nil {
		return
	}
	c.Save()
	for _, st := range b.clips {
		c.SetTransform(st.m)
		switch {
		case st.path != nil:
			c.ClipPath(st.path, st.rule)
		case st.radii.IsZero():
			c.ClipRect(st.rect)
		default:
			path := gfx.NewPath()
			path.RoundRect(st.rect.Min.X, st.rect.Min.Y, st.rect.W(), st.rect.H(), st.radii)
			c.ClipPath(path, gfx.NonZero)
		}
	}
	applyBackdrop(c, b)
	c.Restore()
}

var (
	backdropSeed1      = maphash.MakeSeed()
	backdropSeed2      = maphash.MakeSeed()
	backdropCacheMinPx = 4096
)

type backdropKey struct {
	filterSig uint64
	irW, irH  int
	outRel    image.Rectangle
	inRel     image.Rectangle
	pixH1     uint64
	pixH2     uint64
}

func hashFilterStages(stages []filterStage) (sig uint64, hasSpread bool) {
	var h hasher
	h.reset()
	for _, st := range stages {
		h.wb(byte(st.kind))
		switch st.kind {
		case stageColorMatrix:
			for _, v := range st.mat {
				writeF(&h, v)
			}
		case stageBlur:
			hasSpread = true
			writeF(&h, st.sigma)
		case stageDropShadow:
			hasSpread = true
			writeF(&h, st.dx)
			writeF(&h, st.dy)
			writeF(&h, st.sigma)
			h.wb(st.col.R)
			h.wb(st.col.G)
			h.wb(st.col.B)
			h.wb(st.col.A)
		}
	}
	return h.Sum64(), hasSpread
}

func hashRGBA128(img *image.RGBA, r image.Rectangle) (uint64, uint64) {
	in := r.Intersect(img.Rect)
	if in.Empty() {
		return 0, 0
	}
	var h1, h2 maphash.Hash
	h1.SetSeed(backdropSeed1)
	h2.SetSeed(backdropSeed2)
	n := in.Dx() * 4
	for y := in.Min.Y; y < in.Max.Y; y++ {
		off := img.PixOffset(in.Min.X, y)
		row := img.Pix[off : off+n]
		h1.Write(row)
		h2.Write(row)
	}
	return h1.Sum64(), h2.Sum64()
}

// applyBackdrop filters c's target under b's border box (the clip chain
// already applied) and draws the result there, clipped to the box.
func applyBackdrop(c *gfx.Canvas, b *Backdrop) {
	if b.opacity <= 0 {
		return
	}
	m := b.m
	cb := c.ClipBounds()
	dev := m.TransformRect(b.box)
	if !finiteRect(dev) || !rectsIntersect(dev, cb) {
		return
	}
	stages := buildFilterStages(b.filters, m)
	if len(stages) == 0 {
		return
	}
	img := c.Target()
	if img == nil {
		return
	}
	ir := image.Rect(int(math.Floor(dev.Min.X)), int(math.Floor(dev.Min.Y)), int(math.Ceil(dev.Max.X)), int(math.Ceil(dev.Max.Y))).Intersect(img.Rect)
	if ir.Empty() || ir.Dx()*ir.Dy() > maxBackdropPixels {
		return
	}
	// Damage clipping: only filter the portion of the backdrop intersecting
	// the current canvas clip bounds (with stage-0 input reach preserved).
	outR := ir
	if finiteRect(cb) {
		cbI := image.Rect(
			max(ir.Min.X, int(math.Floor(math.Max(cb.Min.X, float64(ir.Min.X))))),
			max(ir.Min.Y, int(math.Floor(math.Max(cb.Min.Y, float64(ir.Min.Y))))),
			min(ir.Max.X, int(math.Ceil(math.Min(cb.Max.X, float64(ir.Max.X))))),
			min(ir.Max.Y, int(math.Ceil(math.Min(cb.Max.Y, float64(ir.Max.Y))))),
		)
		outR = ir.Intersect(cbI)
	}
	if outR.Empty() {
		return
	}
	src := img.SubImage(ir).(*image.RGBA)
	var out *image.RGBA
	var pc *paintCacheT
	if useFilterCache {
		pc = b.cache.Value()
	}
	var bk backdropKey
	canCache := false
	if pc != nil {
		fsig, hasSpread := hashFilterStages(stages)
		area := outR.Dx() * outR.Dy()
		if (hasSpread && area >= 256) || area >= backdropCacheMinPx {
			need := stageRects(stages, outR, ir, filter.EdgeDuplicate)
			inR := stageInputRect(stages[0], need[0], ir, true)
			h1, h2 := hashRGBA128(src, inR)
			bk = backdropKey{
				filterSig: fsig,
				irW:       ir.Dx(),
				irH:       ir.Dy(),
				outRel:    outR.Sub(ir.Min),
				inRel:     inR.Sub(ir.Min),
				pixH1:     h1,
				pixH2:     h2,
			}
			canCache = true
			if cached, _ := pc.get(bk).(*image.RGBA); cached != nil && cached.Rect == bk.outRel {
				out = &image.RGBA{Pix: cached.Pix, Stride: cached.Stride, Rect: outR}
			}
		}
	}
	if out == nil {
		out = runFilterStages(src, outR, stages, filter.EdgeDuplicate, false)
		if out == nil || out == src {
			return
		}
		if canCache && out.Rect == outR {
			if n := len(out.Pix); n <= docPaintCacheBudget()/2 {
				stored := &image.RGBA{Pix: out.Pix, Stride: out.Stride, Rect: bk.outRel}
				pc.put(bk, stored, n)
			}
		}
	}
	c.Save()
	c.SetTransform(m)
	if !b.radii.IsZero() {
		path := gfx.NewPath()
		path.RoundRect(b.box.Min.X, b.box.Min.Y, b.box.W(), b.box.H(), b.radii)
		c.ClipPath(path, gfx.NonZero)
	} else {
		c.ClipRect(b.box)
	}
	c.SetTransform(geom.Identity)
	if b.opacity < 1 {
		// the element's opacity applies to its filtered backdrop too
		c.SetGlobalAlpha(b.opacity)
	} else {
		c.SetCompositeOp(gfx.Copy)
	}
	r := geom.Rect{Min: geom.Pt(float64(outR.Min.X), float64(outR.Min.Y)), Max: geom.Pt(float64(outR.Max.X), float64(outR.Max.Y))}
	c.DrawImage(out, r, r, false)
	c.Restore()
}
