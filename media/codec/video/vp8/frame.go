package vp8

import (
	"sync"
	"sync/atomic"

	"browser/media"
	"browser/media/codec/video"
)

// frameBuf is a reference-counted decoded picture. The planes cover the
// macroblock-aligned size aw x ah (chroma aw/2 x ah/2); w x h is the
// visible size. A buffer returns to the pool only when no reference
// slot, decode in progress or returned video.Frame holds it, so frames
// handed out are never written again.
type frameBuf struct {
	refs atomic.Int32
	pool *bufPool

	w, h              int
	aw, ah            int
	dispW, dispH      int
	yStride, uvStride int
	y, u, v           []byte
}

func (f *frameBuf) addRef() { f.refs.Add(1) }

func (f *frameBuf) release() {
	if f == nil {
		return
	}
	if n := f.refs.Add(-1); n == 0 {
		if f.pool != nil {
			f.pool.put(f)
		}
	} else if n < 0 {
		f.refs.Store(0) // defensive: double release never re-pools
	}
}

// bufPool recycles frame buffers of one geometry; safe for concurrent
// use (Frame.Release may run on any goroutine).
type bufPool struct {
	mu   sync.Mutex
	free []*frameBuf
	max  int
}

func (p *bufPool) put(f *frameBuf) {
	p.mu.Lock()
	if len(p.free) < p.max {
		p.free = append(p.free, f)
	}
	p.mu.Unlock()
}

// get returns a buffer with one reference for a w x h frame. The caller
// has checked the size limits.
func (p *bufPool) get(w, h int) *frameBuf {
	aw := (w + 15) &^ 15
	ah := (h + 15) &^ 15
	p.mu.Lock()
	for i := len(p.free) - 1; i >= 0; i-- {
		f := p.free[i]
		if f.aw == aw && f.ah == ah {
			p.free[i] = p.free[len(p.free)-1]
			p.free = p.free[:len(p.free)-1]
			p.mu.Unlock()
			f.w, f.h = w, h
			f.refs.Store(1)
			return f
		}
	}
	p.free = p.free[:0] // other geometry: the stream changed size
	p.mu.Unlock()
	f := &frameBuf{pool: p, w: w, h: h, aw: aw, ah: ah, yStride: aw, uvStride: aw / 2}
	f.y = make([]byte, aw*ah)
	f.u = make([]byte, aw*ah/4)
	f.v = make([]byte, aw*ah/4)
	f.refs.Store(1)
	return f
}

// vp8Color: VP8 is always BT.601 limited range (the color_space bit only
// has a reserved value besides 0).
var vp8Color = media.ColorInfo{Matrix: media.MatrixBT601, Primaries: 6, Transfer: 6}

// toVideoFrame wraps f for the caller; the frame holds one reference.
func (f *frameBuf) toVideoFrame() *video.Frame {
	f.addRef()
	vf := &video.Frame{
		Width:         f.w,
		Height:        f.h,
		DisplayWidth:  f.dispW,
		DisplayHeight: f.dispH,
		BitDepth:      8,
		ChromaShiftX:  1,
		ChromaShiftY:  1,
		Y:             f.y,
		U:             f.u,
		V:             f.v,
		YStride:       f.yStride,
		UVStride:      f.uvStride,
		Color:         vp8Color,
	}
	var once atomic.Bool
	vf.SetRelease(func() {
		if once.CompareAndSwap(false, true) {
			f.release()
		}
	})
	return vf
}
