package layout

import (
	"encoding/binary"
	"hash/maphash"
	"math"
	"slices"

	"browser/gfx"
	"browser/internal/geom"
)

// Layers in paint order.
//
// The layer split (bands.go) gives two layers: the scrolling layer and
// the viewport layer painted over it. Fixed content painted below later
// scrolling content can be hoisted over the scrolling layer only where
// nothing painted after it overlaps it; a real overlap (bsky's fixed
// column border under the feed, a sticky banner under a z-index header)
// used to send every frame of the page to the main thread.
//
// PaintLayers partitions the display list into an ordered list of layers
// instead, each holding items of one kind (scrolling: painted into
// document-space bands; viewport: moving with the viewport), composited
// in order. The partition is the one Chromium's overlap testing makes:
// the display list is walked in paint order by units (a top-level item,
// or a whole top-level effect group), and each unit goes into the lowest
// layer of its kind at or above every layer holding an earlier unit it
// overlaps, a new layer on top when there is none. A top-level
// backdrop-filter group, of either kind, goes strictly above every layer
// it overlaps: its backdrop is applied over the layers below its own
// before that one is composited (LayerBackdrops), so it overlaps nothing
// of its layer painted before it. Viewport units are
// swept over the scroll range given (their rectangle at every offset of
// it), so the plan holds for every offset of the range: with the whole
// scroll range it does not change while the page scrolls. Units that
// overlap nothing stay in the first layer of their kind, so a page whose
// fixed content is never overlapped gets two layers, as before. Without
// interleaved fixed content or scrolling backdrop groups, the viewport
// layer is cut at its top-level backdrop groups (as ViewportSegments).
//
// The overlap test is conservative (rectangles grown like hoistable's,
// row buckets that merge rectangles past a few per row): an overestimate
// only lifts a unit higher than needed. Upper scrolling layers are
// painted on transparent pixels and composited source-over. A scrolling
// unit that is a group with a blend mode (mix-blend-mode: amazon's
// product images, multiply) and must go above the first layer goes into
// a blend layer instead (Chromium composites such a group as a layer
// with its blend mode): one holding only groups of that blend mode that
// do not overlap each other, painted without the mode (PaintLayerTo with
// backdrop false: the groups isolated on transparent pixels) and
// composited with it (PaintLayer.Blend), which is the same arithmetic as
// the group's own compositing over what is below it. Units with blend
// modes nested inside them, or viewport units with one, still make the
// plan fail above the first layer. The number of layers is bounded by
// maxPaintLayers.

// maxPaintLayers bounds the layers of a plan (more: PaintLayers fails).
const maxPaintLayers = 16

// PaintLayer is a layer of a plan (Tree.PaintLayers).
type PaintLayer struct {
	// Viewport: the layer moves with the viewport (fixed and
	// viewport-sticky content); otherwise it is document content cached
	// in bands
	Viewport bool
	// Index is the layer's position in the plan; Scroll its position
	// among the scrolling layers (-1 for viewport layers): the first
	// scrolling layer is painted opaque (white below), the others on
	// transparent pixels
	Index, Scroll int
	// Blend, when not source-over, marks a blend layer (scrolling): its
	// groups' blend mode, which PaintLayerTo with backdrop false leaves
	// out; the embedder composites the layer with it
	Blend    gfx.CompositeOp
	backdrop int    // dPush index of the first backdrop group of the layer, -1
	id       uint64 // plan identity
}

// HasBackdrop reports whether the layer holds backdrop-filter groups
// whose backdrops are applied before it is composited (LayerBackdrops).
func (l PaintLayer) HasBackdrop() bool { return l.backdrop >= 0 }

// Plan identifies the item assignment of the plan the layer belongs to:
// plans with equal identities paint the same items into each layer.
func (l PaintLayer) Plan() uint64 { return l.id }

type layerPlan struct {
	key    planKey
	ok     bool
	why    string
	layers []PaintLayer
	in     [][]bool // in[l][i]: item i is painted in layer l
	lo, hi []int    // item range of each layer
	bds    [][]int  // dPush indexes of the backdrop groups of each layer
	// blendTops: the dPush indexes of the groups of each blend layer
	blendTops [][]int
	id        uint64
}

type planKey struct{ x0, x1, y0, y1 float64 }

