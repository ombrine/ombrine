package gfx

import (
	"image"
	"sync"

	"browser/internal/scratch"
)

// Pixel buffer pool for short-lived offscreen images (layers, shadow
// temporaries, text run masks): painting a page pushes and pops many
// layers per frame, and allocating them fresh made the garbage collector
// a large share of paint time. internal/scratch keeps them across GC
// cycles (a sync.Pool lost most of them at every cycle).
var pixPool = scratch.New[uint8](128<<20, 8)

// accPool holds the rasterizer's coverage accumulators (raster.go): a
// canvas made for one band or layer otherwise allocated its own.
var accPool = scratch.New[float32](16<<20, 16)

// getPix returns a zeroed buffer of length n.
func getPix(n int) []uint8 { return pixPool.Get(n) }

// putPix returns a buffer obtained from getPix (nothing may use it after).
func putPix(b []uint8) { pixPool.Put(b) }

// TempAlpha returns a zeroed alpha mask on r from the pixel pool, for a
// mask built only to be drawn on c (FillMask); hand it to ReleaseTemp
// once drawn.
func (c *Canvas) TempAlpha(r image.Rectangle) *image.Alpha {
	if r.Empty() {
		return &image.Alpha{Rect: r}
	}
	return &image.Alpha{Pix: getPix(r.Dx() * r.Dy()), Stride: r.Dx(), Rect: r}
}

// ReleaseTemp returns a TempAlpha mask to the pool when nothing can read
// it any more: at once in direct mode, after the recorded operations ran
// on a recording canvas (Flush), never for a vector sink (which may keep
// it).
func (c *Canvas) ReleaseTemp(m *image.Alpha) {
	switch {
	case m == nil || c.vec != nil:
	case c.rec != nil:
		c.rec.temps = append(c.rec.temps, m.Pix)
	default:
		putPix(m.Pix)
	}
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
	stack            []state // the replaying canvas' Save stack
}

var scratchPool = sync.Pool{New: func() any { return new(canvasScratch) }}

func (c *Canvas) borrowScratch() *canvasScratch {
	s := scratchPool.Get().(*canvasScratch)
	c.ras, c.mbuf, c.sbuf, c.zbuf = s.ras, s.mbuf, s.sbuf, s.zbuf
	c.ras.stop = nil
	c.stack = append(s.stack[:0], c.stack...)
	return s
}

func (c *Canvas) returnScratch(s *canvasScratch) {
	s.ras, s.mbuf, s.sbuf, s.zbuf = c.ras, c.mbuf, c.sbuf, c.zbuf
	if cap(c.stack) <= maxSaveDepth {
		clear(c.stack[:cap(c.stack)]) // (clip regions)
		s.stack = c.stack[:0]
	}
	c.stack = nil
	s.ras.lines = s.ras.lines[:0]
	s.ras.stop = nil
	scratchPool.Put(s)
}
