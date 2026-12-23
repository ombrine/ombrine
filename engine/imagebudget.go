package engine

import (
	"bytes"
	"image"
	"math"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"

	"browser/gfx"
	"browser/imagecodec"
	"browser/internal/geom"
	"browser/netload"
)

// Decoded-memory budgets for images and web fonts.
//
// Every decoded image bitmap and every decoded web font is charged to its
// document's accountant (memAcct), which charges the page (all documents
// of a tab, frames included) and the whole process. A charge that would
// exceed the page or process budget fails; nothing is allocated before
// the charge succeeds (raster images are sized from their headers first).
//
// Still raster images keep their encoded bytes, so their bitmaps can be
// discarded and decoded again: the bitmap handed to layout is a stable
// *image.RGBA whose pixel buffer is swapped. An image that does not fit
// when it arrives, or that was discarded, holds a one-row placeholder
// (Stride 0: transparent, same size, so layout does not change) until it
// is about to be painted. Right before painting, images in the painted
// region are decoded again (prepareImages); room is made by discarding
// the least recently painted bitmaps of the page that were not painted in
// the current or previous paint pass. Visible images are never discarded
// to make room for other visible images, so a working set larger than the
// budget leaves the excess undecoded instead of thrashing. Canvas
// drawImage/createImageBitmap decode a discarded image on demand
// (imageFor).
//
// Animated images (all frames decoded up front) are charged too but never
// discarded: an animation that does not fit falls back to its first frame,
// which is an ordinary still image. SVG images rasterized for canvas are
// charged while cached.

const (
	pageImageBudget64 = 512 << 20
	pageImageBudget32 = 128 << 20
	procImageBudget64 = 2 << 30
	procImageBudget32 = 384 << 20
	pageFontBudget64  = 128 << 20
	pageFontBudget32  = 64 << 20
	procFontBudget64  = 512 << 20
	procFontBudget32  = 128 << 20

	// defaultMaxImageDecoded is the hard per-image cap on decoded bytes,
	// all animation frames included (the codec limits already keep a still
	// image at 24 MP = 96 MiB and an animation at 40 MP of frames).
	defaultMaxImageDecoded = 256 << 20
)

func pick64(a64, a32 int64) int64 {
	if strconv.IntSize == 32 {
		return a32
	}
	return a64
}

// Budgets (atomics so tests can lower them while stray worker goroutines
// of earlier tests still read them).
var (
	pageImageBudget      atomic.Int64
	procImageBudget      atomic.Int64
	pageFontBudget       atomic.Int64
	procFontBudget       atomic.Int64
	maxImageDecodedBytes atomic.Int64

	procImageBytes atomic.Int64 // decoded image bytes charged in the process
	procFontBytes  atomic.Int64 // decoded web font bytes charged in the process
)

func init() {
	pageImageBudget.Store(pick64(pageImageBudget64, pageImageBudget32))
	procImageBudget.Store(pick64(procImageBudget64, procImageBudget32))
	pageFontBudget.Store(pick64(pageFontBudget64, pageFontBudget32))
	procFontBudget.Store(pick64(procFontBudget64, procFontBudget32))
	maxImageDecodedBytes.Store(defaultMaxImageDecoded)
}

// pageMem is the page-wide part of the budgets (Page.mem).
type pageMem struct {
	imgBytes  atomic.Int64 // decoded image bytes of all documents of the page
	fontBytes atomic.Int64
	// loop goroutine only
	tick    uint64 // paint passes of the top-level document (prepareImages)
	evicted int    // image entries holding a placeholder, all documents
	relGen  uint64 // bumped when image bytes are released (retry gate)
}

// docMem is a document's accountants (docState.mem).
type docMem struct {
	img     memAcct
	font    memAcct
	evicted int // image entries of this document holding a placeholder
}

// memAcct charges one document's bytes of one kind to the page and the
// process. Goroutine-safe. After close every reserve fails and the bytes
// held are returned, so a decode that finishes after its document went
// away cannot leak budget.
type memAcct struct {
	mu     sync.Mutex
	closed bool
	bytes  int64
}