// PaintLayers returns the layers of the display list in paint order (see
// "Layers in paint order") for the viewport showing document rectangle
// view, valid for every root scroll offset from view scrolled up by up
// to view scrolled down by down, without the viewport scrollbars (painted
// over everything: PaintViewportLayerBar). ok is false when the display
// list cannot be split (SplitFailure says why). Memoized per display
// list and range.
func (t *Tree) PaintLayers(view geom.Rect, up, down float64) ([]PaintLayer, bool) {
	if t == nil || t.displayList() == nil {
		return nil, false
	}
	t.splitWhy = ""
	if _, ok := t.layerSplit(); !ok {
		t.splitWhy = t.split.why
		return nil, false
	}
	key := planKey{view.Min.X, view.Max.X, view.Min.Y - up, view.Max.Y + down}
	p := t.split.plan
	if p == nil || t.split.vp != nil && p.key != key {
		alt := &t.split.planAlt
		j := slices.IndexFunc(alt[:], func(q *layerPlan) bool { return q != nil && q.key == key })
		if j >= 0 {
			p = alt[j]
		} else {
			p = t.computePlan(view, up, down)
			p.key = key
			j = len(alt) - 1
		}
		// (most recent first: the returned plan leaves the list, the
		// previous one enters it)
		copy(alt[1:j+1], alt[:j])
		alt[0], t.split.plan = t.split.plan, p
	}
	if !p.ok {
		t.splitWhy = p.why
		return nil, false
	}
	return p.layers, true
}

// planFor returns the current plan if layer l belongs to it.
func (t *Tree) planFor(l PaintLayer) *layerPlan {
	if t == nil || t.displayList() == nil {
		return nil
	}
	if _, ok := t.layerSplit(); !ok {
		return nil
	}
	p := t.split.plan
	if p == nil || !p.ok || p.id != l.id || l.Index < 0 || l.Index >= len(p.layers) {
		return nil
	}
	return p
}

// PaintLayerTo paints layer l (from the current plan) of the part of the
// document intersecting dirty, like Paint. backdrop false paints the
// layer for an embedder that composites it: its backdrop groups without
// their backdrops (applied with ApplyBackdrop over what it composited
// below), a blend layer's groups without their blend mode (the layer is
// composited with l.Blend).
func (t *Tree) PaintLayerTo(c *gfx.Canvas, dirty geom.Rect, l PaintLayer, backdrop bool) {
	p := t.planFor(l)
	if p == nil || c == nil {
		return
	}
	if !backdrop {
		t.split.noBackdrop = true
		defer func() { t.split.noBackdrop = false }()
		if l.Blend != gfx.SourceOver && l.Index < len(p.blendTops) {
			// the groups painted source-over (isolated on transparent
			// pixels): the embedder composites the layer with l.Blend
			items := t.dl.items
			tops := p.blendTops[l.Index]
			saved := make([]uint8, len(tops))
			for k, i := range tops {
				if i < len(items) {
					saved[k], items[i].blend = items[i].blend, 0
				}
			}
			defer func() {
				for k, i := range tops {
					if i < len(items) {
						items[i].blend = saved[k]
					}
				}
			}()
		}
	}
	t.paintLayer(c, dirty, p.lo[l.Index], p.hi[l.Index], p.in[l.Index], true)
}

// LayerBandItemsFor is BandItemsFor for scrolling layer l of the current
// plan: the hashes and items of the listed bands of that layer only.
func (t *Tree) LayerBandItemsFor(l PaintLayer, bandHeight float64, bands []int) ([]uint64, [][]BandItem) {
	p := t.planFor(l)
	if p == nil || l.Viewport {
		return nil, nil
	}
	items := make([][]BandItem, len(bands))
	hs := t.bandScanSel(bandHeight, bands, items, p.in[l.Index])
	if hs == nil {
		return nil, nil
	}
	return hs, items
}

// LayerBackdrops returns the backdrops of the backdrop-filter groups of
// layer l, for canvas transform base (as ViewportSegments: the frame's,
// scroll offset included). They overlap nothing else of the layer
// painted before them: applied over what is composited below the layer
// (in any order: they do not overlap each other either), then the layer
// (painted with PaintLayerTo backdrop false) over them.
func (t *Tree) LayerBackdrops(l PaintLayer, base geom.Matrix) []*Backdrop {
	p := t.planFor(l)
	if p == nil || l.Index >= len(p.bds) {
		return nil
	}
	gen := t.nextGen()
	var out []*Backdrop
	for _, i := range p.bds[l.Index] {
		if i >= 0 && i < len(t.dl.items) {
			out = append(out, newBackdrop(&t.dl.items[i], base, gen, t.doc))
		}
	}
	return out
}

