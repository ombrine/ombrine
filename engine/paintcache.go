package engine

import (
	"image"
	"strconv"

	"browser/dom"
	"browser/gfx"
	"browser/svg"
)

// Paint caches (docState.pcache).
//
// Repainting a scrolled page used to redo two expensive image steps for
// every newly exposed tile band: the box-filtered reduction of every
// downscaled photo (gfx.downsample) and the rasterization of every SVG
// image (<img src=x.svg>, CSS background SVGs). Both results are cached per
// document here:
//
//   - mips: reductions of still decoded bitmaps (gfx.MipCache), keyed by
//     source, pixel buffer, region and level. Only bitmaps handed to layout
//     by the image cache are accepted (registered by useImage): their pixels
//     never change in place (a discarded bitmap gets a new buffer, which is a
//     new key, and evictImage drops its reductions). Canvas bitmaps,
//     animation buffers and other sources are refused.
//   - scaled: resampled pixels of those bitmaps drawn at a device size and
//     position (gfx.ScaledCache): the bilinear/bicubic resampling of every
//     photo on every repaint. Same sources and invalidation as mips.
//   - svgs: rasters of SVG image documents by device size (DPR included),
//     valid while ds.loadGen is unchanged (bumped when an image or web font
//     finishes loading: a data: subresource of the SVG or a font it uses;
//     unlike resGen it does not change on every CSS animation frame);
//     animated SVG images are not cached.
//
// Every entry is charged to the document's image budget and is evictable:
// the cache keeps at most paintCacheMax bytes (least recently used entries
// go first), and makeImageRoom drops cached paint before it discards any
// decoded bitmap.

var (
	paintCacheMax     = pick64(96<<20, 24<<20) // bytes per document
	paintCacheEntries = 4096
)

type paintCache struct {
	srcs   map[*image.RGBA]*imgEntry // bitmaps whose reductions may be cached
	mips   map[gfx.MipKey]*paintCacheEnt
	scaled map[gfx.ScaledKey]*paintCacheEnt
	svgs   map[svgRasterKey]*paintCacheEnt
	bytes  int64
}

type svgRasterKey struct {
	doc  *dom.Document
	w, h int
}

type paintCacheEnt struct {
	mip     *gfx.Mip
	scaled  *gfx.Scaled
	img     *image.RGBA
	gen     uint64 // ds.loadGen of an SVG raster
	cost    int64
	lastUse uint64 // pageMem.tick
}

// noteMipSource records that e's bitmap is painted by layout (its reductions may
// be cached).
func (ds *docState) noteMipSource(e *imgEntry) {
	pc := &ds.pcache
	if e.rgba == nil || e.anim != nil || pc.srcs[e.rgba] == e {
		return
	}
	if pc.srcs == nil {
		pc.srcs = map[*image.RGBA]*imgEntry{}
	}
	if len(pc.srcs) >= 4*maxResourcesPerDoc {
		return
	}
	pc.srcs[e.rgba] = e
}

// mipCache returns ds's reduction cache for a paint canvas.
func (ds *docState) mipCache() gfx.MipCache { return docMipCache{ds} }

type docMipCache struct{ ds *docState }

// cacheableSource reports whether the paint derived from bitmap src with
// pixel buffer pix may be cached.
func (pc *paintCache) cacheableSource(ds *docState, src *image.RGBA, pix *uint8) bool {
	e := pc.srcs[src]
	return e != nil && !ds.unloaded && !e.evicted && e.anim == nil && e.rgba == src && e.rgba.Stride != 0 &&
		len(e.rgba.Pix) != 0 && &e.rgba.Pix[0] == pix
}

func (m docMipCache) LoadMip(k gfx.MipKey) (*gfx.Mip, bool) {
	ds := m.ds
	pc := &ds.pcache
	if !pc.cacheableSource(ds, k.Src, k.Pix) {
		return nil, false
	}
	if ent := pc.mips[k]; ent != nil {
		ent.lastUse = ds.p.mem.tick
		return ent.mip, true
	}
	return nil, true
}

func (m docMipCache) StoreMip(k gfx.MipKey, mip *gfx.Mip) {
	ds := m.ds
	pc := &ds.pcache
	if pc.mips == nil {
		pc.mips = map[gfx.MipKey]*paintCacheEnt{}
	}
	ent := &paintCacheEnt{mip: mip}
	if pc.add(ds, ent, mip.Bytes()) {
		pc.mips[k] = ent
	}
}

func (m docMipCache) LoadScaled(k gfx.ScaledKey) (*gfx.Scaled, bool) {
	ds := m.ds
	pc := &ds.pcache
	if !pc.cacheableSource(ds, k.Src, k.Pix) {
		return nil, false
	}
	if ent := pc.scaled[k]; ent != nil {
		ent.lastUse = ds.p.mem.tick
		return ent.scaled, true
	}
	return nil, true
}

func (m docMipCache) StoreScaled(k gfx.ScaledKey, s *gfx.Scaled) {
	ds := m.ds
	pc := &ds.pcache
	if pc.scaled == nil {
		pc.scaled = map[gfx.ScaledKey]*paintCacheEnt{}
	}
	ent := &paintCacheEnt{scaled: s}
	if pc.add(ds, ent, s.Bytes()) {
		pc.scaled[k] = ent
	}
}

