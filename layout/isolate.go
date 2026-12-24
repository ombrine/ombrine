package layout

import (
	"image"
	"math"

	"browser/css"
	"browser/gfx"
	"browser/gfx/filter"
	"browser/internal/geom"
)

// Isolated filter groups.
//
// A blur or drop-shadow filter spreads every pixel of its group over its
// neighbours, so filtering the part of the group that a band or the
// viewport shows gives different pixels near the edge of that region
// than filtering the whole group. Such groups used to turn the tile
// cache (and with it compositor scrolling) off for the whole page.
//
// As Chromium composites a filtered element as its own layer, a group
// with a spreading filter is painted isolated: its content is
// rasterized into an offscreen image covering the group's whole extent
// (its ink grown by the filter's reach, bounded by its own clip chain
// only, never by the canvas clip or the dirty rectangle), filtered
// there, and that image is composited (opacity, blend mode, mask, clip)
// like the group's layer. The result at a device pixel no longer
// depends on which band or frame is being painted, so bands may hold the
// group and the compositor may scroll it. A band whose paint touches the
// group copies its part of the filtered image; the image is cached
// (translation-invariant: the bands of one paint differ by whole device
// pixels) when the group paints nothing read from outside the tree.
//
// The decision is made once per display list (Tree.isolated, memoized
// with the layer split) from document-space quantities, so the split,
// the band hashes and every paint agree on it. Groups too large to
// isolate (isoMaxArea), unbounded ones (canvas backgrounds, video
// posters) and groups holding a backdrop-filter still disable the split.
//
// Band hashing treats an isolated group as one item covering its extent
// (a change anywhere in it repaints all of it), and hoisting fixed
// content above the scrolling layer accounts for the filters' reach.

const (
	// isoMaxArea bounds the document area (CSS px²) of an isolated group
	isoMaxArea = 1.5e6
	// isoMaxDevPx bounds its offscreen image (device px): past it (a
	// zoomed page) the group is painted as before, clipped by the canvas
	isoMaxDevPx = 16 << 20
	// isoMaxItems bounds the items of an isolated group
	isoMaxItems = 1 << 16
)

// isolatePaint paints isolated groups isolated (tests turn it off to
// check that band painting then differs).
var isolatePaint = true

// isoInfo is the isolation decision for an effect group.
type isoInfo struct {
	iso bool
	end int // index of the matching dPop (t.dl.items)
}

// spreads reports whether effect group item it has a filter that moves
// ink across pixels (blur, drop-shadow).
func spreads(it *ditem) bool {
	if it.kind != dPush {
		return false
	}
	for _, f := range it.filters {
		switch f.Kind {
		case css.FilterBlur:
			if f.Amount > 0 {
				return true
			}
		case css.FilterDropShadow:
			return true
		}
	}
	return false
}

// isolated returns the isolation decision for the effect group at index
// i of the display list (memoized per display list generation).
func (t *Tree) isolated(i int, gen int) isoInfo {
	if t == nil || t.displayList() == nil {
		return isoInfo{}
	}
	if t.split.gen != t.dl.gen || t.split.gen == 0 {
		t.layerSplit() // (resets the memo for this generation)
	}
	if v, ok := t.split.iso[i]; ok {
		return v
	}
	var v isoInfo
	items := t.dl.items
	if i >= 0 && i < len(items) && spreads(&items[i]) && !itemBackdrop(&items[i]) {
		ext, end, ok := isoExtent(items, i, gen, map[*clipNode]clipBound{})
		v = isoInfo{iso: ok && ext.W()*ext.H() <= isoMaxArea, end: end}
	}
	if t.split.iso == nil {
		t.split.iso = map[int]isoInfo{}
	}
	if len(t.split.iso) < 1<<14 {
		t.split.iso[i] = v
	}
	return v
}