// layerRowCap is the number of rectangles a row bucket of a layer's
// overlap index keeps apart (past it, rectangles are merged).
const layerRowCap = 8

// layerIndex is the footprint of a layer for the overlap test: the
// rectangles of its units by rows of the swept view.
type layerIndex struct {
	rows [][]geom.Rect
	bbox geom.Rect
	any  bool
}

func (x *layerIndex) add(r geom.Rect, a, b int) {
	if x.rows == nil {
		return
	}
	for k := a; k <= b; k++ {
		row := x.rows[k]
		if len(row) < layerRowCap {
			x.rows[k] = append(row, r)
			continue
		}
		// merge into the rectangle that grows least
		bi, best := 0, math.Inf(1)
		for m, s := range row {
			u := s.Union(r)
			if g := u.W()*u.H() - s.W()*s.H(); g < best {
				bi, best = m, g
			}
		}
		row[bi] = row[bi].Union(r)
	}
	if !x.any {
		x.bbox, x.any = r, true
	} else {
		x.bbox = x.bbox.Union(r)
	}
}

func (x *layerIndex) hits(r geom.Rect, a, b int, checks *int) bool {
	if x.rows == nil || !x.any || !rectsIntersect(r, x.bbox) {
		return false
	}
	for k := a; k <= b; k++ {
		for _, s := range x.rows[k] {
			*checks++
			if rectsIntersect(r, s) {
				return true
			}
		}
	}
	return false
}

// maxLayerBackdrops bounds the backdrop-filter groups of a layer.
const maxLayerBackdrops = 256

// maxPlanChecks bounds the rectangle comparisons of a plan.
const maxPlanChecks = 1 << 24

