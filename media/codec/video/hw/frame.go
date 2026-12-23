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
func FrameFromNV12(y []byte, yStride int, uv []byte, uvStride int, w, h int, pts time.Duration) (*video.Frame, error) {
	cw, ch := (w+1)/2, (h+1)/2
	if w <= 0 || h <= 0 || yStride < w || uvStride < 2*cw ||
		len(y) < (h-1)*yStride+w || len(uv) < (ch-1)*uvStride+2*cw {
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
	cw, ch := (w+1)/2, (h+1)/2
	if w <= 0 || h <= 0 || yStride < w || uvStride < cw ||
		len(y) < (h-1)*yStride+w || len(u) < (ch-1)*uvStride+cw || len(v) < (ch-1)*uvStride+cw {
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