// isoExtent returns the document rectangle effect group items[i] may
// paint when isolated: the clipped ink of its items, grown by the reach
// of the filters of the groups holding them, bounded by each group's
// clip chain. ok is false when it is unknown (canvas backgrounds,
// unbounded items, a backdrop-filter, unbalanced or very long groups).
func isoExtent(items []ditem, i int, gen int, memo map[*clipNode]clipBound) (ext geom.Rect, end int, ok bool) {
	type frame struct {
		idx int
		r   geom.Rect
		has bool
	}
	add := func(f *frame, r geom.Rect) {
		if !f.has {
			f.r, f.has = r, true
		} else {
			f.r = f.r.Union(r)
		}
	}
	stack := []frame{{idx: i}}
	var parts [4]geom.Rect
	for j := i + 1; j < len(items) && j-i <= isoMaxItems; j++ {
		it := &items[j]
		switch it.kind {
		case dHit:
			continue
		case dCanvas:
			return geom.Rect{}, 0, false
		case dPush:
			if itemBackdrop(it) {
				return geom.Rect{}, 0, false
			}
			stack = append(stack, frame{idx: j})
			continue
		case dPop:
			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if f.has {
				g := &items[f.idx]
				r, ok := growDoc(g, f.r, gen)
				if !ok {
					return geom.Rect{}, 0, false
				}
				if cb, ok := clipDocBounds(g.clip, gen, memo); ok {
					r = r.Intersect(cb)
				}
				f.r = r
				f.has = !r.Empty()
			}
			if len(stack) == 0 {
				if !f.has {
					return geom.Rect{}, j, true
				}
				return f.r, j, true
			}
			if f.has {
				add(&stack[len(stack)-1], f.r)
			}
			continue
		}
		if !itemMayPaint(it, &parts) {
			continue
		}
		d := docInk(it, it.sp.worldMatrix(gen))
		if d == everything {
			return geom.Rect{}, 0, false
		}
		if cb, ok := clipDocBounds(it.clip, gen, memo); ok {
			if d = d.Intersect(cb); d.Empty() {
				continue
			}
		}
		add(&stack[len(stack)-1], d)
	}
	return geom.Rect{}, 0, false
}

// growDoc grows document rectangle r by how far the filters of group g
// spread ink (as growFilters in device space; the reach of a blur is
// about three standard deviations).
func growDoc(g *ditem, r geom.Rect, gen int) (geom.Rect, bool) {
	if len(g.filters) == 0 {
		return r, true
	}
	m := g.sp.worldMatrix(gen)
	scale := math.Sqrt(math.Abs(m.A*m.D - m.B*m.C))
	if !(scale > 0) {
		scale = 1
	}
	for _, f := range g.filters {
		d := 0.0
		switch f.Kind {
		case css.FilterBlur:
			if f.Amount > 0 {
				d = 3*f.Amount*scale + 4
			}
		case css.FilterDropShadow:
			s := f.Shadow
			dx, dy := m.A*s.OffsetX+m.C*s.OffsetY, m.B*s.OffsetX+m.D*s.OffsetY
			d = math.Abs(dx) + math.Abs(dy) + 1.5*math.Abs(s.Blur)*scale + 4
		}
		if !(d < 1e5) {
			return r, false
		}
		r = geom.Rect{Min: geom.Pt(r.Min.X-d, r.Min.Y-d), Max: geom.Pt(r.Max.X+d, r.Max.Y+d)}
	}
	return r, finiteRect(r)
}

// filterReach returns, for each display item, how far (CSS px) the
// filters of the effect groups holding it spread its ink (nil when no
// group spreads ink), for overlap tests (hoistable).
func filterReach(items []ditem, gen int) []float64 {
	any := false
	for i := range items {
		if spreads(&items[i]) {
			any = true
			break
		}
	}
	if !any {
		return nil
	}
	reach := make([]float64, len(items))
	stack := []float64{0}
	for i := range items {
		it := &items[i]
		cur := stack[len(stack)-1]
		switch it.kind {
		case dPush:
			reach[i] = cur
			if len(stack) < 4096 {
				r := geom.Rect{}
				g, ok := growDoc(it, r, gen)
				d := 1e5
				if ok {
					d = -g.Min.X
				}
				stack = append(stack, cur+d)
			}
		case dPop:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			reach[i] = stack[len(stack)-1]
		default:
			reach[i] = cur
		}
	}
	return reach
}