func (t *Tree) computePlan(view geom.Rect, up, down float64) *layerPlan {
	p := &layerPlan{}
	items, vp, k := t.dl.items, t.split.vp, t.split.k
	isV := func(i int) bool {
		if vp != nil {
			return vp[i]
		}
		return i >= k
	}
	n := len(items)
	if n > 0 && items[n-1].kind == dScrollbars && items[n-1].box == nil && isV(n-1) {
		n-- // the viewport scrollbars (PaintViewportLayerBar)
	}
	lay := make([]uint8, n)
	p.layers = []PaintLayer{{backdrop: -1}}
	p.bds = [][]int{nil}
	p.blendTops = [][]int{nil}
	newLayer := func(v bool, bd int) int {
		if len(p.layers) >= maxPaintLayers {
			return -1
		}
		p.layers = append(p.layers, PaintLayer{Viewport: v, Index: len(p.layers), backdrop: bd})
		p.bds = append(p.bds, nil)
		p.blendTops = append(p.blendTops, nil)
		if bd >= 0 {
			p.bds[len(p.bds)-1] = []int{bd}
		}
		return len(p.layers) - 1
	}
	fail := func(why string) *layerPlan {
		return &layerPlan{why: why}
	}
	if vp == nil && !t.split.sBackdrop {
		// the viewport layer is a suffix: over everything, cut at its
		// top-level backdrop groups
		cur, depth := -1, 0
		for i := k; i < n; i++ {
			it := &items[i]
			if depth == 0 && (cur < 0 || it.kind == dPush && itemBackdrop(it)) {
				bd := -1
				if it.kind == dPush && itemBackdrop(it) {
					bd = i
				}
				if cur = newLayer(true, bd); cur < 0 {
					return fail("too many layers")
				}
			}
			lay[i] = uint8(cur)
			switch it.kind {
			case dPush:
				depth++
			case dPop:
				depth--
			}
		}
		return p.finish(lay, len(items))
	}
	if !finiteRect(view) || !(up >= 0) || !(down >= 0) {
		return fail("no layer split")
	}
	sv := geom.Rect{Min: geom.Pt(view.Min.X, view.Min.Y-up), Max: geom.Pt(view.Max.X, view.Max.Y+down)}
	if !finiteRect(sv) || !(sv.H() < 1e8) {
		return fail("no layer split")
	}
	rowH := math.Max(hoistRow, sv.H()/4096)
	nrow := int(math.Ceil(sv.H()/rowH)) + 1
	rowRange := func(r geom.Rect) (int, int) {
		a := int((r.Min.Y - sv.Min.Y) / rowH)
		b := int((r.Max.Y - sv.Min.Y) / rowH)
		return max(min(a, nrow-1), 0), max(min(b, nrow-1), 0)
	}
	gen := t.nextGen()
	reach := filterReach(items, gen)
	memo := t.clipMemoMap()
	sweep := func(r geom.Rect) geom.Rect {
		return geom.Rect{Min: geom.Pt(r.Min.X, r.Min.Y-up), Max: geom.Pt(r.Max.X, r.Max.Y+down)}
	}
	idx := make([]*layerIndex, 0, maxPaintLayers)
	idx = append(idx, &layerIndex{}) // (layer 0: nothing is below it)
	checks := 0
	var parts [4]geom.Rect
	var unit []geom.Rect
	const unitCap = 64
	for i := 0; i < n; {
		it := &items[i]
		end := i
		if it.kind == dPop {
			return fail("unbalanced effect groups")
		}
		if it.kind == dPush {
			depth := 0
			for end = i; end < n; end++ {
				switch items[end].kind {
				case dPush:
					depth++
				case dPop:
					depth--
				}
				if depth == 0 {
					break
				}
			}
			if end >= n {
				return fail("unbalanced effect groups")
			}
		}
		v := isV(i)
		backdrop := it.kind == dPush && itemBackdrop(it)
		// topBlend: the unit is a group with a blend mode; nested: a
		// blend mode inside it
		topBlend := it.kind == dPush && gfx.CompositeOp(it.blend) != gfx.SourceOver
		nested := false
		unit = unit[:0]
		for j := i; j <= end; j++ {
			x := &items[j]
			if j > i && x.kind == dPush && gfx.CompositeOp(x.blend) != gfx.SourceOver {
				nested = true
			}
			if x.kind == dPop || x.kind == dHit || x.kind == dPush && !itemBackdrop(x) {
				continue
			}
			np, ok := boxInkParts(x, &parts)
			if ok {
				for q := 0; q < np; q++ {
					parts[q] = parts[q].Intersect(x.rect)
				}
			} else if x.kind == dScrollbars && x.box != nil {
				np = scrollbarParts(x, &parts)
			} else {
				parts[0], np = x.rect, 1
			}
			mx, my := hoistMargins(x)
			if reach != nil {
				mx += reach[j]
				my += reach[j]
			}
			wm := x.sp.worldMatrix(gen)
			cb, clipped := clipDocBounds(x.clip, gen, memo)
			for q := 0; q < np; q++ {
				r := parts[q]
				r = geom.Rect{Min: geom.Pt(r.Min.X-mx, r.Min.Y-my), Max: geom.Pt(r.Max.X+mx, r.Max.Y+my)}
				r = xformRect(wm, r)
				if !finiteRect(r) {
					return fail("unbounded content")
				}
				if clipped {
					if r = r.Intersect(cb); r.Empty() {
						continue
					}
				}
				if v {
					r = sweep(r)
				}
				if !rectsIntersect(r, sv) {
					continue
				}
				r = r.Intersect(sv)
				if len(unit) < unitCap {
					unit = append(unit, r)
				} else {
					unit[unitCap-1] = unit[unitCap-1].Union(r)
				}
			}
		}
		// the highest layer holding something the unit overlaps
		d := 0
		for l := len(p.layers) - 1; l >= 1 && d == 0; l-- {
			for _, r := range unit {
				a, b := rowRange(r)
				if idx[l].hits(r, a, b, &checks) {
					d = l
					break
				}
			}
			if checks > maxPlanChecks {
				return fail("too much overlap")
			}
		}
		// (a backdrop group goes strictly above what it overlaps: its
		// backdrop is applied over the layers below its own, before that
		// one is composited; several may share a layer)
		from := d
		if backdrop {
			from = d + 1
		}
		target := -1
		blendLayer := topBlend && !v && d > 0
		if blendLayer {
			if nested || backdrop {
				return fail("blend mode above fixed content")
			}
			// (strictly above what it overlaps: a blend layer's groups do
			// not overlap each other)
			op := gfx.CompositeOp(it.blend)
			for l := d + 1; l < len(p.layers); l++ {
				if p.layers[l].Blend == op {
					target = l
					break
				}
			}
			if target < 0 {
				if target = newLayer(false, -1); target >= 0 {
					p.layers[target].Blend = op
				}
			}
		} else {
			for l := from; l < len(p.layers); l++ {
				if p.layers[l].Viewport == v && p.layers[l].Blend == gfx.SourceOver {
					target = l
					break
				}
			}
			if target < 0 {
				target = newLayer(v, -1)
			}
		}
		if target < 0 {
			return fail("too many layers")
		}
		if blendLayer {
			p.blendTops[target] = append(p.blendTops[target], i)
		}
		if backdrop {
			if p.layers[target].backdrop < 0 {
				p.layers[target].backdrop = i
			}
			if len(p.bds[target]) >= maxLayerBackdrops {
				return fail("too many backdrop filters")
			}
			p.bds[target] = append(p.bds[target], i)
		}
		for len(idx) < len(p.layers) {
			idx = append(idx, &layerIndex{rows: make([][]geom.Rect, nrow)})
		}
		if (topBlend || nested) && target > 0 && !blendLayer {
			return fail("blend mode above fixed content")
		}
		if target > 0 {
			for _, r := range unit {
				a, b := rowRange(r)
				idx[target].add(r, a, b)
			}
		}
		for j := i; j <= end; j++ {
			lay[j] = uint8(target)
		}
		i = end + 1
	}
	return p.finish(lay, len(items))
}