// svgRaster returns the raster of SVG image document doc at w×h device
// pixels, from the cache when possible. The result must not be modified.
func (ds *docState) svgRaster(doc *dom.Document, w, h int) *image.RGBA {
	render := func() (img *image.RGBA) {
		ds.p.safely("svg image", func() { img = svg.RenderDocument(doc, w, h, restrictSVGImage(provider{ds})) })
		return img
	}
	if ds.unloaded || doc == nil || ds.svgImageClock(doc).animated {
		return render()
	}
	pc := &ds.pcache
	k := svgRasterKey{doc, w, h}
	if ent := pc.svgs[k]; ent != nil {
		if ent.gen == ds.loadGen {
			ent.lastUse = ds.p.mem.tick
			return ent.img
		}
		pc.drop(ds, ent)
		delete(pc.svgs, k)
	}
	img := render()
	if img == nil {
		return nil
	}
	if pc.svgs == nil {
		pc.svgs = map[svgRasterKey]*paintCacheEnt{}
	}
	ent := &paintCacheEnt{img: img, gen: ds.loadGen}
	if pc.add(ds, ent, int64(len(img.Pix))) {
		pc.svgs[k] = ent
	}
	return img
}

// add charges ent (cost bytes), making room in the cache first. It reports
// whether ent may be stored.
func (pc *paintCache) add(ds *docState, ent *paintCacheEnt, cost int64) bool {
	if cost <= 0 || cost > paintCacheMax/4 || ds.unloaded {
		return false
	}
	for pc.bytes+cost > paintCacheMax || len(pc.mips)+len(pc.scaled)+len(pc.svgs) >= paintCacheEntries {
		if !pc.evictLRU(ds, ^uint64(0)) {
			return false
		}
	}
	if !ds.reserveImageBytes(cost) {
		// the page is near its budget: make room from this cache only
		// (decoded bitmaps matter more than cached paint)
		for !ds.reserveImageBytes(cost) {
			if !pc.evictLRU(ds, ds.p.mem.tick) {
				return false
			}
		}
	}
	ent.cost, ent.lastUse = cost, ds.p.mem.tick
	pc.bytes += cost
	return true
}

// drop releases ent's bytes (the caller removes it from its map).
func (pc *paintCache) drop(ds *docState, ent *paintCacheEnt) {
	ds.releaseImageBytes(ent.cost)
	pc.bytes -= ent.cost
	ent.cost = 0
}

// evictLRU drops the least recently used entry last used before tick
// "before". It reports whether one was dropped.
func (pc *paintCache) evictLRU(ds *docState, before uint64) bool {
	var (
		best       *paintCacheEnt
		bestMip    gfx.MipKey
		bestScaled gfx.ScaledKey
		bestSVG    svgRasterKey
		kind       int // 0 mip, 1 scaled, 2 svg
	)
	for k, e := range pc.mips {
		if e.lastUse < before && (best == nil || e.lastUse < best.lastUse) {
			best, bestMip, kind = e, k, 0
		}
	}
	for k, e := range pc.scaled {
		if e.lastUse < before && (best == nil || e.lastUse < best.lastUse) {
			best, bestScaled, kind = e, k, 1
		}
	}
	for k, e := range pc.svgs {
		if e.lastUse < before && (best == nil || e.lastUse < best.lastUse) {
			best, bestSVG, kind = e, k, 2
		}
	}
	if best == nil {
		return false
	}
	pc.drop(ds, best)
	switch kind {
	case 0:
		delete(pc.mips, bestMip)
	case 1:
		delete(pc.scaled, bestScaled)
	default:
		delete(pc.svgs, bestSVG)
	}
	return true
}

// dropSource drops the reductions and resampled copies of bitmap src (its
// pixels were discarded).
func (pc *paintCache) dropSource(ds *docState, src *image.RGBA) {
	for k, e := range pc.mips {
		if k.Src == src {
			pc.drop(ds, e)
			delete(pc.mips, k)
		}
	}
	for k, e := range pc.scaled {
		if k.Src == src {
			pc.drop(ds, e)
			delete(pc.scaled, k)
		}
	}
}

// trimPaintCaches drops cached paint of the documents of p, least recently
// used first, until need bytes fit the page budget (even entries used in
// the current paint pass: a decoded bitmap matters more). It reports
// whether anything was dropped.
func (p *Page) trimPaintCaches(need int64) bool {
	freed := false
	for _, d := range p.allDocs() {
		for p.mem.imgBytes.Load()+need > pageImageBudget.Load() || procImageBytes.Load()+need > procImageBudget.Load() {
			if !d.pcache.evictLRU(d, ^uint64(0)) {
				break
			}
			freed = true
		}
	}
	return freed
}

// paintCacheStats reports a document's cache entries and bytes (tests).
func (ds *docState) paintCacheStats() string {
	pc := &ds.pcache
	return "mips=" + strconv.Itoa(len(pc.mips)) + " scaled=" + strconv.Itoa(len(pc.scaled)) + " svgs=" + strconv.Itoa(len(pc.svgs)) + " bytes=" + strconv.FormatInt(pc.bytes, 10)
}
