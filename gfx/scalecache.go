package gfx

import (
	"image"
	"math"
	"sync/atomic"

	"browser/internal/geom"
)

// Scaled-image cache.
//
// DrawImage resamples its source (bilinear or bicubic, after any mipmap
// reduction) for every device pixel it covers, on every paint. A page
// that repaints (animations, hover, damage) redraws the same photos at the
// same device size and position again and again. When the canvas' MipCache
// also implements ScaledCache, DrawImage keeps the resampled pixels of such
// draws and copies them on the next identical draw.
//
// Pixels stay identical: an entry holds, per device row, exactly what the
// pattern shader produced for that row's span, and it is only used for a
// draw with the same source, source and destination rectangles, transform,
// filter and span columns (the shader steps along a row from the span's
// first pixel, so its output depends on where the span starts). Rows are
// filled lazily as draws paint them, so the stripes of a parallel Flush
// (disjoint rows) fill one entry concurrently.

// ScaledCache is implemented by a MipCache that also keeps resampled
// images. The same cacheability rules apply as for reductions (a key
// names its source by pointer and pixel buffer).
type ScaledCache interface {
	// LoadScaled returns the entry for key. cacheable reports whether
	// key's source may be cached at all.
	LoadScaled(key ScaledKey) (s *Scaled, cacheable bool)
	// StoreScaled offers a new (still empty) entry; the cache may keep it
	// or not.
	StoreScaled(key ScaledKey, s *Scaled)
}

// ScaledKey identifies a resampled draw: source image (pointer and pixel
// buffer), the DrawImage source and destination rectangles, the canvas
// transform, the filter, and the device columns [X0, X0+W) and rows
// [Y0, Y1) of the drawn span.
type ScaledKey struct {
	Src     *image.RGBA
	Pix     *uint8
	SrcRect geom.Rect
	DstRect geom.Rect
	CTM     geom.Matrix
	Filter  Filter
	X0, W   int
	Y0, Y1  int
	Clamp   bool
}

// Scaled is a cache entry: resampled premultiplied pixels for the rows of
// its key, filled as draws paint them. It is safe for concurrent use by
// draws painting disjoint rows.
type Scaled struct {
	w, y0 int
	pix   []uint8
	state []atomic.Uint32 // per row: 0 empty, 1 being filled, 2 filled
}

// scaledTallRows lets entries too large for a draw's whole height cover
// the rows inside the clip (a variable for comparisons).
var scaledTallRows = true

// maxScaledBytes bounds one entry.
const maxScaledBytes = 16 << 20

// Bytes returns the memory an entry for k holds (what Scaled.Bytes will
// report), so that a cache can decide before allocating it.
func (k ScaledKey) Bytes() int64 {
	rows := int64(max(k.Y1-k.Y0, 0))
	return 4*int64(max(k.W, 0))*rows + 4*rows
}

func newScaled(k ScaledKey) *Scaled {
	return &Scaled{w: k.W, y0: k.Y0, pix: make([]uint8, 4*k.W*(k.Y1-k.Y0)), state: make([]atomic.Uint32, k.Y1-k.Y0)}
}

// Bytes returns the memory held by s.
func (s *Scaled) Bytes() int64 {
	if s == nil {
		return 0
	}
	return int64(len(s.pix)) + 4*int64(len(s.state))
}

// scaledShader serves rows from a Scaled entry, computing (and storing)
// the rows it does not hold yet with the draw's own shader.
type scaledShader struct {
	ent *Scaled
	sh  shader
	x0  int
}

func (s *scaledShader) shade(x, y, n int, dst []uint8) {
	e := s.ent
	r := y - e.y0
	if x != s.x0 || n != e.w || r < 0 || r >= len(e.state) {
		s.sh.shade(x, y, n, dst)
		return
	}
	row := e.pix[4*e.w*r : 4*e.w*(r+1)]
	st := &e.state[r]
	if st.Load() == 2 {
		copy(dst[:4*n], row)
		return
	}
	s.sh.shade(x, y, n, dst)
	if st.CompareAndSwap(0, 1) {
		copy(row, dst[:4*n])
		st.Store(2)
	}
}

