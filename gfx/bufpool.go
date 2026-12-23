package gfx

import (
	"image"
	"math/bits"
	"sync"
)

// Pixel buffer pool for short-lived offscreen images (layers, shadow
// temporaries): painting a page pushes and pops many layers per frame, and
// allocating them fresh made the garbage collector a large share of paint
// time. Buffers are grouped by power-of-two capacity.

const (
	poolMinShift = 12 // 4 KiB
	poolMaxShift = 26 // 64 MiB; larger buffers are not pooled
)

var pixPools [poolMaxShift + 1]sync.Pool

// getPix returns a zeroed buffer of length n.
func getPix(n int) []uint8 {
	if n <= 0 {
		return nil
	}
	k := max(bits.Len(uint(n-1)), poolMinShift)
	if k > poolMaxShift {
		return make([]uint8, n)
	}
	if v, ok := pixPools[k].Get().(*[]uint8); ok {
		b := (*v)[:n]
		clear(b)
		return b
	}
	return make([]uint8, n, 1<<k)
}

// putPix returns a buffer obtained from getPix (nothing may use it after).
func putPix(b []uint8) {
	c := cap(b)
	if c < 1<<poolMinShift || c > 1<<poolMaxShift || c&(c-1) != 0 {
		return
	}
	k := bits.Len(uint(c - 1))
	b = b[:c]
	pixPools[k].Put(&b)
}

// newPooledRGBA is image.NewRGBA with a pooled buffer (release with
// putPix(img.Pix)).
func newPooledRGBA(r image.Rectangle) *image.RGBA {
	w, h := r.Dx(), r.Dy()
	if w <= 0 || h <= 0 {
		return image.NewRGBA(r)
	}
	return &image.RGBA{Pix: getPix(4 * w * h), Stride: 4 * w, Rect: r}
}

// canvasScratch holds a canvas' reusable work buffers (stripe canvases of
// a parallel Flush borrow them).
type canvasScratch struct {
	ras              rasterizer
	mbuf, sbuf, zbuf []uint8
}

var scratchPool = sync.Pool{New: func() any { return new(canvasScratch) }}

func (c *Canvas) borrowScratch() *canvasScratch {
	s := scratchPool.Get().(*canvasScratch)
	c.ras, c.mbuf, c.sbuf, c.zbuf = s.ras, s.mbuf, s.sbuf, s.zbuf
	c.ras.stop = nil
	return s
}

func (c *Canvas) returnScratch(s *canvasScratch) {
	s.ras, s.mbuf, s.sbuf, s.zbuf = c.ras, c.mbuf, c.sbuf, c.zbuf
	s.ras.lines = s.ras.lines[:0]
	s.ras.stop = nil
	scratchPool.Put(s)
}
