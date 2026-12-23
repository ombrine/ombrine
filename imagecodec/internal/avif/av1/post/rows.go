package post

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// Rows runs the filters of Apply band by band, so that a decoder can
// filter the top of a frame while it still reconstructs the bottom. The
// result is identical to Apply's. Frames with superres are not supported
// (NewRows fails; use Apply).
//
// A band is 64 luma rows (16 mode info rows, one 64x64 superblock row);
// the last one may be shorter. Planes are independent except that CDEF
// of every plane uses the directions computed from luma. The calls and
// what must have completed before each (the caller schedules them; calls
// whose prerequisites are met may run concurrently, each on its own
// worker index w < workers):
//
//	LoopFilterV(b, p):     bands b and b+1 reconstructed (prediction of
//	                       band b+1 reads the unfiltered last row of b).
//	LoopFilterH(b, p):     LoopFilterV(b-1, p) and LoopFilterV(b, p).
//	CdefDirections(w, b):  LoopFilterH(b, 0) and LoopFilterH(b+1, 0).
//	Cdef(w, b, p):         CdefDirections(b), LoopFilterH(b, p) and
//	                       LoopFilterH(b+1, p).
//	Restore(w, s, p):      Cdef(s-1, p) and Cdef(s, p), for those that
//	                       exist (loop restoration stripe s covers luma
//	                       rows 64s-8 .. 64s+55).
//
// Why this is exact: vertical edges of a band only touch the band's rows;
// horizontal edges of band b touch rows of b and up to 7 rows above it,
// and never interact with those of another band (see loopFilterFrame).
// LoopFilterH(b) finishes the rows around boundary b, so it saves the CDEF
// snapshot of boundary b (the two rows on each side, read unfiltered by
// the CDEF of both bands) and the loop restoration lines of stripe
// boundary b+1 (deblocked rows 64b+54 .. 64b+57, inside band b and not
// touched by later edges) before any CDEF can write them. CDEF of band b
// reads its own rows plus the snapshots; restoration stripe s reads only
// CDEF output inside the stripe plus the saved lines, and writes only its
// own rows, which no later CDEF reads.
type Rows struct {
	f          *Frame
	NumBands   int
	NumStripes int
	cache      *Cache
	lf         loopFilter
	lfOn       bool
	lfPlanes   [3]int
	nlf        int
	cdefOn     bool
	snaps      [3]*cdefSnap
	lines      [3]*lrLines
	lrOn       bool
}

// NewRows validates f and prepares band filtering for up to workers
// concurrent calls.
func NewRows(f *Frame, workers int) (*Rows, error) {
	if err := f.validate(); err != nil {
		return nil, err
	}
	if f.UseSuperres {
		return nil, errf("post: band filtering does not support superres")
	}
	workers = max(workers, 1)
	cache := f.Cache
	if cache == nil {
		cache = &Cache{}
	}
	r := &Rows{f: f, cache: cache, NumBands: (f.MiRows + 15) / 16}
	if f.LoopFilterLevel[0] != 0 || f.LoopFilterLevel[1] != 0 {
		r.lfOn = true
		r.lf.init(f)
		for plane := 0; plane < f.NumPlanes; plane++ {
			if plane == 0 || f.LoopFilterLevel[1+plane] != 0 {
				r.lfPlanes[r.nlf] = plane
				r.nlf++
			}
		}
	}
	if f.CdefEnabled {
		r.cdefOn = true
		c := cache.cdefWorker(0)
		c.setup(f, cache)
		for i := 1; i < workers; i++ {
			w := cache.cdefWorker(i)
			w.f, w.blocks, w.bw, w.bh, w.lutR = f, c.blocks, c.bw, c.bh, c.lutR
			w.setLutR()
		}
		nb := (c.bh + cdefBandRows - 1) / cdefBandRows
		for p := 0; p < f.NumPlanes; p++ {
			c.newSnap(p, nb, &cache.snaps[p])
			r.snaps[p] = &cache.snaps[p]
		}
	}
	if f.usesLr() {
		r.lrOn = true
		for len(cache.lrWorkers) < workers {
			cache.lrWorkers = append(cache.lrWorkers, [3]*lrPlane{})
		}
		for p := 0; p < f.NumPlanes; p++ {
			if f.FrameRestorationType[p] == RESTORE_NONE {
				continue
			}
			r.lines[p] = newLrLines(f, p, &cache.lrLines[p])
			tmpl := newLrPlane(f, p, f.CurrFrame[p], f.Stride[p])
			r.NumStripes = max(r.NumStripes, tmpl.numStripes())
			for i := 0; i < workers; i++ {
				old := cache.lrWorkers[i][p]
				lp := *tmpl
				if old != nil {
					// Keep the grown scratch buffers.
					lp.buf, lp.inter = old.buf, old.inter
					lp.a0, lp.b0, lp.a1, lp.b1 = old.a0, old.b0, old.a1, old.b1
					lp.flt0, lp.flt1, lp.colA, lp.colB = old.flt0, old.flt1, old.colA, old.colB
				} else {
					old = &lrPlane{}
					cache.lrWorkers[i][p] = old
				}
				*old = lp
			}
		}
	}
	return r, nil
}

