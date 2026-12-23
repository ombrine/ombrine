package vp9

import (
	"sync"
	"sync/atomic"

	"browser/media"
	"browser/media/codec/video"
)

// frameBuf is a reference-counted decoded picture. Planes are allocated
// to superblock-aligned dimensions (prediction writes whole blocks); the
// visible (crop) size is w x h. A buffer is recycled only when no
// reference slot, decode in progress or returned video.Frame holds it.
type frameBuf struct {
	refs atomic.Int32
	pool *bufPool

	w, h       int // crop size
	alignedW   int // luma width rounded up to 64
	alignedH   int
	ssx, ssy   int
	bitDepth   int
	colorSpace int
	colorRange int
	renderW    int
	renderH    int

	stride [3]int
	p8     [3][]uint8
	p16    [3][]uint16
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
		// Defensive: never go negative (double release); keep it out of the pool.
		f.refs.Store(0)
	}
}

func (f *frameBuf) chromaSize() (int, int) {
	return (f.w + f.ssx) >> uint(f.ssx), (f.h + f.ssy) >> uint(f.ssy)
}

// bufPool recycles frame buffers of one geometry. Safe for concurrent use
// (video.Frame.Release may be called from any goroutine).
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

// get returns a buffer with refs == 1 for the given geometry.
func (p *bufPool) get(w, h, ssx, ssy, bitDepth int) *frameBuf {
	aw := (w + 63) &^ 63
	ah := (h + 63) &^ 63
	p.mu.Lock()
	for i := len(p.free) - 1; i >= 0; i-- {
		f := p.free[i]
		if f.alignedW == aw && f.alignedH == ah && f.ssx == ssx && f.ssy == ssy && (f.bitDepth > 8) == (bitDepth > 8) {
			p.free[i] = p.free[len(p.free)-1]
			p.free = p.free[:len(p.free)-1]
			p.mu.Unlock()
			f.w, f.h, f.bitDepth = w, h, bitDepth
			f.refs.Store(1)
			return f
		}
	}
	// Drop buffers of another geometry: the stream changed size.
	if len(p.free) > 0 {
		p.free = p.free[:0]
	}
	p.mu.Unlock()
	f := &frameBuf{pool: p, w: w, h: h, alignedW: aw, alignedH: ah, ssx: ssx, ssy: ssy, bitDepth: bitDepth}
	cw, ch := aw>>uint(ssx), ah>>uint(ssy)
	f.stride = [3]int{aw, cw, cw}
	if bitDepth > 8 {
		f.p16[0] = make([]uint16, aw*ah)
		f.p16[1] = make([]uint16, cw*ch)
		f.p16[2] = make([]uint16, cw*ch)
	} else {
		f.p8[0] = make([]uint8, aw*ah)
		f.p8[1] = make([]uint8, cw*ch)
		f.p8[2] = make([]uint8, cw*ch)
	}
	f.refs.Store(1)
	return f
}

// planes returns the planes of f typed as P (uint8 or uint16).
func planes[P pixel](f *frameBuf) [3][]P {
	var z P
	switch any(z).(type) {
	case uint8:
		return any(f.p8).([3][]P)
	default:
		return any(f.p16).([3][]P)
	}
}

// toVideoFrame wraps f for the caller; the frame holds one reference.
func (f *frameBuf) toVideoFrame(container *media.ColorInfo) *video.Frame {
	f.addRef()
	vf := &video.Frame{
		Width:         f.w,
		Height:        f.h,
		DisplayWidth:  f.renderW,
		DisplayHeight: f.renderH,
		BitDepth:      f.bitDepth,
		ChromaShiftX:  f.ssx,
		ChromaShiftY:  f.ssy,
		YStride:       f.stride[0],
		UVStride:      f.stride[1],
		Color:         colorInfo(f.colorSpace, f.colorRange),
	}
	if container != nil {
		vf.Color = mergeContainerColor(vf.Color, *container, f.colorSpace)
	}
	if f.bitDepth > 8 {
		vf.Y16, vf.U16, vf.V16 = f.p16[0], f.p16[1], f.p16[2]
	} else {
		vf.Y, vf.U, vf.V = f.p8[0], f.p8[1], f.p8[2]
	}
	var once atomic.Bool
	vf.SetRelease(func() {
		if once.CompareAndSwap(false, true) {
			f.release()
		}
	})
	return vf
}