func (a *memAcct) reserve(n int64, page *atomic.Int64, pageMax int64, proc *atomic.Int64, procMax int64) bool {
	if n <= 0 {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return false
	}
	if page.Add(n) > pageMax {
		page.Add(-n)
		return false
	}
	if proc.Add(n) > procMax {
		proc.Add(-n)
		page.Add(-n)
		return false
	}
	a.bytes += n
	return true
}

func (a *memAcct) release(n int64, page, proc *atomic.Int64) {
	if n <= 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return
	}
	if n > a.bytes {
		n = a.bytes
	}
	a.bytes -= n
	page.Add(-n)
	proc.Add(-n)
}

func (a *memAcct) close(page, proc *atomic.Int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return
	}
	a.closed = true
	page.Add(-a.bytes)
	proc.Add(-a.bytes)
	a.bytes = 0
}

func (ds *docState) reserveImageBytes(n int64) bool {
	return ds.mem.img.reserve(n, &ds.p.mem.imgBytes, pageImageBudget.Load(), &procImageBytes, procImageBudget.Load())
}

func (ds *docState) releaseImageBytes(n int64) {
	ds.mem.img.release(n, &ds.p.mem.imgBytes, &procImageBytes)
}

func (ds *docState) reserveFontBytes(n int64) bool {
	return ds.mem.font.reserve(n, &ds.p.mem.fontBytes, pageFontBudget.Load(), &procFontBytes, procFontBudget.Load())
}

// releaseMemBudgets returns every byte the document holds (destroy).
func (ds *docState) releaseMemBudgets() {
	ds.mem.img.close(&ds.p.mem.imgBytes, &procImageBytes)
	ds.mem.font.close(&ds.p.mem.fontBytes, &procFontBytes)
	ds.p.mem.evicted -= ds.mem.evicted
	ds.mem.evicted = 0
	ds.p.mem.relGen++
}

// ---------------------------------------------------------------------------
// Decoding with a budget (worker goroutines)

func stillLimits() imagecodec.Limits {
	return imagecodec.Limits{
		MaxPixels: maxImagePixels, MaxWidth: maxImageDim, MaxHeight: maxImageDim, MaxInputBytes: 64 << 20,
		MaxFrames: 1, MaxTotalFramePixels: maxImagePixels,
	}
}

// rasterSize returns the decoded size in bytes of the first frame from the
// image header (0, false if the header is unusable).
func rasterSize(b []byte) (w, h int, n int64, ok bool) {
	cfg, _, err := imagecodec.DecodeConfigOptions(bytes.NewReader(b), imagecodec.Options{Limits: stillLimits()})
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, 0, false
	}
	return cfg.Width, cfg.Height, int64(cfg.Width) * int64(cfg.Height) * 4, true
}

// toRGBA returns m as *image.RGBA (premultiplied, what painting uses).
func toRGBA(m image.Image) *image.RGBA {
	if r, ok := m.(*image.RGBA); ok {
		return r
	}
	r := gfx.ToRGBA(m)
	if r.Rect.Empty() {
		return nil
	}
	return r
}

