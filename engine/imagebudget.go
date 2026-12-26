package engine

import (
	"bytes"
	"image"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/imagecodec"
	"browser/internal/geom"
	"browser/media/codec/video/hw"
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
// Animated images are charged too: a small one for all its frames, which
// it keeps; a larger one for its display buffer and, while it plays near
// the viewport, for the canvas of the decoder that composes its frames
// again (animdec.go). An animation that does not fit falls back to its
// first frame, which is an ordinary still image. SVG images rasterized
// for canvas are charged while cached.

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
	hw.SetAccountant(hwImageBudget{})
}

// hwImageBudget charges OS/hardware-decoded video surfaces
// (media/codec/video/hw) against the process-wide decoded-image budget.
type hwImageBudget struct{}

func (hwImageBudget) Charge(n int64) bool {
	if n <= 0 {
		return true
	}
	lim := procImageBudget.Load()
	if n > lim {
		return false
	}
	if procImageBytes.Add(n) > lim {
		procImageBytes.Add(-n)
		return false
	}
	return true
}

func (hwImageBudget) Release(n int64) {
	if n <= 0 {
		return
	}
	procImageBytes.Add(-n)
}

// pageMem is the page-wide part of the budgets (Page.mem).
type pageMem struct {
	imgBytes  atomic.Int64 // decoded image bytes of all documents of the page
	fontBytes atomic.Int64
	// loop goroutine only
	tick       uint64 // paint passes of the top-level document (prepareImages)
	markedTick uint64 // tick when prepareImages marked all visible <img>s of p.cur
	evicted    int    // image entries holding a placeholder, all documents
	relGen     uint64 // bumped when image bytes are released (retry gate)
	// decodes of the page's documents running now (decodesched.go;
	// guarded by decodes.mu)
	decSlots int
	decBytes int64
	// (loop goroutine) time the paint pass syncAt spent decoding on the
	// event loop (syncRoom, hiddentrim.go)
	syncAt    uint64
	syncSpent time.Duration
	// (loop goroutine) the quiet-time trim of far bitmaps (imagetrim.go)
	far imageTrim
}

