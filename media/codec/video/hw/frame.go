package hw

import (
	"fmt"
	"math/bits"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"browser/media/codec/video"
)

// Accountant is charged for every decoded frame a backend hands out
// (the engine can wire it to its decoded-memory budget). Charge returns
// false when the budget is exhausted; the frame is then not produced.
type Accountant interface {
	Charge(n int64) bool
	Release(n int64)
}

// processBudget is the default accountant: a process-wide cap on live
// decoded frames from OS/hardware decoders.
type processBudget struct {
	used, limit atomic.Int64
}

func (p *processBudget) Charge(n int64) bool {
	if p.used.Add(n) > p.limit.Load() {
		p.used.Add(-n)
		return false
	}
	return true
}

func (p *processBudget) Release(n int64) { p.used.Add(-n) }

var (
	defaultBudget = func() *processBudget {
		b := &processBudget{}
		if bits.UintSize == 32 {
			b.limit.Store(256 << 20)
		} else {
			b.limit.Store(1 << 30)
		}
		return b
	}()
	acctMu     sync.RWMutex
	accountant Accountant = defaultBudget
)

// SetAccountant replaces the decoded-surface accountant (nil restores the
// default process-wide cap: 1 GiB on 64-bit, 256 MiB on 32-bit hosts).
func SetAccountant(a Accountant) {
	acctMu.Lock()
	if a == nil {
		a = defaultBudget
	}
	accountant = a
	acctMu.Unlock()
}

func currentAccountant() Accountant {
	acctMu.RLock()
	defer acctMu.RUnlock()
	return accountant
}

// BudgetUsed reports the bytes charged to the default accountant.
func BudgetUsed() int64 { return defaultBudget.used.Load() }

// ErrBudget: a frame could not be allocated within the memory budget.
var ErrBudget = fmt.Errorf("%w: decoded video memory budget exhausted", video.ErrTooLarge)

// framePool recycles I420 buffers of one size.
type framePool struct {
	mu   sync.Mutex
	free map[[2]int][][]byte
	n    int
}

const maxPooled = 24

var pool = &framePool{free: map[[2]int][][]byte{}}

func (p *framePool) get(w, h int, size int) []byte {
	p.mu.Lock()
	k := [2]int{w, h}
	if l := p.free[k]; len(l) > 0 {
		b := l[len(l)-1]
		p.free[k] = l[:len(l)-1]
		p.n--
		p.mu.Unlock()
		return b
	}
	p.mu.Unlock()
	return make([]byte, size)
}

func (p *framePool) put(w, h int, b []byte) {
	p.mu.Lock()
	if p.n < maxPooled {
		k := [2]int{w, h}
		p.free[k] = append(p.free[k], b)
		p.n++
	}
	p.mu.Unlock()
}

// charge tracks one frame's budget so that it is refunded exactly once:
// at Release, or when the frame is garbage collected without Release.
type charge struct {
	n    int64
	acct Accountant
	done atomic.Bool
}

func (c *charge) refund() {
	if c.done.CompareAndSwap(false, true) {
		c.acct.Release(c.n)
	}
}

// NewFrame allocates an 8-bit I420 frame of w x h (even strides, planes
// sized exactly), charged to the accountant. Backends fill the planes and
// return the frame; Release recycles the buffer.
func NewFrame(w, h int, pts time.Duration) (*video.Frame, error) {
	if w <= 0 || h <= 0 || w > 16384 || h > 16384 {
		return nil, fmt.Errorf("%w: frame size %dx%d", video.ErrTooLarge, w, h)
	}
	cw, ch := (w+1)/2, (h+1)/2
	ys, cs := w*h, cw*ch
	size := ys + 2*cs
	acct := currentAccountant()
	if !acct.Charge(int64(size)) {
		return nil, ErrBudget
	}
	if f, ok := allocatedFrame(w, h, 8, size, int64(size), acct, pts); ok {
		return f, nil
	}
	buf := pool.get(w, h, size)
	f := &video.Frame{
		Width: w, Height: h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1,
		Y: buf[:ys:ys], U: buf[ys : ys+cs : ys+cs], V: buf[ys+cs : size : size],
		YStride: w, UVStride: cw, PTS: pts,
	}
	c := &charge{n: int64(size), acct: acct}
	f.SetRelease(func() {
		c.refund()
		pool.put(w, h, buf)
	})
	runtime.AddCleanup(f, func(c *charge) { c.refund() }, c)
	return f, nil
}