// decodeBudgeted decodes image bytes on a worker goroutine within ds's
// budgets. A still raster image that does not fit is returned deferred:
// its size is known, its bitmap is decoded when it is painted.
func (ds *docState) decodeBudgeted(resp *netload.Response) decoded {
	if resp == nil || !resp.OK() || len(resp.Body) == 0 {
		return decoded{}
	}
	b := resp.Body
	head := b
	if len(head) > 1024 {
		head = head[:1024]
	}
	if resp.ContentType == "image/svg+xml" || bytes.Contains(head, []byte("<svg")) && imagecodec.Sniff(head) == "" {
		_, doc, ok := decodeStill(resp)
		return decoded{svg: doc, ok: ok}
	}
	w, h, size, ok := rasterSize(b)
	if !ok {
		return ds.decodeUnsized(b)
	}
	maxImg := maxImageDecodedBytes.Load()
	if size > maxImg {
		return decoded{}
	}
	if maybeAnimated(b) {
		// reserve the largest animation the limits allow, then return
		// what the frames did not use
		px := int64(maxAnimFramePixels)
		if left := maxDocAnimPixels - ds.animPixels.Load(); left < px {
			px = left
		}
		if lim := maxImg/4 - int64(w)*int64(h); lim < px {
			px = lim // the display buffer counts too
		}
		if px > 0 && ds.reserveImageBytes(px*4+size) {
			a := decodeAnimatedLimit(b, &ds.animPixels, px)
			// frames are within px (MaxTotalFramePixels); the display
			// buffer is one more frame
			if a != nil {
				if cost := (int64(len(a.frames)) + 1) * size; cost <= px*4+size {
					ds.releaseImageBytes(px*4 + size - cost)
					return decoded{img: a.buf, anim: a, ok: true, cost: cost}
				}
			}
			ds.releaseImageBytes(px*4 + size)
		}
	}
	// the decoder's working memory (its own bitmap before conversion to
	// RGBA, scanline buffers) is charged while it runs, so concurrent
	// decodes stay within the budget too; an image that does not fit is
	// decoded when it is painted, one at a time on the event loop
	if !ds.reserveImageBytes(2 * size) {
		return decoded{ok: true, deferred: true, w: w, h: h, full: size, enc: b}
	}
	m := decodeRaster(b)
	ds.releaseImageBytes(size)
	if m == nil {
		ds.releaseImageBytes(size)
		return decoded{}
	}
	if got := int64(len(m.Pix)); got != size {
		// a decoder whose bitmap differs from its header: charge the truth
		if got > size && !ds.reserveImageBytes(got-size) {
			ds.releaseImageBytes(size)
			return decoded{ok: true, deferred: true, w: m.Rect.Dx(), h: m.Rect.Dy(), full: got, enc: b}
		}
		if got < size {
			ds.releaseImageBytes(size - got)
		}
		size = got
	}
	return decoded{img: m, rgba: m, ok: true, cost: size, full: size, enc: b}
}

// decodeUnsized decodes a still image whose header gives no size (the
// codec limits bound the bitmap), then charges it.
func (ds *docState) decodeUnsized(b []byte) decoded {
	m := decodeRaster(b)
	if m == nil {
		return decoded{}
	}
	size := int64(len(m.Pix))
	if size > maxImageDecodedBytes.Load() {
		return decoded{}
	}
	if !ds.reserveImageBytes(size) {
		return decoded{ok: true, deferred: true, w: m.Rect.Dx(), h: m.Rect.Dy(), full: size, enc: b}
	}
	return decoded{img: m, rgba: m, ok: true, cost: size, full: size, enc: b}
}

// decodeRaster decodes the first frame as *image.RGBA (nil on failure).
func decodeRaster(b []byte) (m *image.RGBA) {
	defer func() {
		if recover() != nil {
			m = nil
		}
	}()
	img, _, err := imagecodec.DecodeBytes(b, imagecodec.Options{Limits: stillLimits()})
	if err != nil || img == nil {
		return nil
	}
	return toRGBA(img)
}

// placeholderRGBA is a w×h transparent image backed by one row (Stride
// 0): what layout paints for a discarded or not yet decoded bitmap.
func placeholderRGBA(w, h int) *image.RGBA {
	return &image.RGBA{Pix: make([]byte, 4*w), Stride: 0, Rect: image.Rect(0, 0, w, h)}
}

// ---------------------------------------------------------------------------
// Loop goroutine: installing, discarding and re-decoding bitmaps

// installDecoded stores a still raster decode result in e.
func (ds *docState) installDecoded(e *imgEntry, res decoded) {
	e.enc, e.full = res.enc, res.full
	if res.deferred {
		e.rgba = placeholderRGBA(res.w, res.h)
		e.img = e.rgba
		e.cost = 0
		e.evicted = true
		ds.mem.evicted++
		ds.p.mem.evicted++
		return
	}
	e.rgba = res.rgba
	e.img = res.rgba
	e.cost = res.cost
}