// LoopFilterV filters the vertical edges of band b in plane p.
func (r *Rows) LoopFilterV(b, p int) {
	if !r.lfOn || !r.lfPlane(p) {
		return
	}
	r.lf.planePass(p, 0, b*16, min(r.f.MiRows, b*16+16))
}

func (r *Rows) lfPlane(p int) bool {
	for _, q := range r.lfPlanes[:r.nlf] {
		if q == p {
			return true
		}
	}
	return false
}

// LoopFilterH filters the horizontal edges of band b in plane p and saves
// the rows later stages read unfiltered.
func (r *Rows) LoopFilterH(b, p int) {
	f := r.f
	if r.lfOn && r.lfPlane(p) {
		r.lf.planePass(p, 1, b*16, min(f.MiRows, b*16+16))
	}
	if r.cdefOn && b >= 1 {
		r.cache.cdefs[0].snapBoundary(p, b, r.snaps[p])
	}
	if r.lrOn {
		if l := r.lines[p]; l != nil && b+1 <= l.n {
			l.save(f, p, b+1)
		}
	}
}

// CdefDirections computes the CDEF block states (directions) of band b
// from the deblocked luma (worker w); it needs LoopFilterH(b, 0) and
// LoopFilterH(b+1, 0), and must precede Cdef(w, b, p) for every plane.
func (r *Rows) CdefDirections(w, b int) {
	if !r.cdefOn {
		return
	}
	c := r.cache.cdefs[w]
	c.initBand(b)
}

// Cdef runs CDEF on band b of plane p (worker w): it needs
// CdefDirections(b), LoopFilterH(b, p) and LoopFilterH(b+1, p).
func (r *Rows) Cdef(w, b, p int) {
	if !r.cdefOn {
		return
	}
	c := r.cache.cdefs[w]
	br0, br1 := b*cdefBandRows, min(c.bh, (b+1)*cdefBandRows)
	c.plane(p, br0, br1, r.snaps[p])
}

// Restore runs loop restoration on stripe s of plane p (worker w): it
// needs Cdef(s-1, p) and Cdef(s, p), for those that exist.
func (r *Rows) Restore(w, s, p int) {
	if !r.lrOn || r.lines[p] == nil {
		return
	}
	lp := r.cache.lrWorkers[w][p]
	if lp == nil || s >= lp.numStripes() || !lp.stripeActive(s) {
		return
	}
	lp.stripe(s, r.lines[p])
}

// Planes returns the filtered planes (CurrFrame, filtered in place).
func (r *Rows) Planes() (planes [3][]uint16, strides [3]int) {
	for p := 0; p < r.f.NumPlanes; p++ {
		planes[p], strides[p] = r.f.CurrFrame[p], r.f.Stride[p]
	}
	return planes, strides
}

// NumPlanes returns the number of planes of the frame.
func (r *Rows) NumPlanes() int { return r.f.NumPlanes }
