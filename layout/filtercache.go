package layout

import (
	"image"

	"browser/css"
	"browser/internal/geom"
)

// Filtered layer cache.
//
// A `filter` effect group is painted into a layer, filtered (a Gaussian
// blur of a large layer is the expensive part) and composited. When the
// group's content did not change since an earlier paint with the same
// layer geometry, the filtered layer is copied from the cache into the new
// layer instead, and the group's items are skipped; compositing (opacity,
// blend mode, clip) runs as usual, so the pixels are identical.
//
// The key is a hash of every display item of the group (the band hash of
// bands.go: geometry, world transforms, clip chains, styles, glyphs) plus
// what else decides the layer's pixels: the canvas base transform (device
// scale, scroll), the layer's device clip bounds (the layer holds only the
// clipped content, and the blur fades at its edge), the dirty rect (items
// outside it are culled) and the selection. Groups whose paint reads state
// the item hash does not cover are not cached: replaced content (images,
// whose display buffers animate in place; frames; form controls; SVG),
// CSS url() images, masked groups, the canvas background and scrollbars.

var (
	// useFilterCache turns the cache off (tests compare both paths).
	useFilterCache = true
	// filterCacheMinPx: smaller layers are cheap to filter again.
	filterCacheMinPx = 64 << 10
	// filterCacheMaxItems bounds the items hashed per group and paint.
	filterCacheMaxItems = 20000
)

type filterKey struct {
	sig   uint64
	base  geom.Matrix
	clip  geom.Rect // device clip bounds of the layer
	dirty geom.Rect
	sel   selRange
	hl    *hlIndex // find highlights (find.go)
}

// filterKeyFor returns the cache key of effect group p.items[idx] (a dPush
// with filters, its ink bounds memoized by groupBounds), or false when it
// must not be cached.
func (p *painter) filterKeyFor(it *ditem, idx int) (filterKey, bool) {
	if !useFilterCache || len(it.filters) == 0 || it.mask || len(p.effects) >= 16 {
		return filterKey{}, false
	}
	g, ok := p.groups[idx]
	if !ok || !g.ok || g.end <= idx || g.end >= len(p.items) || g.end-idx > filterCacheMaxItems {
		return filterKey{}, false
	}
	cb := p.c.ClipBounds()
	if !finiteRect(cb) || cb.W()*cb.H() < float64(filterCacheMinPx) {
		return filterKey{}, false
	}
	t := p.t
	if t.styleHashes == nil {
		t.styleHashes = map[*css.ComputedStyle]uint64{}
	}
	var h, ih hasher
	h.reset()
	for k := idx; k <= g.end; k++ {
		x := &p.items[k]
		switch x.kind {
		case dHit:
			continue
		case dCanvas, dReplaced, dScrollbars:
			return filterKey{}, false
		case dPush:
			if x.mask {
				return filterKey{}, false
			}
		}
		if b := x.box; b != nil && (b.repl != nil || usesURLImage(b.Style)) {
			return filterKey{}, false
		}
		if bg := x.bgBox(); bg != nil && usesURLImage(bg.Style) {
			return filterKey{}, false
		}
		if x.fr != nil && x.fr.style != nil && usesURLImage(x.fr.style) {
			return filterKey{}, false
		}
		ih.reset()
		t.hashItem(&ih, x, p.gen)
		h.wu(ih.Sum64())
	}
	return filterKey{sig: h.Sum64(), base: p.base, clip: cb, dirty: p.dirty, sel: p.sel, hl: p.hl}, true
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

// filterCacheHit copies the cached filtered layer for k into the current
// (just pushed) layer. It reports false when there is none or the layer
// geometry differs.
func (p *painter) filterCacheHit(k filterKey) bool {
	img, _ := paintCacheOf(p.t.doc).get(k).(*image.RGBA)
	if img == nil {
		return false
	}
	tgt := p.c.Target()
	if tgt == nil || tgt.Rect != img.Rect {
		return false
	}
	copyInto(tgt, img)
	return true
}

// filterCacheStore keeps a copy of the current (filtered) layer under k.
func (p *painter) filterCacheStore(k filterKey) {
	tgt := p.c.Target()
	if tgt == nil || tgt.Rect.Empty() {
		return
	}
	n := 4 * tgt.Rect.Dx() * tgt.Rect.Dy()
	if n > paintCacheBudget/2 {
		return
	}
	img := image.NewRGBA(tgt.Rect)
	copyInto(img, tgt)
	paintCacheOf(p.t.doc).put(k, img, n)
}
