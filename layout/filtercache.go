package layout

import (
	"image"
	"math"

	"browser/css"
	"browser/gfx"
	"browser/internal/geom"
)

// Filtered layer cache.
//
// A `filter` effect group is painted into a layer, filtered (Gaussian
// blur, drop-shadow, color matrix) and composited. When the group's
// content did not change since an earlier paint with the same scale and
// sub-pixel alignment, the filtered layer is drawn directly from the
// cache and the group's items are skipped; compositing (opacity, blend
// mode, mask, clip) runs as usual, so the pixels are identical.
//
// Keys are translation-invariant (keyed by linear transform, fractional
// translation and device rect relative to the integer translation), so
// scrolling by whole pixels and partial-damage repaints reuse cached
// layers. Still <img> bitmaps (up to maxStillImgs), static inline <svg>
// subtrees (via svgSig), and still CSS background-image url() bitmaps
// are included in the key; dynamic or viewport-anchored content
// (canvases, video, animated images, SVG <img>, masks, nested
// backdrop-filters, scrollbars, background-attachment: fixed) is not
// cached.

const maxStillImgs = 4

type stillImgRef struct {
	img *image.RGBA
	pix *uint8
}

var (
	// useFilterCache turns the cache off (tests compare both paths).
	useFilterCache = true
	// filterCacheMinPx: smaller color-only layers are cheap to filter again.
	filterCacheMinPx = 8 << 10
	// filterCacheSpreadMinPx: smaller blur/drop-shadow layers are still worth caching.
	filterCacheSpreadMinPx = 1 << 10
	// filterCacheMaxItems bounds the items hashed per group and paint.
	filterCacheMaxItems = 20000
)

type filterKey struct {
	sig  uint64
	base geom.Matrix     // linear part + fractional translation in [0, 1)
	rel  image.Rectangle // layer device rect relative to integer translation
	full bool            // true: covers the whole unclipped group ink
	sel  selRange
	hl   *hlIndex // find highlights (find.go)
	imgs [maxStillImgs]stillImgRef
}