// finiteKeyRect and finiteMatrix report whether floats are usable in a
// map key (NaN never compares equal: such an entry could not be found or
// deleted again).
func finiteKeyRect(r geom.Rect) bool { return finitePt(r.Min) && finitePt(r.Max) }

func finiteMatrix(m geom.Matrix) bool {
	for _, v := range [6]float64{m.A, m.B, m.C, m.D, m.E, m.F} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}

// drawScaledCached paints the DrawImage pattern pat over user rect ur
// through the scaled cache. It reports false when the cache does not
// apply (the caller then fills ur with pat as usual).
func (c *Canvas) drawScaledCached(src *image.RGBA, srcRect, dstRect geom.Rect, f Filter, pat *Pattern, ur geom.Rect) bool {
	if c.mips == nil || f == FilterNearest || pat.windowed || c.rec != nil {
		return false
	}
	sc, ok := c.mips.(ScaledCache)
	if !ok {
		return false
	}
	m := c.st.ctm
	if m.B != 0 || m.C != 0 || c.st.shadow.active() || c.st.op.Unbounded() || len(src.Pix) == 0 {
		return false
	}
	if !finiteKeyRect(srcRect) || !finiteKeyRect(dstRect) || !finiteMatrix(m) {
		return false
	}
	// what FillRect(ur, pat) does for an axis-aligned transform
	cv, ok := c.rectCoverage(m.TransformRect(ur))
	if !ok {
		return false
	}
	box := cv.bounds.Intersect(c.clipBox())
	if box.Empty() {
		return false
	}
	k := ScaledKey{Src: src, Pix: &src.Pix[0], SrcRect: srcRect, DstRect: dstRect, CTM: m, Filter: f,
		X0: box.Min.X, W: box.Dx(), Y0: cv.bounds.Min.Y, Y1: cv.bounds.Max.Y, Clamp: pat.clampEdges}
	if int64(k.W)*int64(k.Y1-k.Y0)*4 > maxScaledBytes {
		// an image much taller than what is painted (a page-high
		// background, stretched): an entry for the rows inside the clip
		// (the stripes of a parallel Flush and the bands of a tile cache
		// then have entries of their own, stable from frame to frame)
		k.Y0, k.Y1 = box.Min.Y, box.Max.Y
		if !scaledTallRows || int64(k.W)*int64(k.Y1-k.Y0)*4 > maxScaledBytes {
			return false
		}
	}
	_, sh, solid := resolvePaint(pat, m)
	if solid || sh == nil {
		return false
	}
	ent, cacheable := sc.LoadScaled(k)
	if !cacheable {
		return false
	}
	if ent == nil {
		ent = newScaled(k)
		sc.StoreScaled(k, ent)
	}
	c.paintDirect(cv, premul{}, &scaledShader{ent: ent, sh: sh, x0: k.X0}, c.alpha8(), c.st.op)
	return true
}

// LoadScaled and StoreScaled forward to the shared cache when it keeps
// resampled images (stripes of a parallel Flush).
func (s *syncMips) LoadScaled(k ScaledKey) (*Scaled, bool) {
	sc, ok := s.mc.(ScaledCache)
	if !ok {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused[k] {
		return nil, false
	}
	ent, cacheable := sc.LoadScaled(k)
	if cacheable && ent == nil {
		// one entry per key for all stripes: create and offer it here
		ent = newScaled(k)
		sc.StoreScaled(k, ent)
		if got, _ := sc.LoadScaled(k); got != ent {
			// not kept: each stripe would allocate its own whole entry;
			// they draw through the plain shader instead
			s.refuse(k)
			return nil, false
		}
	}
	return ent, cacheable
}

func (s *syncMips) StoreScaled(k ScaledKey, e *Scaled) {}