// finish builds the plan's per-layer item masks and identity from the
// layer of each item (lay; items past it are in no layer).
func (p *layerPlan) finish(lay []uint8, nitems int) *layerPlan {
	nl := len(p.layers)
	p.in = make([][]bool, nl)
	p.lo, p.hi = make([]int, nl), make([]int, nl)
	for l := range p.in {
		p.in[l] = make([]bool, nitems)
		p.lo[l], p.hi[l] = len(lay), 0
	}
	for i, l := range lay {
		p.in[l][i] = true
		p.lo[l] = min(p.lo[l], i)
		p.hi[l] = max(p.hi[l], i+1)
	}
	var h maphash.Hash
	h.SetSeed(hasherSeed)
	var buf [8]byte
	s := 0
	for l := range p.layers {
		L := &p.layers[l]
		L.Index, L.Scroll = l, -1
		if !L.Viewport {
			L.Scroll = s
			s++
		}
		if p.lo[l] > p.hi[l] {
			p.lo[l], p.hi[l] = 0, 0
		}
		binary.LittleEndian.PutUint64(buf[:], uint64(L.backdrop)<<9|uint64(L.Blend)<<1|b2u(L.Viewport))
		h.Write(buf[:])
	}
	h.Write(lay)
	p.id = h.Sum64() | 1
	for l := range p.layers {
		p.layers[l].id = p.id
	}
	p.ok = true
	return p
}

func b2u(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

// ViewportImagesIn reports whether an item of the viewport layer(s) that
// may paint an image (replaced content: images, video, canvases, frames,
// SVG; CSS background, border or mask images) intersects document
// rectangle r at the current scroll offset: an embedder that keeps a
// capture of the viewport layer asks whether an animated image's new
// frame can have changed it (an animation of the scrolling content
// cannot). Conservative: true when the display list cannot be split.
func (t *Tree) ViewportImagesIn(r geom.Rect) bool {
	if t == nil || t.displayList() == nil {
		return true
	}
	k, ok := t.layerSplit()
	if !ok {
		return true
	}
	items, vp := t.dl.items, t.split.vp
	gen := t.nextGen()
	for i := range items {
		if vp != nil && !vp[i] || vp == nil && i < k {
			continue
		}
		it := &items[i]
		switch it.kind {
		case dReplaced:
		case dBox, dInlineBox, dPush:
			if !boxPaintsImage(it.box) {
				continue
			}
		default:
			continue
		}
		w := xformRect(it.sp.worldMatrix(gen), it.rect)
		if !finiteRect(w) {
			return true
		}
		if w.Min.X-1 < r.Max.X && r.Min.X < w.Max.X+1 && w.Min.Y-1 < r.Max.Y && r.Min.Y < w.Max.Y+1 {
			return true
		}
	}
	return false
}

// boxPaintsImage reports whether b's style has background, border or
// mask images (conservatively true without a style).
func boxPaintsImage(b *Box) bool {
	if b == nil || b.Style == nil {
		return b != nil
	}
	cs := b.Style
	for _, im := range cs.BackgroundImage {
		if im != nil {
			return true
		}
	}
	if cs.RareResetStyle == nil {
		return false
	}
	if cs.BorderImageSource != nil {
		return true
	}
	for _, im := range cs.MaskImage {
		if im != nil {
			return true
		}
	}
	return false
}