// IsolatedRects returns the document extents of the isolated filter
// groups of the scrolling layer (see "Isolated filter groups"): a
// change to anything inside one (a canvas bitmap, an animated image, a
// selection) changes the filtered pixels of its whole extent, so an
// embedder invalidating a rectangle that meets one invalidates the
// extent too. Nil when the display list cannot be split.
func (t *Tree) IsolatedRects() []geom.Rect {
	k, ok := t.layerSplit()
	if !ok {
		return nil
	}
	gen := t.nextGen()
	items := t.dl.items[:k]
	vp := t.split.vp
	memo := t.clipMemoMap()
	var out []geom.Rect
	for i := 0; i < len(items); i++ {
		if vp != nil && vp[i] {
			continue
		}
		if !spreads(&items[i]) {
			continue
		}
		info := t.isolated(i, gen)
		if !info.iso {
			continue
		}
		if ext, _, ok := isoExtent(items, i, gen, memo); ok && !ext.Empty() {
			out = append(out, ext)
			if len(out) >= 256 {
				return append(out[:0], everything) // (too many: everything)
			}
		}
		if info.end > i {
			i = info.end
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// painting

// isoDevRect returns the device rectangle of the offscreen image of
// isolated group p.items[idx] and the group's document extent.
func (p *painter) isoDevRect(idx int) (dev image.Rectangle, ext geom.Rect, ok bool) {
	ext, _, ok = isoExtent(p.t.dl.items, p.lo+idx, p.gen, map[*clipNode]clipBound{})
	if !ok || ext.Empty() {
		return image.Rectangle{}, ext, false
	}
	d := p.base.TransformRect(ext)
	if !finiteRect(d) || !(d.W() < 1e6) || !(d.H() < 1e6) {
		return image.Rectangle{}, ext, false
	}
	dev = image.Rect(int(math.Floor(d.Min.X))-1, int(math.Floor(d.Min.Y))-1, int(math.Ceil(d.Max.X))+1, int(math.Ceil(d.Max.Y))+1)
	if dev.Empty() || dev.Dx()*dev.Dy() > isoMaxDevPx {
		return image.Rectangle{}, ext, false
	}
	return dev, ext, true
}

// isoKey is the paint cache key of an isolated group's filtered image:
// the group's content (the item hashes), the linear part and the
// fractional translation of the base transform, and the image rectangle
// relative to the whole-pixel translation (the bands of a paint and the
// frames at whole device offsets share entries).
type isoKey struct {
	sig      uint64
	lin      [4]float64
	fx, fy   float64
	rel      image.Rectangle
	sel      selRange
	hl       *hlIndex
	filtered bool
	// img is the one still <img> bitmap the group paints (stillImage),
	// with its pixel buffer: part of the key, and kept alive by it
	img *image.RGBA
	pix *uint8
}

// isoKeyFor returns the cache key of isolated group p.items[idx]
// (ending at end) painted into dev, or false when it must not be cached
// (what filterKeyFor excludes: content read outside the tree).
func (p *painter) isoKeyFor(it *ditem, idx, end int, dev image.Rectangle) (isoKey, image.Point, bool) {
	if !useFilterCache || dev.Dx()*dev.Dy() < filterCacheMinPx || end-idx > filterCacheMaxItems {
		return isoKey{}, image.Point{}, false
	}
	t := p.t
	if t.styleHashes == nil {
		t.styleHashes = map[*css.ComputedStyle]uint64{}
	}
	var h, ih hasher
	h.reset()
	var still *image.RGBA
	for k := idx; k <= end && k < len(p.items); k++ {
		x := &p.items[k]
		var img *image.RGBA
		if b := x.box; b != nil && b.repl != nil {
			if img = p.stillImage(b); img == nil || still != nil && img != still {
				return isoKey{}, image.Point{}, false
			}
		}
		switch x.kind {
		case dHit:
			continue
		case dCanvas, dScrollbars:
			return isoKey{}, image.Point{}, false
		case dReplaced:
			if img == nil {
				return isoKey{}, image.Point{}, false
			}
		case dPush:
			if x.mask {
				return isoKey{}, image.Point{}, false
			}
		}
		if img != nil {
			still = img // (a blurred <img> thumbnail: YouTube's player background)
		}
		if b := x.box; b != nil && usesURLImage(b.Style) {
			return isoKey{}, image.Point{}, false
		}
		if bg := x.bgBox(); bg != nil && usesURLImage(bg.Style) {
			return isoKey{}, image.Point{}, false
		}
		if x.fr != nil && x.fr.style != nil && usesURLImage(x.fr.style) {
			return isoKey{}, image.Point{}, false
		}
		ih.reset()
		t.hashItem(&ih, x, p.gen)
		h.wu(ih.Sum64())
	}
	b := p.base
	ex, ey := math.Floor(b.E), math.Floor(b.F)
	if !(math.Abs(ex) < 1<<30) || !(math.Abs(ey) < 1<<30) {
		return isoKey{}, image.Point{}, false
	}
	off := image.Pt(int(ex), int(ey))
	k := isoKey{sig: h.Sum64(), lin: [4]float64{b.A, b.B, b.C, b.D}, fx: b.E - ex, fy: b.F - ey,
		rel: dev.Sub(off), sel: p.sel, hl: p.hl, filtered: true}
	if still != nil {
		k.img, k.pix = still, &still.Pix[0]
	}
	return k, off, true
}

// stillImage returns the bitmap of <img> box b when it is a still image
// whose pixels the embedder never changes in place (its paint cache
// accepts derived reductions of it: not an animation's display buffer,
// not evicted), else nil.
func (p *painter) stillImage(b *Box) *image.RGBA {
	r := b.repl
	if r == nil || r.kind != replImage || r.svgDoc != nil {
		return nil
	}
	img, ok := r.img.(*image.RGBA)
	mc := p.c.MipCache()
	if !ok || mc == nil || len(img.Pix) == 0 || img.Rect.Empty() {
		return nil
	}
	px := image.Rect(img.Rect.Min.X, img.Rect.Min.Y, img.Rect.Min.X+1, img.Rect.Min.Y+1)
	if _, cacheable := mc.LoadMip(gfx.MipKey{Src: img, Pix: &img.Pix[0], Rect: px, Level: 1}); !cacheable {
		return nil
	}
	return img
}

// isoImage paints isolated group p.items[idx] (its items up to end,
// culled by its document extent ext) into an offscreen image covering
// device rectangle dev and applies the group's filters (nil: the group
// cannot be painted isolated here).
func (p *painter) isoImage(it *ditem, idx, end int, dev image.Rectangle, ext geom.Rect) *image.RGBA {
	key, off, cacheable := p.isoKeyFor(it, idx, end, dev)
	if cacheable {
		if img, _ := paintCacheOf(p.t.doc).get(key).(*image.RGBA); img != nil && img.Rect == key.rel {
			return &image.RGBA{Pix: img.Pix, Stride: img.Stride, Rect: img.Rect.Add(off)}
		}
	}
	if img := p.isoMemo[idx]; img != nil && img.Rect == dev {
		return img // painted by an earlier pass of this paint (occlude.go)
	}
	img := image.NewRGBA(dev)
	c := gfx.NewCanvas(img)
	c.SetMipCache(p.c.MipCache())
	sub := &painter{t: p.t, c: c, base: p.base, gen: p.gen, dirty: ext, items: p.items, groups: p.groups,
		sel: p.sel, selCache: p.selCache, hl: p.hl, lo: p.lo}
	// the group itself is pushed: its clip chain bounds the image, and
	// the items inside apply the clips below it (clipFloor)
	sub.effects = []effect{{it: it, pushed: true}}
	for k := idx + 1; k < end && k < len(p.items); k++ {
		x := &p.items[k]
		switch x.kind {
		case dPush:
			sub.push(x, k)
		case dPop:
			sub.pop()
		case dHit:
		default:
			if sub.skipping > 0 || !sub.visibleItem(x) {
				continue
			}
			sub.apply(x.sp, x.clip)
			sub.draw(x)
		}
	}
	sub.unapply()
	for len(sub.effects) > 1 {
		sub.pop()
	}
	if cur := runFilters(img, img.Rect, it.filters, p.world(it.sp), filter.EdgeNone); cur != nil && cur != img {
		copyInto(img, cur)
	}
	if cacheable {
		if n := 4 * dev.Dx() * dev.Dy(); n <= paintCacheBudget/2 {
			stored := &image.RGBA{Pix: img.Pix, Stride: img.Stride, Rect: key.rel}
			paintCacheOf(p.t.doc).put(key, stored, n)
		}
	}
	if p.isoMemo != nil {
		p.isoMemo[idx] = img
	}
	return img
}