// FrameFromNV12 copies a semi-planar 4:2:0 picture (NV12: Y plane, then
// interleaved UV) into a new I420 frame. Strides and plane lengths are
// checked; a short plane is an error, never an out-of-range read.
func planeCovers(n, stride, rowBytes, rows int) bool {
	if stride < rowBytes || rowBytes <= 0 || rows <= 0 || int64(n) < int64(rowBytes) {
		return false
	}
	if rows == 1 {
		return true
	}
	return int64(stride) <= (int64(n)-int64(rowBytes))/int64(rows-1)
}

func FrameFromNV12(y []byte, yStride int, uv []byte, uvStride int, w, h int, pts time.Duration) (*video.Frame, error) {
	if w <= 0 || h <= 0 || w > 16384 || h > 16384 {
		return nil, fmt.Errorf("%w: NV12 planes too small for %dx%d", video.ErrCorrupt, w, h)
	}
	cw, ch := (w+1)/2, (h+1)/2
	if !planeCovers(len(y), yStride, w, h) || !planeCovers(len(uv), uvStride, 2*cw, ch) {
		return nil, fmt.Errorf("%w: NV12 planes too small for %dx%d", video.ErrCorrupt, w, h)
	}
	f, err := NewFrame(w, h, pts)
	if err != nil {
		return nil, err
	}
	for r := 0; r < h; r++ {
		copy(f.Y[r*w:r*w+w], y[r*yStride:r*yStride+w])
	}
	for r := 0; r < ch; r++ {
		src := uv[r*uvStride : r*uvStride+2*cw]
		du := f.U[r*cw : r*cw+cw]
		dv := f.V[r*cw : r*cw+cw]
		for i := range du {
			du[i] = src[2*i]
			dv[i] = src[2*i+1]
		}
	}
	return f, nil
}

// FrameFromI420 copies a planar 4:2:0 picture into a new frame.
func FrameFromI420(y []byte, yStride int, u, v []byte, uvStride int, w, h int, pts time.Duration) (*video.Frame, error) {
	if w <= 0 || h <= 0 || w > 16384 || h > 16384 {
		return nil, fmt.Errorf("%w: I420 planes too small for %dx%d", video.ErrCorrupt, w, h)
	}
	cw, ch := (w+1)/2, (h+1)/2
	if !planeCovers(len(y), yStride, w, h) || !planeCovers(len(u), uvStride, cw, ch) || !planeCovers(len(v), uvStride, cw, ch) {
		return nil, fmt.Errorf("%w: I420 planes too small for %dx%d", video.ErrCorrupt, w, h)
	}
	f, err := NewFrame(w, h, pts)
	if err != nil {
		return nil, err
	}
	for r := 0; r < h; r++ {
		copy(f.Y[r*w:r*w+w], y[r*yStride:])
	}
	for r := 0; r < ch; r++ {
		copy(f.U[r*cw:r*cw+cw], u[r*uvStride:])
		copy(f.V[r*cw:r*cw+cw], v[r*uvStride:])
	}
	return f, nil
}

// pool16 recycles 16-bit planar buffers (high bit depth frames).
var pool16 = struct {
	mu   sync.Mutex
	free map[[2]int][][]uint16
	n    int
}{free: map[[2]int][][]uint16{}}

