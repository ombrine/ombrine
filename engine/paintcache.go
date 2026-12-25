package engine

import (
	"image"
	"strconv"
	"weak"

	"browser/dom"
	"browser/gfx"
	"browser/layout"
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
// decoded bitmap. An entry is never evicted for another entry of the same
// paint pass (that would only make the pass compute both, and on the next
// pass again): what does not fit is not cached, and the canvas is told so
// before it computes anything (Load* answer cacheable=false), so it
// reduces or resamples only the part it paints, as without a cache, in
// every raster stripe.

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
	// curBytes is the cost of the entries used in paint pass curTick
	// (pageMem.tick): they are not evicted to store another entry
	curTick  uint64
	curBytes int64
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
	if e.evicted && ds.printMedia != nil {
		// laid out for print (printjob.go): the job paints its pages
		// later and outside prepareImages, so a discarded bitmap is
		// decoded now
		ds.redecode(e, false, true)
	}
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
		pc.touch(ds, ent)
		return ent.mip, true
	}
	return nil, pc.canStore(ds, k.Bytes())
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
		pc.touch(ds, ent)
		return ent.scaled, true
	}
	return nil, pc.canStore(ds, k.Bytes())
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
//
// The size comes from CSS (layout caps it with gfx.FitRaster); anything
// beyond gfx.MaxRasterSide per side or gfx.MaxRasterPixels in area is
// scaled down here too. The raster is admitted through the page and
// process image budgets before it is allocated: when it does not fit even
// after dropping cached paint, it is rendered at a quarter of the area,
// down to svgRasterMinPixels, and not cached; nil when even that does not
// fit. A smaller raster is drawn scaled into the same destination.
func (ds *docState) svgRaster(doc *dom.Document, w, h int) *image.RGBA {
	if !gfx.RasterFits(w, h, gfx.MaxRasterSide, gfx.MaxRasterPixels) {
		var ok bool
		if w, h, ok = gfx.FitRaster(float64(w), float64(h), gfx.MaxRasterSide, gfx.MaxRasterPixels); !ok {
			return nil
		}
	}
	render := func() *image.RGBA { return ds.renderSVGRaster(doc, w, h) }
	if ds.unloaded || doc == nil || ds.svgImageClock(doc).animated {
		return render()
	}
	pc := &ds.pcache
	k := svgRasterKey{doc, w, h}
	if ent := pc.svgs[k]; ent != nil {
		if ent.gen == ds.loadGen {
			pc.touch(ds, ent)
			return ent.img
		}
		pc.drop(ds, ent)
		delete(pc.svgs, k)
	}
	img := render()
	if img == nil || img.Rect.Dx() != w || img.Rect.Dy() != h {
		return img // a reduced raster (budget) is not cached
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

// svgRasterMinPixels is the area below which an SVG raster that does not
// fit the image budget is not reduced further (skipped).
const svgRasterMinPixels = 256 * 256

// renderSVGRaster renders doc at w×h (within gfx.RasterFits) once its
// bytes are reserved in the image budgets, reducing the size while they do
// not fit. The bytes are held only while rendering: a cached raster is
// then charged by pc.add, an uncached one lives only for this paint.
func (ds *docState) renderSVGRaster(doc *dom.Document, w, h int) (img *image.RGBA) {
	for {
		need, ok := gfx.RasterBytes(w, h) // at most 64 MiB
		if !ok {
			return nil
		}
		// cached paint goes first (never the bitmaps of this paint pass)
		if ds.reserveImageBytes(need) || ds.p.trimPaintCaches(need) && ds.reserveImageBytes(need) {
			defer ds.releaseImageBytes(need)
			break
		}
		if w*h <= svgRasterMinPixels { // w*h <= MaxRasterPixels: no overflow
			return nil
		}
		if w, h, ok = gfx.FitRaster(float64(w)/2, float64(h)/2, gfx.MaxRasterSide, gfx.MaxRasterPixels); !ok {
			return nil
		}
	}
	ds.p.safely("svg image", func() { img = svg.RenderDocument(doc, w, h, restrictSVGImage(provider{ds})) })
	return img
}

// syncTick starts the accounting of a new paint pass.
func (pc *paintCache) syncTick(ds *docState) {
	if t := ds.p.mem.tick; pc.curTick != t {
		pc.curTick, pc.curBytes = t, 0
	}
}

// touch records that ent is used in the current paint pass.
func (pc *paintCache) touch(ds *docState, ent *paintCacheEnt) {
	pc.syncTick(ds)
	if ent.lastUse != pc.curTick {
		ent.lastUse = pc.curTick
		pc.curBytes += ent.cost
	}
}

// canStore reports whether add would accept an entry of cost bytes now:
// it fits next to the entries used in this paint pass, and in the page
// and process image budgets once older entries are dropped.
func (pc *paintCache) canStore(ds *docState, cost int64) bool {
	if cost <= 0 || cost > paintCacheMax/4 || ds.unloaded {
		return false
	}
	pc.syncTick(ds)
	if pc.curBytes+cost > paintCacheMax {
		return false
	}
	old := pc.bytes - pc.curBytes // evictable for this entry
	return ds.p.mem.imgBytes.Load()+cost-old <= pageImageBudget.Load() &&
		procImageBytes.Load()+cost-old <= procImageBudget.Load()
}

// add charges ent (cost bytes), making room in the cache first (from
// entries not used in this paint pass). It reports whether ent may be
// stored.
func (pc *paintCache) add(ds *docState, ent *paintCacheEnt, cost int64) bool {
	if !pc.canStore(ds, cost) {
		return false
	}
	for pc.bytes+cost > paintCacheMax || len(pc.mips)+len(pc.scaled)+len(pc.svgs) >= paintCacheEntries {
		if !pc.evictLRU(ds, pc.curTick) {
			return false
		}
	}
	// near the page budget: make room from this cache only (decoded
	// bitmaps matter more than cached paint)
	for !ds.reserveImageBytes(cost) {
		if !pc.evictLRU(ds, pc.curTick) {
			return false
		}
	}
	ent.cost, ent.lastUse = cost, 0
	pc.bytes += cost
	pc.touch(ds, ent)
	return true
}

// drop releases ent's bytes (the caller removes it from its map).
func (pc *paintCache) drop(ds *docState, ent *paintCacheEnt) {
	ds.releaseImageBytes(ent.cost)
	pc.bytes -= ent.cost
	if ent.lastUse == pc.curTick {
		pc.curBytes -= ent.cost
	}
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

// docPaintBudget charges layout's per-document paint cache (shadow masks,
// filtered layers, backdrops) to the page and process image budgets.
// Holds a weak pointer so the cache cleanup never keeps a closed document alive.
type docPaintBudget struct{ ds weak.Pointer[docState] }

func (b docPaintBudget) ReservePaintBytes(n int64) bool {
	if ds := b.ds.Value(); ds != nil {
		return ds.reserveImageBytes(n)
	}
	return false
}

func (b docPaintBudget) ReleasePaintBytes(n int64) {
	if ds := b.ds.Value(); ds != nil {
		ds.releaseImageBytes(n)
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
			if d.pcache.evictLRU(d, ^uint64(0)) {
				freed = true
				continue
			}
			over := max(need, p.mem.imgBytes.Load()+need-pageImageBudget.Load(), procImageBytes.Load()+need-procImageBudget.Load())
			if over > 0 && layout.TrimPaintCache(d.doc, over) > 0 {
				freed = true
				continue
			}
			break
		}
	}
	return freed
}

// paintCacheStats reports a document's cache entries and bytes (tests).
func (ds *docState) paintCacheStats() string {
	pc := &ds.pcache
	return "mips=" + strconv.Itoa(len(pc.mips)) + " scaled=" + strconv.Itoa(len(pc.scaled)) + " svgs=" + strconv.Itoa(len(pc.svgs)) + " bytes=" + strconv.FormatInt(pc.bytes, 10)
}
