package engine

import (
	"image"
	"sync"
	"time"
)

// Viewport-sized buffers.
//
// A frame of a phone screen at DPR 2.625 is about 9 MB (1080x2190 RGBA),
// so the buffers the size of the viewport are the largest items of a
// page after style and layout. A visible page keeps:
//   - p.frame, the loop's frame (tiles.go, render.go);
//   - compositor.prev, a copy of the last presented frame (dirty
//     rectangles, and what Page.ReadFrame hands to the ui);
//   - compositor.buf, the compositor goroutine's frame (threaded
//     scrolling; allocated at the first compositor frame; on phones
//     freed while the page is idle: idlecomp.go);
//   - on a mobile viewport, vvState.frame (and vvState.out when zoomed
//     in: viewport.go);
//   - the band cache (tileBudget, scaled by RAM in mobilemem.go) and its
//     multi-band paint scratch (tileCache.scratch, freed by trimTiles).
//
// The viewport layer capture (compositor.go captureViewportLayer) borrows
// a frame from framePool for the duration of the capture, and checks the
// scrollbar model in two strips along the right and bottom edges, not in
// frame-sized images.
//
// A hidden page keeps none of them (dropFrameBuffers: SetVisible(false),
// TrimMemory, Close), as Chromium evicts the compositor frames of
// background tabs: the first frame after SetVisible(true) is painted from
// scratch. Back/forward cache documents never had any (the buffers are the
// page's, not a document's).

// framePool recycles viewport-sized RGBA buffers by exact size: the
// frame a hidden page drops is what the page shown next allocates, and
// the viewport layer capture borrows one per capture. It holds at most
// framePoolMax buffers and framePoolBytes; buffers unused for
// framePoolIdle are dropped.
type framePool struct {
	mu    sync.Mutex
	free  []pooledFrame
	bytes int
	timer *time.Timer
}

type pooledFrame struct {
	img *image.RGBA
	at  time.Time
}

const (
	framePoolMax   = 3
	framePoolBytes = 64 << 20
	framePoolIdle  = 2 * time.Second
)

var frames framePool

// get returns a cleared w×h image (origin 0,0), reusing a pooled one of
// that size when there is one.
func (fp *framePool) get(w, h int) *image.RGBA {
	r := image.Rect(0, 0, w, h)
	fp.mu.Lock()
	for i := len(fp.free) - 1; i >= 0; i-- {
		img := fp.free[i].img
		if img.Rect == r && img.Stride == 4*w && len(img.Pix) == 4*w*h {
			fp.free = append(fp.free[:i], fp.free[i+1:]...)
			fp.bytes -= len(img.Pix)
			fp.mu.Unlock()
			clear(img.Pix)
			return img
		}
	}
	fp.mu.Unlock()
	return image.NewRGBA(r)
}

// put hands img back: nothing may use it afterwards. nil is ignored.
func (fp *framePool) put(img *image.RGBA) {
	if img == nil || img.Rect.Min != (image.Point{}) || len(img.Pix) == 0 || len(img.Pix) > framePoolBytes {
		return
	}
	fp.mu.Lock()
	defer fp.mu.Unlock()
	for _, f := range fp.free {
		if f.img == img {
			return // (never twice)
		}
	}
	for len(fp.free) > 0 && (len(fp.free) >= framePoolMax || fp.bytes+len(img.Pix) > framePoolBytes) {
		fp.bytes -= len(fp.free[0].img.Pix)
		fp.free[0] = pooledFrame{}
		fp.free = fp.free[1:]
	}
	fp.free = append(fp.free, pooledFrame{img: img, at: time.Now()})
	fp.bytes += len(img.Pix)
	if fp.timer == nil {
		fp.timer = time.AfterFunc(framePoolIdle, fp.expire)
	} else {
		fp.timer.Reset(framePoolIdle)
	}
}

// expire drops the buffers unused for framePoolIdle.
func (fp *framePool) expire() {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	now := time.Now()
	keep := fp.free[:0]
	fp.bytes = 0
	var oldest time.Time
	for _, f := range fp.free {
		if now.Sub(f.at) < framePoolIdle {
			keep = append(keep, f)
			fp.bytes += len(f.img.Pix)
			if oldest.IsZero() || f.at.Before(oldest) {
				oldest = f.at
			}
		}
	}
	clear(fp.free[len(keep):])
	fp.free = keep
	if len(keep) > 0 {
		fp.timer.Reset(framePoolIdle - now.Sub(oldest) + time.Millisecond)
	}
}

// drop empties the pool (memory pressure).
func (fp *framePool) drop() {
	fp.mu.Lock()
	clear(fp.free)
	fp.free, fp.bytes = nil, 0
	fp.mu.Unlock()
}

// held returns the number of pooled buffers and their bytes (tests).
func (fp *framePool) held() (n, bytes int) {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	return len(fp.free), fp.bytes
}

// dropFrameBuffers frees the page's viewport-sized buffers and the band
// cache (a hidden or closing page, memory pressure; loop goroutine). The
// next rendering step paints a whole frame.
func (p *Page) dropFrameBuffers() {
	p.comp.invalidate()
	p.comp.dropPresented()
	p.vvDropFrames() // viewport.go
	p.tiles.reset()
	p.vpc.invalidate()
	p.vpc.frame = nil
	p.direct.valid = false
	if !p.exitClose.Load() {
		frames.put(p.frame)
	}
	p.frame = nil
	p.barStrips = [3]*image.RGBA{}
	p.vlLast = vlCache{}
	p.compAnim = compAnimCache{}
	for _, d := range p.allDocs() {
		d.tree.DropPaintMemos() // band scan and view item memos (layout)
	}
}

// ReadFrame calls fn with the frame last handed to Config.OnFrame and
// the device rectangle of it that changed since the previous ReadFrame
// (the whole frame after a resize or a drop), so that a consumer can
// present from the engine's copy instead of keeping its own. img is nil
// when the page has no frame (hidden, nothing painted yet). fn runs under
// the page's presentation lock: it must only read pixels (img is valid
// during the call only) and never call into the Page; frames are not
// presented meanwhile, so the pixels are never torn. Any goroutine but
// the OnFrame callback's.
func (p *Page) ReadFrame(fn func(img *image.RGBA, changed image.Rectangle)) {
	cp := &p.comp
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if p.vv.on {
		vv := &p.vv
		vv.mu.Lock()
		defer vv.mu.Unlock()
		if vv.outLast && vv.out != nil {
			ch := vv.readDirty
			vv.readDirty, cp.readDirty = image.Rectangle{}, image.Rectangle{}
			fn(vv.out, ch)
			return
		}
	}
	ch := cp.readDirty
	cp.readDirty = image.Rectangle{}
	if cp.prev == nil {
		fn(nil, image.Rectangle{})
		return
	}
	fn(cp.prev, ch.Intersect(cp.prev.Rect))
}