// NewFrame16 allocates a 4:2:0 frame of w x h with 16-bit planes (Y16,
// U16, V16; even strides, planes sized exactly) for bitDepth 10 or 12,
// charged to the accountant like NewFrame.
func NewFrame16(w, h, bitDepth int, pts time.Duration) (*video.Frame, error) {
	if w <= 0 || h <= 0 || w > 16384 || h > 16384 || (bitDepth != 10 && bitDepth != 12) {
		return nil, fmt.Errorf("%w: frame %dx%d at %d bits", video.ErrTooLarge, w, h, bitDepth)
	}
	cw, ch := (w+1)/2, (h+1)/2
	ys, cs := w*h, cw*ch
	size := ys + 2*cs
	acct := currentAccountant()
	if !acct.Charge(int64(2 * size)) {
		return nil, ErrBudget
	}
	if f, ok := allocatedFrame(w, h, bitDepth, size, int64(2*size), acct, pts); ok {
		return f, nil
	}
	k := [2]int{w, h}
	var buf []uint16
	pool16.mu.Lock()
	if l := pool16.free[k]; len(l) > 0 {
		buf = l[len(l)-1]
		pool16.free[k] = l[:len(l)-1]
		pool16.n--
	}
	pool16.mu.Unlock()
	if buf == nil {
		buf = make([]uint16, size)
	}
	f := &video.Frame{
		Width: w, Height: h, BitDepth: bitDepth, ChromaShiftX: 1, ChromaShiftY: 1,
		Y16: buf[:ys:ys], U16: buf[ys : ys+cs : ys+cs], V16: buf[ys+cs : size : size],
		YStride: w, UVStride: cw, PTS: pts,
	}
	c := &charge{n: int64(2 * size), acct: acct}
	f.SetRelease(func() {
		c.refund()
		pool16.mu.Lock()
		if pool16.n < maxPooled {
			pool16.free[k] = append(pool16.free[k], buf)
			pool16.n++
		}
		pool16.mu.Unlock()
	})
	runtime.AddCleanup(f, func(c *charge) { c.refund() }, c)
	return f, nil
}

// FrameFromP010 copies a 10-bit semi-planar 4:2:0 picture (P010: little
// endian 16-bit samples holding the value in their top 10 bits; a Y
// plane, then interleaved U,V) into a new 10-bit frame. Strides are in
// bytes. Lengths are checked like FrameFromNV12.
func FrameFromP010(y []byte, yStride int, uv []byte, uvStride int, w, h int, pts time.Duration) (*video.Frame, error) {
	if w <= 0 || h <= 0 || w > 16384 || h > 16384 {
		return nil, fmt.Errorf("%w: P010 planes too small for %dx%d", video.ErrCorrupt, w, h)
	}
	cw, ch := (w+1)/2, (h+1)/2
	if !planeCovers(len(y), yStride, 2*w, h) || !planeCovers(len(uv), uvStride, 4*cw, ch) {
		return nil, fmt.Errorf("%w: P010 planes too small for %dx%d", video.ErrCorrupt, w, h)
	}
	f, err := NewFrame16(w, h, 10, pts)
	if err != nil {
		return nil, err
	}
	for r := 0; r < h; r++ {
		src := y[r*yStride : r*yStride+2*w]
		dst := f.Y16[r*w : r*w+w]
		for i := range dst {
			dst[i] = (uint16(src[2*i]) | uint16(src[2*i+1])<<8) >> 6
		}
	}
	for r := 0; r < ch; r++ {
		src := uv[r*uvStride : r*uvStride+4*cw]
		du := f.U16[r*cw : r*cw+cw]
		dv := f.V16[r*cw : r*cw+cw]
		for i := range du {
			du[i] = (uint16(src[4*i]) | uint16(src[4*i+1])<<8) >> 6
			dv[i] = (uint16(src[4*i+2]) | uint16(src[4*i+3])<<8) >> 6
		}
	}
	return f, nil
}