// docMem is a document's accountants (docState.mem).
type docMem struct {
	img     memAcct
	font    memAcct
	evicted int // image entries of this document holding a placeholder
	// animKept is the bytes of the frames kept by the small animations
	// of the document (animKeepDocBytes; worker goroutines)
	animKept atomic.Int64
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

// reserveUpTo is reserve with a cap on the accountant's own total (a
// per-document budget, checked under the same lock).
func (a *memAcct) reserveUpTo(n, own int64, page *atomic.Int64, pageMax int64, proc *atomic.Int64, procMax int64) bool {
	if n <= 0 {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.bytes+n > own {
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

// isClosed reports whether the accountant's document went away.
func (a *memAcct) isClosed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closed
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
	return ds.mem.font.reserveUpTo(n, maxDocFontBytes, &ds.p.mem.fontBytes, pageFontBudget.Load(), &procFontBytes, procFontBudget.Load())
}

func (ds *docState) releaseFontBytes(n int64) {
	ds.mem.font.release(n, &ds.p.mem.fontBytes, &procFontBytes)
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

// rasterInfo returns what the image header tells about the first frame:
// its size (upright: after its EXIF orientation), its decoded size in
// bytes, the working memory a decode takes (the decoder's estimate plus
// the conversion to RGBA) and the format. ok is false if the header is
// unusable.
func rasterInfo(b []byte) (w, h int, n, work int64, format string, ok bool) {
	info, err := imagecodec.DecodeInfo(b, imagecodec.Options{Limits: stillLimits()})
	if err != nil || info.Width <= 0 || info.Height <= 0 {
		return 0, 0, 0, 0, info.Format, false
	}
	n = int64(info.Width) * int64(info.Height) * 4
	w, h = imagecodec.OrientedSize(info.Width, info.Height, imagecodec.Orientation(b))
	return w, h, n, info.WorkingBytes + n, info.Format, true
}

// decodeStop returns the Stop hook of ds's decodes: they end when the
// document goes away (its accountant is closed at destroy), or, with
// loading, when its loading is stopped.
func (ds *docState) decodeStop(loading bool) func() bool {
	acct, ctx := &ds.mem.img, ds.ctx
	return func() bool {
		return loading && ctx.Err() != nil || acct.isClosed()
	}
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
	w, h, size, work, format, ok := rasterInfo(b)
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
		// reserved: the display buffer, and either the frames a small
		// animation keeps (animKeepBytes) or the canvas of the decoder
		// of a larger one (two canvases with a frame disposed to the
		// previous one); never more than the frames the limits allow
		keep := min(animKeepBytes.Load(), animKeepDocBytes-ds.mem.animKept.Load())
		res := min(px*4+size, max(keep, 0)+3*size)
		if px > 0 && ds.reserveImageBytes(res) {
			// the decoder's scratch is admitted as working memory
			var a *animState
			if t, ok := acquireDecode(&ds.p.mem, 2*size, ds.decodeStop(true)); ok {
				a = decodeAnimatedLimit(b, &ds.animPixels, px, keep)
				t.release()
			}
			if a != nil {
				if cost := a.chargedBytes(); cost <= res {
					if a.frames != nil {
						ds.mem.animKept.Add(cost - size)
					}
					ds.releaseImageBytes(res - cost)
					return decoded{img: a.buf, anim: a, ok: true, cost: cost}
				}
			}
			ds.releaseImageBytes(res)
		}
	}
	// the bitmap and the decoder's own copy of it are charged to the
	// page while the decoder runs, and its whole working memory to the
	// process-wide decode admission (decodesched.go), so concurrent
	// decodes stay within both; an image that does not fit is decoded
	// when it is painted; so is every still image that arrives in a
	// background tab that was trimmed (hiddentrim.go)
	if ds.p.hidTrimmed.Load() || !ds.reserveImageBytes(2*size) {
		return decoded{ok: true, deferred: true, w: w, h: h, full: size, enc: b, work: work, format: format}
	}
	t, admitted := acquireDecode(&ds.p.mem, work, ds.decodeStop(true))
	if !admitted {
		ds.releaseImageBytes(2 * size)
		return decoded{}
	}
	t0 := time.Now()
	m := decodeRasterStop(b, ds.decodeStop(true))
	dur := time.Since(t0)
	t.release()
	ds.releaseImageBytes(size)
	if m == nil {
		ds.releaseImageBytes(size)
		return decoded{}
	}
	if got := int64(len(m.Pix)); got != size {
		// a decoder whose bitmap differs from its header: charge the truth
		if got > size && !ds.reserveImageBytes(got-size) {
			ds.releaseImageBytes(size)
			return decoded{ok: true, deferred: true, w: m.Rect.Dx(), h: m.Rect.Dy(), full: got, enc: b, work: work, format: format, dur: dur}
		}
		if got < size {
			ds.releaseImageBytes(size - got)
		}
		size = got
	}
	return decoded{img: m, rgba: m, ok: true, cost: size, full: size, enc: b, work: work, format: format, dur: dur}
}

// decodeUnsized decodes a still image whose header gives no size (the
// codec limits bound the bitmap), then charges it.
func (ds *docState) decodeUnsized(b []byte) decoded {
	// unknown working memory: admitted at the most one decode may take
	work := decodeBytes / 2
	t, admitted := acquireDecode(&ds.p.mem, work, ds.decodeStop(true))
	if !admitted {
		return decoded{}
	}
	m := decodeRasterStop(b, ds.decodeStop(true))
	t.release()
	if m == nil {
		return decoded{}
	}
	size := int64(len(m.Pix))
	if size > maxImageDecodedBytes.Load() {
		return decoded{}
	}
	if !ds.reserveImageBytes(size) {
		return decoded{ok: true, deferred: true, w: m.Rect.Dx(), h: m.Rect.Dy(), full: size, enc: b, work: work}
	}
	return decoded{img: m, rgba: m, ok: true, cost: size, full: size, enc: b, work: work}
}

// decodeRaster decodes the first frame as *image.RGBA (nil on failure).
func decodeRaster(b []byte) *image.RGBA { return decodeRasterStop(b, nil) }

// rasterDecodes counts still image decodes (tests, diagnostics).
var rasterDecodes atomic.Int64

// decodeRasterStop is decodeRaster with a Stop hook (imagecodec.Options).
func decodeRasterStop(b []byte, stop func() bool) (m *image.RGBA) {
	rasterDecodes.Add(1)
	defer func() {
		if recover() != nil {
			m = nil
		}
	}()
	img, _, err := imagecodec.DecodeBytes(b, imagecodec.Options{Limits: stillLimits(), Stop: stop})
	if err != nil || img == nil {
		return nil
	}
	m = toRGBA(img)
	if o := imagecodec.Orientation(b); o > 1 && m != nil {
		// upright once, here: painting, canvas, ImageBitmap and WebGL all
		// get these pixels (image-orientation: from-image, imgorient.go)
		m = imagecodec.OrientRGBA(m, o)
	}
	return m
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
	e.work, e.format, e.decodeDur = res.work, res.format, res.dur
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
	ds.syncUnoriented(e)
	ds.mem.evicted++
	ds.p.mem.evicted++
	ds.p.mem.relGen++
}

// syncDecodeMax is the longest decode redecode runs on the event loop at
// paint time; longer ones run on a worker goroutine and the image shows
// when they finish.
var syncDecodeMax = newAtomicInt64(int64(30 * time.Millisecond)) // ns; tests change it

func newAtomicInt64(v int64) *atomic.Int64 {
	var a atomic.Int64
	a.Store(v)
	return &a
}

// decodeNsPerPixel is a conservative decode cost by format, for images
// never decoded yet (deferred on arrival).
func decodeNsPerPixel(format string) int64 {
	switch format {
	case imagecodec.FormatAVIF:
		return 500 // AV1 intra decode, post filters, film grain
	case imagecodec.FormatWebP, imagecodec.FormatJPEG:
		return 25
	}
	return 15
}

// cheapDecode reports whether decoding e again on the event loop is short
// enough (syncDecodeMax).
func (e *imgEntry) cheapDecode() bool {
	// the estimate by format, or the time the last decode took (wall
	// time: it can only make a decode count as cheap, so that a decode
	// slowed down by a busy machine does not move small images off the
	// loop and blank them for a frame)
	limit := time.Duration(syncDecodeMax.Load())
	px := e.full / 4
	return time.Duration(px*decodeNsPerPixel(e.format)) <= limit || e.decodeDur > 0 && e.decodeDur <= limit
}

// redecode decodes a discarded bitmap again, making room in the page's
// budget if needed. It reports whether e now holds its pixels. precise
// (only outside painting) invalidates just the tiles of e's boxes. A
// cheap decode (cheapDecode) runs on the event loop, so the image is in
// the frame being painted; a slower one runs on a worker goroutine
// (redecodeAsync) unless now is set (canvas drawImage wants the pixels
// at once). Bytes that failed to decode are never decoded again.
func (ds *docState) redecode(e *imgEntry, precise, now bool) bool {
	return ds.redecodeIn(e, precise, now, true, false, true)
}

// redecodeIn is redecode; without room it only decodes if the bytes fit
// the budget as it is (nothing is discarded for it). allowPrev permits
// evicting top-level <img> bitmaps that were not visible in this paint
// pass (tick-1); pin records e.lastUse = tick when the decode finishes.
func (ds *docState) redecodeIn(e *imgEntry, precise, now, room, allowPrev, pin bool) bool {
	if e.rgba == nil || !e.evicted {
		return e.rgba != nil
	}
	if e.decodeBroken {
		return false
	}
	// a decode already runs on a worker (redecodeAsync): its bitmap is
	// waited for, unless this one is shown in the frame and is short;
	// the worker's result is then dropped (finishRedecode)
	sync := now || e.cheapDecode() && ds.p.mem.syncRoom()
	if e.decoding && !(sync && room) {
		return false
	}
	if e.failed && e.failRel == ds.p.mem.relGen && e.failTick == ds.p.mem.tick && (e.failPrev || !allowPrev) {
		return false // already failed in this paint pass, nothing released since
	}
	need := e.full
	if !ds.reserveImageBytes(need) && !(room && ds.p.makeImageRoomIn(need, e, allowPrev) && ds.reserveImageBytes(need)) {
		if !room {
			return false
		}
		e.failed, e.failPrev, e.failRel, e.failTick = true, allowPrev, ds.p.mem.relGen, ds.p.mem.tick
		return false
	}
	if sync {
		t := forceAcquireDecode(&ds.p.mem, e.work)
		var m *image.RGBA
		t0 := time.Now()
		ds.p.safely("image decode", func() { m = decodeRaster(e.enc) })
		e.decodeDur = max(time.Since(t0), 1)
		ds.p.mem.syncSpent += e.decodeDur
		t.release()
		return ds.finishRedecode(e, m, need, precise, pin)
	}
	ds.redecodeAsync(e, need, pin)
	return false
}

// redecodeAsync decodes e on a worker goroutine (need bytes are reserved)
// and installs the bitmap from a task of the document.
func (ds *docState) redecodeAsync(e *imgEntry, need int64, pin bool) {
	e.decoding = true
	enc, work := e.enc, e.work
	pm := &ds.p.mem
	stop := ds.decodeStop(false)
	go func() {
		var m *image.RGBA
		var dur time.Duration
		stopped := true
		if t, ok := acquireDecode(pm, work, stop); ok {
			t0 := time.Now()
			m = decodeRasterStop(enc, stop)
			dur = max(time.Since(t0), 1)
			t.release()
			stopped = m == nil && stop()
		}
		install := func() {
			e.decoding = false
			if stopped || ds.unloaded {
				ds.releaseImageBytes(need)
				return
			}
			e.decodeDur = dur
			ds.finishRedecode(e, m, need, true, pin)
		}
		// the task of a frozen (back/forward cached) document waits; one
		// that cannot be queued (a flooded queue) is retried for a while
		for i := 0; !ds.post("networking", install); i++ {
			if i >= 100 || stop() {
				ds.releaseImageBytes(need)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
}

// finishRedecode installs the result m of decoding e again (need bytes
// reserved) and reports whether e now holds its pixels. A failed decode
// marks the bytes broken: they are not decoded again.
func (ds *docState) finishRedecode(e *imgEntry, m *image.RGBA, need int64, precise, pin bool) bool {
	if !e.evicted || e.rgba == nil {
		ds.releaseImageBytes(need)
		return e.rgba != nil
	}
	if m == nil || m.Rect.Dx() != e.rgba.Rect.Dx() || m.Rect.Dy() != e.rgba.Rect.Dy() || int64(len(m.Pix)) > need {
		ds.releaseImageBytes(need)
		e.decodeBroken = true
		return false
	}
	ds.releaseImageBytes(need - int64(len(m.Pix)))
	e.rgba.Pix, e.rgba.Stride = m.Pix, m.Stride
	e.cost = int64(len(m.Pix))
	e.evicted, e.failed, e.failPrev = false, false, false
	ds.mem.evicted--
	ds.p.mem.evicted--
	if pin {
		e.lastUse = ds.p.mem.tick
	}
	ds.syncUnoriented(e)
	ds.imageRedecoded(e, precise)
	return true
}

// imageRedecoded makes cached paint (tile bands, direct-paint damage
// cache and viewport-layer cache) showing e's placeholder stale.
func (ds *docState) imageRedecoded(e *imgEntry, precise bool) {
	p := ds.p
	p.dirty = true
	p.direct.valid = false
	ds.paintGen++
	if !precise || ds != p.cur || e.bgUse || ds.tree == nil {
		// may run while a band is painted: mark every band, never reset
		p.tiles.invalidate(geom.Rect{Min: geom.Pt(-1e9, -1e9), Max: geom.Pt(1e9, 1e9)})
		p.vpc.invalidate()
		p.vlLast.valid = false
		return
	}
	checkVP := p.vpc.valid || p.vlLast.valid
	var vpR geom.Rect
	for n := range ds.imgNodesOf(e.url) {
		if !n.IsConnected() {
			continue
		}
		if r, ok := ds.tree.BorderBox(n); ok && !r.Empty() {
			p.tiles.invalidate(r)
			if checkVP {
				vpR = vpR.Union(r)
			}
		}
	}
	if !vpR.Empty() && ds.tree.ViewportImagesIn(vpR) {
		p.vpc.invalidate()
		p.vlLast.valid = false
	}
}

// pinned reports whether e must not be discarded to make room. Entries
// used in the current paint pass are always pinned; entries from the
// previous pass are also pinned unless allowPrev is set and prepareImages
// already marked every visible top-level <img> for this pass.
func (p *Page) pinned(d *docState, e *imgEntry, allowPrev bool) bool {
	if e.lastUse == 0 {
		return false
	}
	if e.lastUse >= p.mem.tick {
		return true
	}
	if allowPrev && d == p.cur && !e.bgUse && p.mem.markedTick == p.mem.tick {
		return false
	}
	return e.lastUse+1 >= p.mem.tick
}

// makeImageRoom discards unpinned bitmaps of the page, least recently
// painted first, until need bytes fit the page budget (keep is never
// discarded): decoded raster images (decoded again when painted) and
// cached SVG rasters (rendered again when used). It reports whether
// anything was discarded.
func (p *Page) makeImageRoom(need int64, keep *imgEntry) bool {
	return p.makeImageRoomIn(need, keep, false)
}

func (p *Page) makeImageRoomIn(need int64, keep *imgEntry, allowPrev bool) bool {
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
			if e == keep || p.pinned(d, e, allowPrev) {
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

// imgPaintable reports whether <img> element n (with border box r) can
// paint pixels: non-empty box, visibility: visible, and no opacity: 0
// (without filters, matching layout/paint.go) on n or a non-contents
// flat-tree ancestor (stopping at a top-layer modal dialog, which paints
// outside its ancestors' stacking contexts).
func (ds *docState) imgPaintable(n *dom.Node, r geom.Rect) bool {
	if r.Empty() || n.Type != dom.ElementNode {
		return false
	}
	cs := ds.res.Style(n)
	if cs == nil || cs.Display.IsNone() || cs.Visibility != css.VisibilityVisible {
		return false
	}
	for x, i := n, 0; x != nil && x.Type == dom.ElementNode && i < 512; x, i = x.FlatTreeParent(), i+1 {
		if xs := ds.res.Style(x); xs != nil && !xs.Display.IsContents() && xs.Opacity <= 0 && len(xs.Filter) == 0 {
			return false
		}
		if x.IsModal() {
			break
		}
	}
	return true
}

// markVisibleImages stamps already-decoded paintable images in the
// viewport at tick (and those in [coreLo, coreHi] at tick-1) so eviction
// during this pass cannot discard currently visible bitmaps.
func (ds *docState) markVisibleImages(tick uint64, vpLo, vpHi, coreLo, coreHi float64) {
	if ds == nil || ds.unloaded || ds.tree == nil || len(ds.imgNodes) == 0 {
		return
	}
	for n, u := range ds.imgNodes {
		e := ds.images[u]
		if e == nil || e.evicted || e.rgba == nil || e.state != imgOK || !n.IsConnected() {
			continue
		}
		r, ok := ds.tree.BorderBox(n)
		if !ok || !ds.imgPaintable(n, r) {
			continue
		}
		if r.Max.Y >= vpLo && r.Min.Y <= vpHi {
			e.lastUse = tick
		} else if r.Max.Y >= coreLo && r.Min.Y <= coreHi {
			if tick > 1 && e.lastUse < tick-1 {
				e.lastUse = tick - 1
			}
		}
	}
}

// underImagePressure reports whether painting must track image use: some
// bitmap is discarded or the page is near its budget.
func (p *Page) underImagePressure() bool {
	return p.mem.evicted > 0 || p.mem.imgBytes.Load() > pageImageBudget.Load()/2
}

// prepareImages runs right before ds paints region (document
// coordinates): it records which <img> bitmaps are painted (LRU) and
// decodes discarded ones in the region. Cheap when the page is not under
// memory pressure: nothing to do when no bitmap of ds is discarded, and
// only the discarded ones are looked at while the page is well within
// its budget (bitmaps discarded far from a quiet viewport, imagetrim.go,
// or while the page was hidden, hiddentrim.go), where which bitmaps are
// painted need not be recorded. Those are also decoded ahead, on worker
// goroutines, when they come within imageAheadViewports of the viewport.
//
// Only paintable images (non-zero opacity, visibility: visible, non-empty
// box) are pinned or decoded: galleries stacking hidden opacity:0 slides
// behind an active slide must not starve visible images of budget.
// Within the painted region, images intersecting the viewport are pinned
// at tick and may discard off-screen bitmaps (including margin and
// previous-pass ones) to get their pixels back; images in the half-
// viewport margin around it yield to visible images, and bands prepainted
// further ahead (compositor.go) decode only if they fit without eviction.
func (ds *docState) prepareImages(region geom.Rect) {
	p := ds.p
	// a margin of half a viewport above and below
	vp := ds.viewport()
	m := vp.H / 2
	lo, hi := region.Min.Y-m, region.Max.Y+m
	coreLo, coreHi := max(lo, ds.scrollY-m), min(hi, ds.scrollY+vp.H+m)
	// a region that reaches further from the viewport than the bitmaps
	// the quiet-time trim keeps is not a frame but a capture of the
	// document (a full-page snapshot): its bitmaps are decoded for it,
	// whatever a decode takes
	capture := region.Min.Y < ds.scrollY-imageFarViewports*vp.H || region.Max.Y > ds.scrollY+(1+imageFarViewports)*vp.H
	vpLo, vpHi := ds.scrollY, ds.scrollY+vp.H
	visLo, visHi := max(coreLo, vpLo), min(coreHi, vpHi)
	if capture {
		visLo, visHi = lo, hi
	}
	coversVP := vp.H > 0 && visLo <= vpLo && visHi >= vpHi
	if ds.parent == nil {
		// Start at tick >= 2 so tick-1 is never conflated with the unused
		// sentinel 0 (margin images stay pinned against each other on the
		// first pass). Only advance tick on passes that cover the full
		// viewport so sub-viewport partial paints (damage, GIF, compositor
		// animation backdrops) cannot age out visible images elsewhere.
		if p.mem.tick == 0 {
			p.mem.tick = 2
		} else if coversVP {
			p.mem.tick++
		}
		p.noteImageViewport(ds) // imagetrim.go
	}
	if ds.unloaded || ds.tree == nil || !p.underImagePressure() || len(ds.imgNodes) == 0 {
		return
	}
	light := p.mem.imgBytes.Load() <= pageImageBudget.Load()/2 && !capture
	if light && ds.mem.evicted == 0 {
		return // nothing to bring back, and use need not be recorded
	}
	farLo, farHi := lo, hi
	if light {
		farLo = min(lo, ds.scrollY-imageAheadViewports*vp.H)
		farHi = max(hi, ds.scrollY+(1+imageAheadViewports)*vp.H)
	}
	tick := p.mem.tick
	var want, marginWant, ahead, far []*imgEntry
	var wantY, marginY []float64 // order keys (wantOrder)
	var seenMargin map[*imgEntry]bool
	var wantBytes, marginBytes int64
	visit := func(n *dom.Node, e *imgEntry) {
		if e == nil || e.rgba == nil || e.state != imgOK || !n.IsConnected() {
			return
		}
		r, ok := ds.tree.BorderBox(n)
		if !ok || !ds.imgPaintable(n, r) {
			return
		}
		// On a sub-viewport partial paint, keep already-decoded visible
		// images elsewhere in the viewport pinned at tick.
		if !coversVP && !e.evicted && r.Max.Y >= vpLo && r.Min.Y <= vpHi {
			e.lastUse = tick
		}
		if r.Max.Y < farLo || r.Min.Y > farHi {
			return
		}
		if r.Max.Y < lo || r.Min.Y > hi {
			// not painted yet: decoded ahead
			if e.evicted {
				far = append(far, e)
			}
			return
		}
		if r.Max.Y < coreLo || r.Min.Y > coreHi {
			// prepaint only: more recent than unused bitmaps, not pinned
			if tick > 2 && e.lastUse < tick-2 {
				e.lastUse = tick - 2
			}
			if e.evicted {
				ahead = append(ahead, e)
			}
			return
		}
		if r.Max.Y < visLo || r.Min.Y > visHi {
			// half-viewport margin around the viewport: kept ahead of
			// older off-screen images, but yields to visible images
			if tick > 1 && e.lastUse < tick-1 {
				e.lastUse = tick - 1
			}
			if e.evicted && e.lastUse != tick && !seenMargin[e] {
				if seenMargin == nil {
					seenMargin = map[*imgEntry]bool{}
				}
				seenMargin[e] = true
				marginWant = append(marginWant, e)
				marginY = append(marginY, wantOrder(r.Min.Y, r.Max.Y, ds.scrollY, vp.H))
				marginBytes += e.full
			}
			return
		}
		if e.lastUse != tick {
			e.lastUse = tick
			if e.evicted {
				want = append(want, e)
				wantY = append(wantY, wantOrder(r.Min.Y, r.Max.Y, ds.scrollY, vp.H))
				wantBytes += e.full
			}
		}
	}
	markedVisible := !light
	if light {
		for u, e := range ds.images {
			if !e.evicted {
				continue
			}
			for n := range ds.imgNodesOf(u) {
				visit(n, e)
			}
		}
		// If decoding visible or margin images could cross the budget and
		// trigger eviction, mark already-decoded visible images at tick so
		// makeImageRoom cannot evict them.
		totalWant := wantBytes + marginBytes
		if totalWant > 0 && (p.mem.imgBytes.Load()+totalWant > pageImageBudget.Load() ||
			procImageBytes.Load()+totalWant > procImageBudget.Load()) {
			ds.markVisibleImages(tick, vpLo, vpHi, vpLo-m, vpHi+m)
			markedVisible = true
			if ds == p.cur && coversVP {
				p.mem.markedTick = tick
			}
		}
	} else {
		for n, u := range ds.imgNodes {
			visit(n, ds.images[u])
		}
		if ds == p.cur && coversVP {
			p.mem.markedTick = tick
		}
	}
	// what is on screen first, top to bottom: the decodes of one pass
	// on the event loop are bounded together (syncRoom), and the map
	// order of the walk above must not decide which image is shown at
	// once and which a frame later
	sort.Sort(&wantSort{want, wantY})
	for _, e := range want {
		if !markedVisible && !e.decoding {
			if ds.redecodeIn(e, true, capture, false, false, true) || !e.evicted || e.decoding || e.decodeBroken {
				continue
			}
			ds.markVisibleImages(tick, vpLo, vpHi, vpLo-m, vpHi+m)
			markedVisible = true
			if ds == p.cur && coversVP {
				p.mem.markedTick = tick
			}
		} else if !markedVisible {
			ds.markVisibleImages(tick, vpLo, vpHi, vpLo-m, vpHi+m)
			markedVisible = true
			if ds == p.cur && coversVP {
				p.mem.markedTick = tick
			}
		}
		ds.redecodeIn(e, true, capture, true, true, true)
	}
	sort.Sort(&wantSort{marginWant, marginY})
	for _, e := range marginWant {
		if e.lastUse == tick {
			continue // also visible; handled in want
		}
		ds.redecodeIn(e, true, false, markedVisible, false, false)
	}
	for _, e := range ahead {
		if capture {
			e.lastUse = tick // (not discarded for the rest of the capture)
			ds.redecode(e, true, true)
			continue
		}
		ds.redecodeIn(e, true, false, false, false, false)
	}
	for _, e := range far {
		ds.redecodeAhead(e)
	}
}

// redecodeAhead decodes a discarded bitmap that is not painted yet, on a
// worker goroutine, if its bytes fit with headroom in the budget as it is.
func (ds *docState) redecodeAhead(e *imgEntry) {
	if e.rgba == nil || !e.evicted || e.decodeBroken || e.decoding {
		return
	}
	if ds.p.mem.imgBytes.Load()+e.full > pageImageBudget.Load()*3/4 {
		return
	}
	if ds.reserveImageBytes(e.full) {
		ds.redecodeAsync(e, e.full, false)
	}
}

// wantOrder is the sort key of a discarded image with box [top, bottom]
// that a paint pass wants back: images that intersect the viewport
// [scrollY, scrollY+vh] come first, top to bottom, then the ones in the
// margin around it, nearest first.
func wantOrder(top, bottom, scrollY, vh float64) float64 {
	if bottom >= scrollY && top <= scrollY+vh {
		return top - scrollY - vh // (negative or zero: before every other)
	}
	if bottom < scrollY {
		return scrollY - bottom
	}
	return top - (scrollY + vh)
}

// wantSort sorts the images a paint pass decodes by wantOrder.
type wantSort struct {
	e []*imgEntry
	y []float64
}

func (w *wantSort) Len() int           { return len(w.e) }
func (w *wantSort) Less(i, j int) bool { return w.y[i] < w.y[j] }
func (w *wantSort) Swap(i, j int)      { w.e[i], w.e[j] = w.e[j], w.e[i]; w.y[i], w.y[j] = w.y[j], w.y[i] }

// useImage is called when e's bitmap is requested outside layout (paint
// of CSS/SVG images, canvas): it records the use and decodes a discarded
// bitmap (now: right away, for canvas, see redecode). It reports whether e
// holds its pixels.
func (ds *docState) useImage(e *imgEntry, now bool) bool {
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
		return ds.redecode(e, false, now)
	}
	return true
}

// rgbaSnapshot returns a header of e's current pixels that later
// discarding does not change (canvas keeps what it was given).
func rgbaSnapshot(m *image.RGBA) *image.RGBA {
	return &image.RGBA{Pix: m.Pix, Stride: m.Stride, Rect: m.Rect}
}

// prepareSubtreeImages ensures every paintable loaded <img> in root's
// flat-tree subtree (including Shadow DOM) holds its decoded pixels before
// capturing a compositor animation sprite (companim.go). Evicted bitmaps
// are queued for re-decode; returns false if any paintable bitmap is still
// evicted or if the subtree exceeds the walk limit, so a sprite is never
// captured blank.
func (ds *docState) prepareSubtreeImages(root *dom.Node) bool {
	if root == nil || ds.mem.evicted == 0 {
		return true
	}
	if ds.tree == nil {
		return false
	}
	const maxSubtreeWalk = 4096
	p := ds.p
	tick := p.mem.tick
	if tick == 0 {
		tick = 2
		p.mem.tick = tick
	}
	markedCur := p.mem.markedTick == tick
	ready := true
	stack := []*dom.Node{root}
	for visited := 0; len(stack) > 0; visited++ {
		if visited >= maxSubtreeWalk {
			return false
		}
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n.IsHTMLElement("img") {
			if u, ok := ds.imgNodes[n]; ok {
				if e := ds.images[u]; e != nil && e.state == imgOK && e.rgba != nil && e.evicted {
					if r, ok := ds.tree.BorderBox(n); ok && ds.imgPaintable(n, r) {
						e.lastUse = tick
						if !markedCur && !e.decoding && !e.decodeBroken &&
							(p.mem.imgBytes.Load()+e.full > pageImageBudget.Load() ||
								procImageBytes.Load()+e.full > procImageBudget.Load()) {
							if cur := p.cur; cur != nil {
								vp := cur.viewport()
								m := vp.H / 2
								cur.markVisibleImages(tick, cur.scrollY, cur.scrollY+vp.H, cur.scrollY-m, cur.scrollY+vp.H+m)
							}
							markedCur = true
						}
						if !ds.redecodeIn(e, true, false, true, false, true) {
							ready = false
						}
					}
				}
			}
		}
		for c := range dom.FlatTreeChildren(n) {
			if visited+len(stack)+1 >= maxSubtreeWalk {
				return false
			}
			stack = append(stack, c)
		}
	}
	return ready
}

// imageBudgetStats reports the page's and the process's decoded image
// bytes (tests, diagnostics).
func (p *Page) imageBudgetStats() (page, proc int64, evicted int) {
	return p.mem.imgBytes.Load(), procImageBytes.Load(), p.mem.evicted
}