// evictImage discards e's bitmap (keeping its size) and returns its bytes.
func (ds *docState) evictImage(e *imgEntry) {
	if e.rgba == nil || e.evicted || e.enc == nil {
		return
	}
	ds.pcache.dropSource(ds, e.rgba)
	e.rgba.Pix, e.rgba.Stride = make([]byte, 4*e.rgba.Rect.Dx()), 0
	ds.releaseImageBytes(e.cost)
	e.cost = 0
	e.evicted = true
	ds.mem.evicted++
	ds.p.mem.evicted++
	ds.p.mem.relGen++
}

// redecode decodes a discarded bitmap again, making room in the page's
// budget if needed. It reports whether e now holds its pixels. precise
// (only outside painting) invalidates just the tiles of e's boxes.
func (ds *docState) redecode(e *imgEntry, precise bool) bool {
	if e.rgba == nil || !e.evicted {
		return e.rgba != nil
	}
	if e.failed && e.failRel == ds.p.mem.relGen && e.failTick == ds.p.mem.tick {
		return false // already failed in this paint pass, nothing released since
	}
	need := e.full
	if !ds.reserveImageBytes(need) && !(ds.p.makeImageRoom(need, e) && ds.reserveImageBytes(need)) {
		e.failed, e.failRel, e.failTick = true, ds.p.mem.relGen, ds.p.mem.tick
		return false
	}
	var m *image.RGBA
	ds.p.safely("image decode", func() { m = decodeRaster(e.enc) })
	if m == nil || m.Rect.Dx() != e.rgba.Rect.Dx() || m.Rect.Dy() != e.rgba.Rect.Dy() || int64(len(m.Pix)) > need {
		ds.releaseImageBytes(need)
		e.failed, e.failRel, e.failTick = true, ds.p.mem.relGen, ds.p.mem.tick
		return false
	}
	ds.releaseImageBytes(need - int64(len(m.Pix)))
	e.rgba.Pix, e.rgba.Stride = m.Pix, m.Stride
	e.cost = int64(len(m.Pix))
	e.evicted, e.failed = false, false
	ds.mem.evicted--
	ds.p.mem.evicted--
	e.lastUse = ds.p.mem.tick
	ds.imageRedecoded(e, precise)
	return true
}

// imageRedecoded makes cached paint (tile bands) showing e's placeholder
// stale.
func (ds *docState) imageRedecoded(e *imgEntry, precise bool) {
	p := ds.p
	p.dirty = true
	if !precise || ds != p.cur || e.bgUse || ds.tree == nil {
		// may run while a band is painted: mark every band, never reset
		p.tiles.invalidate(geom.Rect{Min: geom.Pt(-1e9, -1e9), Max: geom.Pt(1e9, 1e9)})
		return
	}
	for n, u := range ds.imgNodes {
		if u != e.url || !n.IsConnected() {
			continue
		}
		if r, ok := ds.tree.BorderBox(n); ok && !r.Empty() {
			p.tiles.invalidate(r)
		}
	}
}

// pinned reports whether e was painted in the current or the previous
// paint pass (never discarded to make room).
func (p *Page) pinned(e *imgEntry) bool {
	return e.lastUse != 0 && e.lastUse+1 >= p.mem.tick
}