// stillRGBA returns img as a *image.RGBA if its pixel buffer is tracked by
// the canvas' MipCache as a still, non-animated image whose pixels never
// mutate in place.
func (p *painter) stillRGBA(im image.Image) *image.RGBA {
	img, ok := im.(*image.RGBA)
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

func addStillRef(refs *[maxStillImgs]stillImgRef, n *int, img *image.RGBA) bool {
	ref := stillImgRef{img: img, pix: &img.Pix[0]}
	for i := 0; i < *n; i++ {
		if refs[i] == ref {
			return true
		}
	}
	if *n >= maxStillImgs {
		return false
	}
	refs[*n] = ref
	*n++
	return true
}

// collectStyleImages validates fetched CSS images on cs and records still
// RGBA background images in refs. Returns false if any fetched image is
// dynamic, loading, SVG, or exceeds maxStillImgs.
func (p *painter) collectStyleImages(b *Box, cs *css.ComputedStyle, h *hasher, refs *[maxStillImgs]stillImgRef, n *int) bool {
	if cs == nil {
		return true
	}
	for _, im := range cs.MaskImage {
		if fetchedImage(im) {
			return false
		}
	}
	if fetchedImage(cs.BorderImageSource) || fetchedImage(cs.ListStyleImage) {
		return false
	}
	for _, im := range cs.BackgroundImage {
		if !fetchedImage(im) {
			continue
		}
		if b == nil {
			return false
		}
		img, g, _, _, ok := p.resolveImage(b, im)
		if !ok || g != nil || img == nil {
			return false
		}
		rgba := p.stillRGBA(img)
		if rgba == nil || !addStillRef(refs, n, rgba) {
			return false
		}
		h.wu(identity(rgba))
	}
	return true
}

// collectFilterDeps hashes display items [idx, end] of an effect group
// into h and collects any still raster images referenced by them.
// Returns false if any item reads volatile state outside the key.
func (p *painter) collectFilterDeps(idx, end int, h *hasher) (refs [maxStillImgs]stillImgRef, ok bool) {
	t := p.t
	if t.styleHashes == nil {
		t.styleHashes = map[*css.ComputedStyle]uint64{}
	}
	var ih hasher
	nRefs := 0
	for k := idx; k <= end && k < len(p.items); k++ {
		x := &p.items[k]
		switch x.kind {
		case dHit:
			continue
		case dCanvas, dScrollbars:
			return refs, false
		case dPush:
			if x.mask || (k > idx && itemBackdrop(x)) {
				return refs, false
			}
		case dReplaced:
			b := x.box
			if b == nil || b.repl == nil {
				return refs, false
			}
			switch b.repl.kind {
			case replImage:
				if b.repl.img != nil {
					rgba := p.stillRGBA(b.repl.img)
					if rgba == nil || !addStillRef(&refs, &nRefs, rgba) {
						return refs, false
					}
				} else if b.repl.svgDoc != nil {
					return refs, false
				}
			case replSVG:
				sig := t.svgSig(x, p.gen)
				if sig == 0 {
					return refs, false
				}
				h.wu(sig)
			default:
				return refs, false
			}
		default:
			if b := x.box; b != nil && b.repl != nil {
				// Non-dReplaced item on a replaced box (e.g. dBox border/bg):
				// safe unless it's a volatile control/media box with custom chrome.
				if b.repl.kind != replImage && b.repl.kind != replSVG {
					return refs, false
				}
			}
		}
		if b := x.box; b != nil {
			if styleHasFixedBackground(b.Style) || !p.collectStyleImages(b, b.Style, h, &refs, &nRefs) {
				return refs, false
			}
		}
		if bg := x.bgBox(); bg != nil {
			if styleHasFixedBackground(bg.Style) || !p.collectStyleImages(bg, bg.Style, h, &refs, &nRefs) {
				return refs, false
			}
		}
		if x.fr != nil && x.fr.style != nil {
			if styleHasFixedBackground(x.fr.style) || usesURLImage(x.fr.style) {
				return refs, false
			}
		}
		ih.reset()
		t.hashItem(&ih, x, p.gen)
		h.wu(ih.Sum64())
	}
	return refs, true
}

func (p *painter) dirtyCoversDev(dev geom.Rect) bool {
	if !finiteRect(dev) {
		return false
	}
	if dev.Empty() {
		return true
	}
	inv, ok := p.base.Invert()
	if !ok {
		return false
	}
	doc := inv.TransformRect(dev)
	if !finiteRect(doc) {
		return false
	}
	return doc.Min.X >= p.dirty.Min.X && doc.Max.X <= p.dirty.Max.X &&
		doc.Min.Y >= p.dirty.Min.Y && doc.Max.Y <= p.dirty.Max.Y
}

// filterPlan describes cache lookup and storage keys for a non-isolated
// filtered effect group.
type filterPlan struct {
	fullKey, clipKey filterKey
	off              image.Point
	lookupFull       bool
	storeFull        bool
	useClip          bool
}

// filterPlanFor builds translation-invariant cache keys for effect group
// p.items[idx] with device ink bounds ink, pre-shrink clip bounds preClip,
// and shrunk layer clip bounds layerR.
func (p *painter) filterPlanFor(it *ditem, idx int, ink, preClip, layerR geom.Rect) (filterPlan, bool) {
	if !useFilterCache || len(it.filters) == 0 || it.mask || len(p.effects) >= 16 || p.relStop != nil || p.clipStop != nil || p.excluding {
		return filterPlan{}, false
	}
	g, ok := p.groups[idx]
	if !ok || !g.ok || g.end <= idx || g.end >= len(p.items) || g.end-idx > filterCacheMaxItems {
		return filterPlan{}, false
	}
	if !finiteRect(ink) || !finiteRect(preClip) || !finiteRect(layerR) || layerR.Empty() {
		return filterPlan{}, false
	}
	const maxCoord = 1 << 24
	inRange := func(r geom.Rect) bool {
		return math.Abs(r.Min.X) < maxCoord && math.Abs(r.Min.Y) < maxCoord &&
			math.Abs(r.Max.X) < maxCoord && math.Abs(r.Max.Y) < maxCoord
	}
	if !inRange(ink) || !inRange(preClip) || !inRange(layerR) {
		return filterPlan{}, false
	}
	minPx := int64(filterCacheMinPx)
	sp := spreads(it)
	if sp {
		minPx = int64(filterCacheSpreadMinPx)
	}
	inkRect := image.Rect(int(math.Floor(ink.Min.X))-1, int(math.Floor(ink.Min.Y))-1,
		int(math.Ceil(ink.Max.X))+1, int(math.Ceil(ink.Max.Y))+1)
	layerRect := image.Rect(int(math.Floor(layerR.Min.X)), int(math.Floor(layerR.Min.Y)),
		int(math.Ceil(layerR.Max.X)), int(math.Ceil(layerR.Max.Y)))
	if layerRect.Empty() {
		return filterPlan{}, false
	}
	inkArea := int64(inkRect.Dx()) * int64(inkRect.Dy())
	layerArea := int64(layerRect.Dx()) * int64(layerRect.Dy())
	if layerArea < minPx && inkArea < minPx {
		return filterPlan{}, false
	}
	b := p.base
	ex, ey := math.Floor(b.E), math.Floor(b.F)
	if !(math.Abs(ex) < 1<<30) || !(math.Abs(ey) < 1<<30) {
		return filterPlan{}, false
	}
	var h hasher
	h.reset()
	refs, ok := p.collectFilterDeps(idx, g.end, &h)
	if !ok {
		return filterPlan{}, false
	}
	off := image.Pt(int(ex), int(ey))
	baseNorm := geom.Matrix{A: b.A, B: b.B, C: b.C, D: b.D, E: b.E - ex, F: b.F - ey}
	preClipI := image.Rect(int(math.Floor(preClip.Min.X)), int(math.Floor(preClip.Min.Y)),
		int(math.Ceil(preClip.Max.X)), int(math.Ceil(preClip.Max.Y)))
	inPreClip := !inkRect.Empty() && inkRect.In(preClipI)

	fp := filterPlan{off: off}
	if inkArea >= minPx {
		fp.fullKey = filterKey{sig: h.Sum64(), base: baseNorm, rel: inkRect.Sub(off), full: true, sel: p.sel, hl: p.hl, imgs: refs}
		// Non-spreading filters produce exact sub-regions from a full cached layer;
		// spreading filters only match if the full layer is unclipped.
		fp.lookupFull = !sp || inPreClip
		fp.storeFull = inPreClip && layerRect == inkRect && p.dirtyCoversDev(ink)
	}
	if !fp.storeFull && layerArea >= minPx && p.dirtyCoversDev(layerR) {
		fp.clipKey = filterKey{sig: h.Sum64(), base: baseNorm, rel: layerRect.Sub(off), full: false, sel: p.sel, hl: p.hl, imgs: refs}
		fp.useClip = true
	}
	return fp, fp.lookupFull || fp.useClip
}

// styleHasFixedBackground reports whether cs paints any
// background-attachment: fixed layer (which depends on viewport scroll
// offset and size, outside the translation-invariant filter cache key).
func styleHasFixedBackground(cs *css.ComputedStyle) bool {
	if cs == nil {
		return false
	}
	for _, a := range cs.BackgroundAttachment {
		if a == css.BackgroundAttachmentFixed {
			return true
		}
	}
	return false
}

// usesURLImage reports whether painting with style cs may draw a
// fetched image (url(), image-set()).
func usesURLImage(cs *css.ComputedStyle) bool {
	if cs == nil {
		return false
	}
	for _, im := range cs.BackgroundImage {
		if fetchedImage(im) {
			return true
		}
	}
	for _, im := range cs.MaskImage {
		if fetchedImage(im) {
			return true
		}
	}
	return fetchedImage(cs.BorderImageSource) || fetchedImage(cs.ListStyleImage)
}

func fetchedImage(im css.Image) bool {
	switch im.(type) {
	case nil, *css.LinearGradient, *css.RadialGradient, *css.ConicGradient:
		return false
	}
	return true // url(), image-set(), and anything unknown
}

// filterCacheLookup returns the cached filtered image shifted to the
// current integer device offset, or nil on a miss.
func (p *painter) filterCacheLookup(fp filterPlan) *image.RGBA {
	pc := paintCacheOf(p.t.doc)
	if fp.lookupFull {
		if img, _ := pc.get(fp.fullKey).(*image.RGBA); img != nil && img.Rect == fp.fullKey.rel {
			return &image.RGBA{Pix: img.Pix, Stride: img.Stride, Rect: img.Rect.Add(fp.off)}
		}
	}
	if fp.useClip {
		if img, _ := pc.get(fp.clipKey).(*image.RGBA); img != nil && img.Rect == fp.clipKey.rel {
			return &image.RGBA{Pix: img.Pix, Stride: img.Stride, Rect: img.Rect.Add(fp.off)}
		}
	}
	return nil
}

// filterCacheStore keeps a copy of the current (filtered) layer under k,
// stored relative to integer device offset off.
func (p *painter) filterCacheStore(k filterKey, off image.Point) {
	tgt := p.c.Target()
	if tgt == nil || tgt.Rect.Empty() {
		return
	}
	rel := tgt.Rect.Sub(off)
	if rel != k.rel {
		return
	}
	n := 4 * tgt.Rect.Dx() * tgt.Rect.Dy()
	if n > docPaintCacheBudget()/2 {
		return
	}
	img := image.NewRGBA(rel)
	// Copy pixels from tgt (at tgt.Rect) into img (at rel).
	w := rel.Dx() * 4
	for y := 0; y < rel.Dy(); y++ {
		copy(img.Pix[y*img.Stride:y*img.Stride+w], tgt.Pix[y*tgt.Stride:y*tgt.Stride+w])
	}
	paintCacheOf(p.t.doc).put(k, img, n)
}