// makeImageRoom discards unpinned bitmaps of the page, least recently
// painted first, until need bytes fit the page budget (keep is never
// discarded): decoded raster images (decoded again when painted) and
// cached SVG rasters (rendered again when used). It reports whether
// anything was discarded.
func (p *Page) makeImageRoom(need int64, keep *imgEntry) bool {
	type cand struct {
		ds     *docState
		e      *imgEntry
		raster bool // the SVG raster cache, not the decoded bitmap
		cost   int64
	}
	// cached paint (reductions, SVG rasters) is cheaper to redo than a
	// decode: drop it first
	if p.trimPaintCaches(need) && p.mem.imgBytes.Load()+need <= pageImageBudget.Load() &&
		procImageBytes.Load()+need <= procImageBudget.Load() {
		return true
	}
	// then the bitmaps of documents in the back/forward cache (bfcache.go)
	if p.bfTrimImages() && p.mem.imgBytes.Load()+need <= pageImageBudget.Load() &&
		procImageBytes.Load()+need <= procImageBudget.Load() {
		return true
	}
	var cs []cand
	for _, d := range p.allDocs() {
		for _, e := range d.images {
			if e == keep || p.pinned(e) {
				continue
			}
			if e.rgba != nil && !e.evicted && e.enc != nil && e.cost > 0 {
				cs = append(cs, cand{d, e, false, e.cost})
			}
			if e.raster != nil && e.rasterCost > 0 {
				cs = append(cs, cand{d, e, true, e.rasterCost})
			}
		}
	}
	if len(cs) == 0 {
		return false
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].e.lastUse != cs[j].e.lastUse {
			return cs[i].e.lastUse < cs[j].e.lastUse
		}
		return cs[i].cost > cs[j].cost
	})
	pageMax, procMax := pageImageBudget.Load(), procImageBudget.Load()
	freed := false
	for _, c := range cs {
		if p.mem.imgBytes.Load()+need <= pageMax && procImageBytes.Load()+need <= procMax {
			break
		}
		if c.raster {
			c.ds.releaseImageBytes(c.e.rasterCost)
			c.e.raster, c.e.rasterCost = nil, 0
		} else {
			c.ds.evictImage(c.e)
		}
		freed = true
	}
	return freed
}

// underImagePressure reports whether painting must track image use: some
// bitmap is discarded or the page is near its budget.
func (p *Page) underImagePressure() bool {
	return p.mem.evicted > 0 || p.mem.imgBytes.Load() > pageImageBudget.Load()/2
}

// prepareImages runs right before ds paints region (document
// coordinates): it records which <img> bitmaps are painted (LRU) and
// decodes discarded ones in the region. Cheap when the page is not under
// memory pressure.
func (ds *docState) prepareImages(region geom.Rect) {
	p := ds.p
	if ds.parent == nil {
		p.mem.tick++
	}
	if ds.unloaded || ds.tree == nil || !p.underImagePressure() || len(ds.imgNodes) == 0 {
		return
	}
	// a margin of half a viewport above and below
	vp := ds.viewport()
	m := vp.H / 2
	region = geom.Rect{Min: geom.Pt(math.Inf(-1), region.Min.Y-m), Max: geom.Pt(math.Inf(1), region.Max.Y+m)}
	var want []*imgEntry
	for n, u := range ds.imgNodes {
		e := ds.images[u]
		if e == nil || e.rgba == nil || e.state != imgOK || !n.IsConnected() {
			continue
		}
		r, ok := ds.tree.BorderBox(n)
		if !ok || r.Max.Y < region.Min.Y || r.Min.Y > region.Max.Y {
			continue
		}
		if e.lastUse != p.mem.tick {
			e.lastUse = p.mem.tick
			if e.evicted {
				want = append(want, e)
			}
		}
	}
	for _, e := range want {
		ds.redecode(e, true)
	}
}

// useImage is called when e's bitmap is requested outside layout (paint
// of CSS/SVG images, canvas): it records the use and decodes a discarded
// bitmap. It reports whether e holds its pixels.
func (ds *docState) useImage(e *imgEntry) bool {
	if e.rgba == nil {
		return true
	}
	ds.noteMipSource(e)
	if ds.layoutBusy {
		// layout only needs the size (prefetch, box building)
		return !e.evicted
	}
	e.lastUse = ds.p.mem.tick
	if e.evicted {
		return ds.redecode(e, false)
	}
	return true
}

// rgbaSnapshot returns a header of e's current pixels that later
// discarding does not change (canvas keeps what it was given).
func rgbaSnapshot(m *image.RGBA) *image.RGBA {
	return &image.RGBA{Pix: m.Pix, Stride: m.Stride, Rect: m.Rect}
}

// imageBudgetStats reports the page's and the process's decoded image
// bytes (tests, diagnostics).
func (p *Page) imageBudgetStats() (page, proc int64, evicted int) {
	return p.mem.imgBytes.Load(), procImageBytes.Load(), p.mem.evicted
}
