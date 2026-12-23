package post

import (
	"sync/atomic"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// CDEF process (spec 7.15).
//
// CDEF reads the deblocked frame and writes CdefFrame. Instead of a second
// full frame, each plane is filtered in place one row of 8x8 (luma) blocks
// at a time: the band of rows a block row reads (the row itself, two rows
// above and two below, with unavailable samples marked) is first copied into
// a padded int16 buffer, then each filtered block reads from that buffer and
// writes to the frame. The two rows above a band are the unfiltered last rows
// of the previous band, kept from the previous buffer.

// cdefUnavail marks samples outside the CDEF filter region in the band
// buffer. It is the smallest int16: as a signed value it never wins a max,
// as an unsigned one (0x8000) it never wins a min, and the difference to any
// real sample is so large that constrain() returns 0 for it, which is
// exactly how the specification skips unavailable taps (CdefAvailable == 0).
const cdefUnavail = -32768

// cdefBlock is the per 8x8 luma block CDEF state shared by the planes.
type cdefBlock struct {
	idx int8  // cdef_idx, or -1 when the block is not filtered (incl. skip)
	dir uint8 // yDir
	vr  int32 // var
}

type cdef struct {
	f       *Frame
	blocks  []cdefBlock // (MiRows/2) x (MiCols/2)
	bw, bh  int         // 8x8 block grid size
	band    []int16
	luts    map[int]*cdefLut
	lutKeyR int // lutR the cached tables were built for
	lastKey [2]int
	lastLut [2]*cdefLut
	lutR    int // 2^BitDepth - 1
}

// cdefBandRows is the height in 8x8 block rows of the bands CDEF is split
// into for parallel filtering.
const cdefBandRows = 8

func cdefFrame(f *Frame) {
	cache := f.Cache
	if cache == nil {
		cache = &Cache{}
	}
	c := cache.cdefWorker(0)
	if !c.init(f, cache) {
		return
	}
	nb := (c.bh + cdefBandRows - 1) / cdefBandRows
	nw := workerCount(f.Threads, f.NumPlanes*nb)
	if nw == 1 {
		for p := 0; p < f.NumPlanes; p++ {
			c.plane(p, 0, c.bh, nil)
		}
		return
	}
	// Each band reads the two unfiltered rows above it and the two below
	// it, which belong to neighbouring bands filtered concurrently: save
	// them first.
	var snaps [3]*cdefSnap
	for p := 0; p < f.NumPlanes; p++ {
		snaps[p] = c.snapshot(p, nb, &cache.snaps[p])
	}
	ws := make([]*cdef, nw)
	ws[0] = c
	for i := 1; i < nw; i++ {
		w := cache.cdefWorker(i)
		w.f, w.blocks, w.bw, w.bh, w.lutR = f, c.blocks, c.bw, c.bh, c.lutR
		w.setLutR()
		ws[i] = w
	}
	forEach(f.Threads, f.NumPlanes*nb, func(w, i int) {
		p, b := i/nb, i%nb
		ws[w].plane(p, b*cdefBandRows, min(c.bh, (b+1)*cdefBandRows), snaps[p])
	})
}

// Cache keeps buffers and tables of the filters between Apply calls of
// one decoder (Frame.Cache). It must not be used by concurrent Apply
// calls.
type Cache struct {
	cdefs  []*cdef
	snaps  [3]cdefSnap
	blocks []cdefBlock
	// Band filtering (Rows): saved loop restoration lines and per-worker
	// restoration state.
	lrLines   [3]lrLines
	lrWorkers [][3]*lrPlane
}

func (c *Cache) cdefWorker(i int) *cdef {
	for len(c.cdefs) <= i {
		c.cdefs = append(c.cdefs, &cdef{})
	}
	return c.cdefs[i]
}

// setLutR drops the cached constrain tables when the bit depth changed
// (and bounds their number).
func (c *cdef) setLutR() {
	if c.lutKeyR != c.lutR || len(c.luts) > 64 {
		c.luts = nil
		c.lastLut = [2]*cdefLut{}
		c.lutKeyR = c.lutR
	}
}

// cdefSnap holds, for each band boundary k (block row k*cdefBandRows) of a
// plane, the deblocked rows y0-2, y0-1, y0, y0+1 around its first plane
// row y0.
type cdefSnap struct {
	w    int
	rows []uint16
}

func (s *cdefSnap) row(k, i int) []uint16 {
	o := ((k-1)*4 + i) * s.w
	return s.rows[o : o+s.w]
}

func (c *cdef) snapshot(p, nb int, s *cdefSnap) *cdefSnap {
	c.newSnap(p, nb, s)
	for k := 1; k < nb; k++ {
		c.snapBoundary(p, k, s)
	}
	return s
}

// newSnap sizes s for the nb-1 band boundaries of plane p.
func (c *cdef) newSnap(p, nb int, s *cdefSnap) {
	f := c.f
	subX, subY := f.planeSub(p)
	pw, _ := PlaneLayout(f.MiRows, f.MiCols, subX, subY, p)
	s.w = pw
	s.rows = reuse(s.rows, max(nb-1, 0)*4*pw)
}

// snapBoundary saves the deblocked rows around band boundary k of plane p.
func (c *cdef) snapBoundary(p, k int, s *cdefSnap) {
	f := c.f
	subX, subY := f.planeSub(p)
	pw, ph := PlaneLayout(f.MiRows, f.MiCols, subX, subY, p)
	h8 := 8 >> subY
	buf := f.CurrFrame[p]
	stride := f.Stride[p]
	y0 := k * cdefBandRows * h8
	for i := 0; i < 4; i++ {
		y := min(y0-2+i, ph-1)
		copy(s.row(k, i), buf[y*stride:y*stride+pw])
	}
}

// init computes, for every 8x8 block, whether it is filtered and its
// direction and variance (CDEF direction process 7.15.2, run on the
// deblocked luma before any plane is filtered). It returns false when no
// block needs filtering.
func (c *cdef) init(f *Frame, cache *Cache) bool {
	c.setup(f, cache)
	var anyBlock atomic.Bool
	nb := (c.bh + cdefBandRows - 1) / cdefBandRows
	forEach(f.Threads, nb, func(_, band int) {
		if c.initBand(band) {
			anyBlock.Store(true)
		}
	})
	return anyBlock.Load()
}

// setup sizes the shared block array for f.
func (c *cdef) setup(f *Frame, cache *Cache) {
	c.f = f
	c.lutR = (1 << f.BitDepth) - 1
	c.setLutR()
	c.bw, c.bh = f.MiCols>>1, f.MiRows>>1
	cache.blocks = reuse(cache.blocks, c.bw*c.bh)
	c.blocks = cache.blocks
}

// initBand computes the block states of band (cdefBandRows rows of 8x8
// blocks) from the deblocked luma; it reports whether one is filtered.
func (c *cdef) initBand(band int) bool {
	f := c.f
	cdefCols := CdefCols(f.MiCols)
	nIdx := 1 << f.CdefBits
	luma := f.CurrFrame[0]
	stride := f.Stride[0]
	anyBand := false
	for br := band * cdefBandRows; br < min(c.bh, (band+1)*cdefBandRows); br++ {
		r := br * 2
		for bc := 0; bc < c.bw; bc++ {
			cc := bc * 2
			b := &c.blocks[br*c.bw+bc]
			*b = cdefBlock{idx: -1}
			idx := int(f.CdefIdx[(r>>4)*cdefCols+(cc>>4)])
			if idx < 0 || idx >= nIdx {
				continue
			}
			mi := r*f.MiCols + cc
			if f.Skips[mi] != 0 && f.Skips[mi+f.MiCols] != 0 && f.Skips[mi+1] != 0 && f.Skips[mi+f.MiCols+1] != 0 {
				continue
			}
			yPri := f.CdefYPriStrength[idx]
			ySec := f.CdefYSecStrength[idx]
			uvPri, uvSec := 0, 0
			if f.NumPlanes > 1 {
				uvPri, uvSec = f.CdefUVPriStrength[idx], f.CdefUVSecStrength[idx]
			}
			if yPri == 0 && ySec == 0 && uvPri == 0 && uvSec == 0 {
				continue // all filters are the identity
			}
			b.idx = int8(idx)
			anyBand = true
			if yPri != 0 || uvPri != 0 {
				d, v := cdefDirection(luma[(r*MI_SIZE)*stride+cc*MI_SIZE:], stride, f.BitDepth)
				b.dir, b.vr = uint8(d), int32(v)
			}
		}
	}
	return anyBand
}

// cdefDirection is the CDEF direction process (7.15.2) for the 8x8 block
// whose top-left sample is src[0].
func cdefDirection(src []uint16, stride, bitDepth int) (yDir, vr int) {
	var cost [8]int
	var partial [8][15]int
	sh := uint(bitDepth - 8)
	// The spec's per-sample partial[k][...] += x accumulations, regrouped:
	// rows are taken in pairs (2k, 2k+1), and values that land in the same
	// entry (a whole row for partial[2], j/2 pairs for partial[1] and [3],
	// the two rows of a pair for partial[5], [6] and [7], neighbouring
	// columns of the two rows for partial[0] and [4]) are added first.
	for k := 0; k < 4; k++ {
		r0 := src[(2*k)*stride : (2*k)*stride+8]
		r1 := src[(2*k+1)*stride : (2*k+1)*stride+8]
		var x0, x1, y [8]int
		for j := range x0 {
			x0[j] = int(r0[j]>>sh) - 128
			x1[j] = int(r1[j]>>sh) - 128
			y[j] = x0[j] + x1[j]
		}
		partial[2][2*k] = x0[0] + x0[1] + x0[2] + x0[3] + x0[4] + x0[5] + x0[6] + x0[7]
		partial[2][2*k+1] = x1[0] + x1[1] + x1[2] + x1[3] + x1[4] + x1[5] + x1[6] + x1[7]
		for j := 0; j < 8; j++ {
			partial[5][3-k+j] += y[j]
			partial[6][j] += y[j]
			partial[7][k+j] += y[j]
		}
		// partial[0][i+j]: entry 2k+t gets x0[t] + x1[t-1].
		partial[0][2*k] += x0[0]
		for t := 1; t < 8; t++ {
			partial[0][2*k+t] += x0[t] + x1[t-1]
		}
		partial[0][2*k+8] += x1[7]
		// partial[4][7+i-j]: entry 7+2k-t gets x0[t] + x1[t+1].
		partial[4][8+2*k] += x1[0]
		for t := 0; t < 7; t++ {
			partial[4][7+2*k-t] += x0[t] + x1[t+1]
		}
		partial[4][2*k] += x0[7]
		var p0, p1 [4]int
		for m := 0; m < 4; m++ {
			p0[m] = x0[2*m] + x0[2*m+1]
			p1[m] = x1[2*m] + x1[2*m+1]
		}
		// partial[1][i+m]: entry 2k+t gets p0[t] + p1[t-1].
		partial[1][2*k] += p0[0]
		for t := 1; t < 4; t++ {
			partial[1][2*k+t] += p0[t] + p1[t-1]
		}
		partial[1][2*k+4] += p1[3]
		// partial[3][3+i-m]: entry 3+2k-t gets p0[t] + p1[t+1].
		partial[3][4+2*k] += p1[0]
		for t := 0; t < 3; t++ {
			partial[3][3+2*k-t] += p0[t] + p1[t+1]
		}
		partial[3][2*k] += p0[3]
	}
	for i := 0; i < 8; i++ {
		cost[2] += partial[2][i] * partial[2][i]
		cost[6] += partial[6][i] * partial[6][i]
	}
	cost[2] *= Div_Table[8]
	cost[6] *= Div_Table[8]
	for i := 0; i < 7; i++ {
		cost[0] += (partial[0][i]*partial[0][i] + partial[0][14-i]*partial[0][14-i]) * Div_Table[i+1]
		cost[4] += (partial[4][i]*partial[4][i] + partial[4][14-i]*partial[4][14-i]) * Div_Table[i+1]
	}
	cost[0] += partial[0][7] * partial[0][7] * Div_Table[8]
	cost[4] += partial[4][7] * partial[4][7] * Div_Table[8]
	for i := 1; i < 8; i += 2 {
		for j := 0; j < 4+1; j++ {
			cost[i] += partial[i][3+j] * partial[i][3+j]
		}
		cost[i] *= Div_Table[8]
		for j := 0; j < 4-1; j++ {
			cost[i] += (partial[i][j]*partial[i][j] + partial[i][10-j]*partial[i][10-j]) * Div_Table[2*j+2]
		}
	}
	bestCost := 0
	for i := 0; i < 8; i++ {
		if cost[i] > bestCost {
			bestCost = cost[i]
			yDir = i
		}
	}
	vr = (bestCost - cost[(yDir+4)&7]) >> 10
	return yDir, vr
}

// plane runs the CDEF filter process (7.15.3) on every filtered block of
// plane p in block rows [br0, br1). With snap, the rows outside the band
// come from it rather than from the frame.
func (c *cdef) plane(p, br0, br1 int, snap *cdefSnap) {
	f := c.f
	subX, subY := f.planeSub(p)
	pw, ph := PlaneLayout(f.MiRows, f.MiCols, subX, subY, p)
	w8, h8 := 8>>subX, 8>>subY
	buf := f.CurrFrame[p]
	stride := f.Stride[p]
	coeffShift := f.BitDepth - 8
	bs := pw + 4 // band stride: columns -2 .. pw+1
	need := bs * (h8 + 4)
	if cap(c.band) < need+cdefSlack {
		c.band = make([]int16, need+cdefSlack)
	}
	band := c.band[:need+cdefSlack]
	prevValid := false
	y1 := br1 * h8
	for br := br0; br < br1; br++ {
		blocks := c.blocks[br*c.bw : (br+1)*c.bw]
		anyRow := false
		for i := range blocks {
			if blocks[i].idx >= 0 && c.strengths(p, &blocks[i]) {
				anyRow = true
				break
			}
		}
		if !anyRow {
			prevValid = false
			continue
		}
		y0 := br * h8
		// Rows above (band rows 0, 1 = plane rows y0-2, y0-1).
		if br == 0 {
			fillUnavail(band[:2*bs])
		} else if prevValid {
			copy(band[:2*bs], band[h8*bs:(h8+2)*bs])
		} else if br == br0 && snap != nil {
			k := br0 / cdefBandRows
			c.loadRow(band[0:bs], snap.row(k, 0), pw)
			c.loadRow(band[bs:2*bs], snap.row(k, 1), pw)
		} else {
			c.loadRow(band[0:bs], buf[(y0-2)*stride:], pw)
			c.loadRow(band[bs:2*bs], buf[(y0-1)*stride:], pw)
		}
		// The block row itself and the two rows below.
		for k := 2; k < h8+4; k++ {
			y := y0 + k - 2
			dst := band[k*bs : (k+1)*bs]
			if y >= ph {
				fillUnavail(dst)
				continue
			}
			if snap != nil && y >= y1 {
				c.loadRow(dst, snap.row(br1/cdefBandRows, 2+y-y1), pw)
				continue
			}
			c.loadRow(dst, buf[y*stride:], pw)
		}
		prevValid = true
		for bc := range blocks {
			b := &blocks[bc]
			if b.idx < 0 {
				continue
			}
			priStr, secStr, damping, dir := c.params(p, b, coeffShift, subX, subY)
			if priStr == 0 && secStr == 0 {
				continue
			}
			x0 := bc * w8
			c.filterBlock(buf[y0*stride+x0:], stride, band, 2*bs+2+x0, bs, w8, h8,
				priStr, secStr, damping, coeffShift, dir,
				br == 0 || br == c.bh-1 || bc == 0 || bc == c.bw-1)
		}
	}
}

// strengths reports whether plane p of block b has a non-zero strength.
func (c *cdef) strengths(p int, b *cdefBlock) bool {
	f := c.f
	if p == 0 {
		return f.CdefYPriStrength[b.idx] != 0 || f.CdefYSecStrength[b.idx] != 0
	}
	return f.CdefUVPriStrength[b.idx] != 0 || f.CdefUVSecStrength[b.idx] != 0
}

// params derives priStr, secStr, damping and dir of the CDEF block process
// (7.15.1) for plane p.
func (c *cdef) params(p int, b *cdefBlock, coeffShift, subX, subY int) (priStr, secStr, damping, dir int) {
	f := c.f
	idx := b.idx
	if p == 0 {
		priStr = f.CdefYPriStrength[idx] << coeffShift
		secStr = f.CdefYSecStrength[idx] << coeffShift
		if priStr != 0 {
			dir = int(b.dir)
		}
		vr := int(b.vr)
		varStr := 0
		if vr>>6 != 0 {
			varStr = min(floorLog2(vr>>6), 12)
		}
		if vr != 0 {
			priStr = (priStr*(4+varStr) + 8) >> 4
		} else {
			priStr = 0
		}
		damping = f.CdefDamping + coeffShift
		return
	}
	priStr = f.CdefUVPriStrength[idx] << coeffShift
	secStr = f.CdefUVSecStrength[idx] << coeffShift
	if priStr != 0 {
		dir = Cdef_Uv_Dir[subX][subY][b.dir&7]
	}
	damping = f.CdefDamping + coeffShift - 1
	return
}

func fillUnavail(b []int16) {
	for i := range b {
		b[i] = cdefUnavail
	}
}

// loadRow fills one band row: two unavailable samples, pw samples of src,
// two unavailable samples.
func (c *cdef) loadRow(dst []int16, src []uint16, pw int) {
	dst[0], dst[1] = cdefUnavail, cdefUnavail
	d := dst[2 : 2+pw]
	s := src[:pw]
	for i := range d {
		d[i] = int16(s[i])
	}
	dst[pw+2], dst[pw+3] = cdefUnavail, cdefUnavail
}

// intBits is the width of int (32 or 64).
const intBits = 32 << (^uint(0) >> 63)

// constrain is the constrain function of the CDEF filter process, written
// without branches. A zero threshold yields 0 (as the specification's
// early return does), provided shift is not negative.
func constrain(diff, threshold, shift int) int {
	sgn := diff >> (intBits - 1)
	ad := (diff ^ sgn) - sgn
	v := min(max(threshold-(ad>>uint(shift)), 0), ad)
	return (v ^ sgn) - sgn
}

// filterBlock filters one w x h block (w, h <= 8): dst is the frame at the
// block's top-left sample, src the band buffer whose index o is the same
// sample (unfiltered); the band holds two samples of margin on every side.
// edge must be set when any of those margin samples may be unavailable
// (blocks on the frame border).
//
// constrain() is looked up in per-strength tables indexed by the sample
// difference plus R = 2^BitDepth - 1. Unavailable samples hold cdefUnavail:
// on the edge path their index falls outside 0..2R and they are skipped, so
// they contribute nothing (CdefAvailable == 0); the signed max ignores them
// and so does the unsigned min.
//
// With only primary or only secondary taps the tap weights sum to 12/16, so
// the result provably stays between the smallest and largest tap and the
// final Clip3 of the specification cannot change it; it is only evaluated
// when both strengths are non-zero. Cdef_Sec_Taps is {2, 1} for both rows.
func (c *cdef) filterBlock(dst []uint16, dstStride int, src []int16, o, srcStride, w, h,
	priStr, secStr, damping, coeffShift, dir int, edge bool) {
	if w > 8 || h > 8 || o < 2*srcStride+2 || len(src) < o+(h+1)*srcStride+w+2 || len(dst) < (h-1)*dstStride+w {
		return // cannot happen with the band layout
	}
	win := src[o-2*srcStride-2 : o+(h+1)*srcStride+w+2]
	pt := &Cdef_Pri_Taps[(priStr>>uint(coeffShift))&1]
	pt0, pt1 := pt[0], pt[1]
	pl, sl := &cdefZeroLut, &cdefZeroLut
	if priStr != 0 {
		pl = c.lut(0, priStr, max(0, damping-floorLog2(priStr)))
	}
	if secStr != 0 {
		sl = c.lut(1, secStr, max(0, damping-floorLog2(secStr)))
	}
	lutR := c.lutR
	lim := uint(2 * lutR)
	off := func(d, k int) int { return Cdef_Directions[d&7][k][0]*srcStride + Cdef_Directions[d&7][k][1] }
	p0, p1 := off(dir, 0), off(dir, 1)
	s00, s01 := off(dir+2, 0), off(dir+2, 1)
	s10, s11 := off(dir+6, 0), off(dir+6, 1)
	if !edge && len(src) >= o+(h+1)*srcStride+2+cdefSlack {
		taps := [6]int{p0, p1, s00, s01, s10, s11}
		c.filterInner(dst, dstStride, src, o, srcStride, w, h, pl, sl, pt0, pt1, &taps, priStr != 0, secStr != 0)
		return
	}
	for i := 0; i < h; i++ {
		drow := dst[i*dstStride : i*dstStride+w]
		base := (2+i)*srcStride + 2
		if edge {
			switch {
			case secStr == 0:
				for j := range drow {
					pos := base + j
					x := int(win[pos])
					bx := lutR - x
					var t int16
					a, bb := 0, 0
					t = win[(pos + p0)]
					if k := uint(int(t) + bx); k <= lim {
						a += int(pl[k&lutMask])
					}
					t = win[(pos - p0)]
					if k := uint(int(t) + bx); k <= lim {
						a += int(pl[k&lutMask])
					}
					t = win[(pos + p1)]
					if k := uint(int(t) + bx); k <= lim {
						bb += int(pl[k&lutMask])
					}
					t = win[(pos - p1)]
					if k := uint(int(t) + bx); k <= lim {
						bb += int(pl[k&lutMask])
					}
					sum := pt0*a + pt1*bb
					v := x + ((8 + sum + (sum >> (intBits - 1))) >> 4)
					drow[j] = uint16(v)
				}
			case priStr == 0:
				for j := range drow {
					pos := base + j
					x := int(win[pos])
					bx := lutR - x
					var t int16
					c0, c1 := 0, 0
					t = win[(pos + s00)]
					if k := uint(int(t) + bx); k <= lim {
						c0 += int(sl[k&lutMask])
					}
					t = win[(pos - s00)]
					if k := uint(int(t) + bx); k <= lim {
						c0 += int(sl[k&lutMask])
					}
					t = win[(pos + s10)]
					if k := uint(int(t) + bx); k <= lim {
						c0 += int(sl[k&lutMask])
					}
					t = win[(pos - s10)]
					if k := uint(int(t) + bx); k <= lim {
						c0 += int(sl[k&lutMask])
					}
					t = win[(pos + s01)]
					if k := uint(int(t) + bx); k <= lim {
						c1 += int(sl[k&lutMask])
					}
					t = win[(pos - s01)]
					if k := uint(int(t) + bx); k <= lim {
						c1 += int(sl[k&lutMask])
					}
					t = win[(pos + s11)]
					if k := uint(int(t) + bx); k <= lim {
						c1 += int(sl[k&lutMask])
					}
					t = win[(pos - s11)]
					if k := uint(int(t) + bx); k <= lim {
						c1 += int(sl[k&lutMask])
					}
					sum := 2*c0 + c1
					v := x + ((8 + sum + (sum >> (intBits - 1))) >> 4)
					drow[j] = uint16(v)
				}
			default:
				for j := range drow {
					pos := base + j
					x := int(win[pos])
					bx := lutR - x
					var t int16
					a, bb := 0, 0
					c0, c1 := 0, 0
					mx, mn := x, x
					t = win[(pos + p0)]
					if k := uint(int(t) + bx); k <= lim {
						a += int(pl[k&lutMask])
					}
					mx = max(mx, int(t))
					mn = min(mn, int(uint16(t)))
					t = win[(pos - p0)]
					if k := uint(int(t) + bx); k <= lim {
						a += int(pl[k&lutMask])
					}
					mx = max(mx, int(t))
					mn = min(mn, int(uint16(t)))
					t = win[(pos + p1)]
					if k := uint(int(t) + bx); k <= lim {
						bb += int(pl[k&lutMask])
					}
					mx = max(mx, int(t))
					mn = min(mn, int(uint16(t)))
					t = win[(pos - p1)]
					if k := uint(int(t) + bx); k <= lim {
						bb += int(pl[k&lutMask])
					}
					mx = max(mx, int(t))
					mn = min(mn, int(uint16(t)))
					t = win[(pos + s00)]
					if k := uint(int(t) + bx); k <= lim {
						c0 += int(sl[k&lutMask])
					}
					mx = max(mx, int(t))
					mn = min(mn, int(uint16(t)))
					t = win[(pos - s00)]
					if k := uint(int(t) + bx); k <= lim {
						c0 += int(sl[k&lutMask])
					}
					mx = max(mx, int(t))
					mn = min(mn, int(uint16(t)))
					t = win[(pos + s10)]
					if k := uint(int(t) + bx); k <= lim {
						c0 += int(sl[k&lutMask])
					}
					mx = max(mx, int(t))
					mn = min(mn, int(uint16(t)))
					t = win[(pos - s10)]
					if k := uint(int(t) + bx); k <= lim {
						c0 += int(sl[k&lutMask])
					}
					mx = max(mx, int(t))
					mn = min(mn, int(uint16(t)))
					t = win[(pos + s01)]
					if k := uint(int(t) + bx); k <= lim {
						c1 += int(sl[k&lutMask])
					}
					mx = max(mx, int(t))
					mn = min(mn, int(uint16(t)))
					t = win[(pos - s01)]
					if k := uint(int(t) + bx); k <= lim {
						c1 += int(sl[k&lutMask])
					}
					mx = max(mx, int(t))
					mn = min(mn, int(uint16(t)))
					t = win[(pos + s11)]
					if k := uint(int(t) + bx); k <= lim {
						c1 += int(sl[k&lutMask])
					}
					mx = max(mx, int(t))
					mn = min(mn, int(uint16(t)))
					t = win[(pos - s11)]
					if k := uint(int(t) + bx); k <= lim {
						c1 += int(sl[k&lutMask])
					}
					mx = max(mx, int(t))
					mn = min(mn, int(uint16(t)))
					sum := pt0*a + pt1*bb + 2*c0 + c1
					v := x + ((8 + sum + (sum >> (intBits - 1))) >> 4)
					v = min(max(v, mn), mx)
					drow[j] = uint16(v)
				}
			}
		} else {
			switch {
			case secStr == 0:
				for j := range drow {
					pos := base + j
					x := int(win[pos])
					bx := lutR - x
					var t int16
					a, bb := 0, 0
					t = win[(pos + p0)]
					a += int(pl[uint(int(t)+bx)&lutMask])
					t = win[(pos - p0)]
					a += int(pl[uint(int(t)+bx)&lutMask])
					t = win[(pos + p1)]
					bb += int(pl[uint(int(t)+bx)&lutMask])
					t = win[(pos - p1)]
					bb += int(pl[uint(int(t)+bx)&lutMask])
					sum := pt0*a + pt1*bb
					v := x + ((8 + sum + (sum >> (intBits - 1))) >> 4)
					drow[j] = uint16(v)
				}
			case priStr == 0:
				for j := range drow {
					pos := base + j
					x := int(win[pos])
					bx := lutR - x
					var t int16
					c0, c1 := 0, 0
					t = win[(pos + s00)]
					c0 += int(sl[uint(int(t)+bx)&lutMask])
					t = win[(pos - s00)]
					c0 += int(sl[uint(int(t)+bx)&lutMask])
					t = win[(pos + s10)]
					c0 += int(sl[uint(int(t)+bx)&lutMask])
					t = win[(pos - s10)]
					c0 += int(sl[uint(int(t)+bx)&lutMask])
					t = win[(pos + s01)]
					c1 += int(sl[uint(int(t)+bx)&lutMask])
					t = win[(pos - s01)]
					c1 += int(sl[uint(int(t)+bx)&lutMask])
					t = win[(pos + s11)]
					c1 += int(sl[uint(int(t)+bx)&lutMask])
					t = win[(pos - s11)]
					c1 += int(sl[uint(int(t)+bx)&lutMask])
					sum := 2*c0 + c1
					v := x + ((8 + sum + (sum >> (intBits - 1))) >> 4)
					drow[j] = uint16(v)
				}
			default:
				for j := range drow {
					pos := base + j
					x := int(win[pos])
					bx := lutR - x
					var t int16
					a, bb := 0, 0
					c0, c1 := 0, 0
					mx, mn := x, x
					t = win[(pos + p0)]
					a += int(pl[uint(int(t)+bx)&lutMask])
					mx = max(mx, int(t))
					mn = min(mn, int(t))
					t = win[(pos - p0)]
					a += int(pl[uint(int(t)+bx)&lutMask])
					mx = max(mx, int(t))
					mn = min(mn, int(t))
					t = win[(pos + p1)]
					bb += int(pl[uint(int(t)+bx)&lutMask])
					mx = max(mx, int(t))
					mn = min(mn, int(t))
					t = win[(pos - p1)]
					bb += int(pl[uint(int(t)+bx)&lutMask])
					mx = max(mx, int(t))
					mn = min(mn, int(t))
					t = win[(pos + s00)]
					c0 += int(sl[uint(int(t)+bx)&lutMask])
					mx = max(mx, int(t))
					mn = min(mn, int(t))
					t = win[(pos - s00)]
					c0 += int(sl[uint(int(t)+bx)&lutMask])
					mx = max(mx, int(t))
					mn = min(mn, int(t))
					t = win[(pos + s10)]
					c0 += int(sl[uint(int(t)+bx)&lutMask])
					mx = max(mx, int(t))
					mn = min(mn, int(t))
					t = win[(pos - s10)]
					c0 += int(sl[uint(int(t)+bx)&lutMask])
					mx = max(mx, int(t))
					mn = min(mn, int(t))
					t = win[(pos + s01)]
					c1 += int(sl[uint(int(t)+bx)&lutMask])
					mx = max(mx, int(t))
					mn = min(mn, int(t))
					t = win[(pos - s01)]
					c1 += int(sl[uint(int(t)+bx)&lutMask])
					mx = max(mx, int(t))
					mn = min(mn, int(t))
					t = win[(pos + s11)]
					c1 += int(sl[uint(int(t)+bx)&lutMask])
					mx = max(mx, int(t))
					mn = min(mn, int(t))
					t = win[(pos - s11)]
					c1 += int(sl[uint(int(t)+bx)&lutMask])
					mx = max(mx, int(t))
					mn = min(mn, int(t))
					sum := pt0*a + pt1*bb + 2*c0 + c1
					v := x + ((8 + sum + (sum >> (intBits - 1))) >> 4)
					v = min(max(v, mn), mx)
					drow[j] = uint16(v)
				}
			}
		}
	}
}

// cdefSlack is the number of samples past the last band row that the band
// buffer keeps allocated, so that filterInner can view every tap row as an
// 8-sample array even for 4-sample-wide blocks.
const cdefSlack = 8

// filterInner is filterBlock for a block whose margin samples are all
// available (not on the frame border); src must extend at least
// cdefSlack+2 samples past the start of the block's last margin row. Each
// row's tap positions are taken as *[8]int16 views, so the per-sample
// loads need no bounds checks. taps holds the offsets p0, p1, s00, s01,
// s10, s11 (see filterBlock).
func (c *cdef) filterInner(dst []uint16, dstStride int, src []int16, o, srcStride, w, h int,
	pl, sl *cdefLut, pt0, pt1 int, taps *[6]int, pri, sec bool) {
	lutR := c.lutR
	p0, p1, s00, s01, s10, s11 := taps[0], taps[1], taps[2], taps[3], taps[4], taps[5]
	view := func(i int) *[8]int16 { return (*[8]int16)(src[i : i+8]) }
	for i := 0; i < h; i++ {
		drow := dst[i*dstStride : i*dstStride+w]
		base := o + i*srcStride
		cx := view(base)
		switch {
		case !sec:
			a0, a1, b0, b1 := view(base+p0), view(base-p0), view(base+p1), view(base-p1)
			for j := range drow {
				j &= 7
				x := int(cx[j])
				bx := lutR - x
				a := int(pl[uint(int(a0[j])+bx)&lutMask]) + int(pl[uint(int(a1[j])+bx)&lutMask])
				bb := int(pl[uint(int(b0[j])+bx)&lutMask]) + int(pl[uint(int(b1[j])+bx)&lutMask])
				sum := pt0*a + pt1*bb
				drow[j] = uint16(x + ((8 + sum + (sum >> (intBits - 1))) >> 4))
			}
		case !pri:
			c0, c1, c2, c3 := view(base+s00), view(base-s00), view(base+s10), view(base-s10)
			d0, d1, d2, d3 := view(base+s01), view(base-s01), view(base+s11), view(base-s11)
			for j := range drow {
				j &= 7
				x := int(cx[j])
				bx := lutR - x
				k0 := int(sl[uint(int(c0[j])+bx)&lutMask]) + int(sl[uint(int(c1[j])+bx)&lutMask]) +
					int(sl[uint(int(c2[j])+bx)&lutMask]) + int(sl[uint(int(c3[j])+bx)&lutMask])
				k1 := int(sl[uint(int(d0[j])+bx)&lutMask]) + int(sl[uint(int(d1[j])+bx)&lutMask]) +
					int(sl[uint(int(d2[j])+bx)&lutMask]) + int(sl[uint(int(d3[j])+bx)&lutMask])
				sum := 2*k0 + k1
				drow[j] = uint16(x + ((8 + sum + (sum >> (intBits - 1))) >> 4))
			}
		default:
			a0, a1, b0, b1 := view(base+p0), view(base-p0), view(base+p1), view(base-p1)
			c0, c1, c2, c3 := view(base+s00), view(base-s00), view(base+s10), view(base-s10)
			d0, d1, d2, d3 := view(base+s01), view(base-s01), view(base+s11), view(base-s11)
			for j := range drow {
				j &= 7
				x := int(cx[j])
				bx := lutR - x
				ta0, ta1, tb0, tb1 := int(a0[j]), int(a1[j]), int(b0[j]), int(b1[j])
				tc0, tc1, tc2, tc3 := int(c0[j]), int(c1[j]), int(c2[j]), int(c3[j])
				td0, td1, td2, td3 := int(d0[j]), int(d1[j]), int(d2[j]), int(d3[j])
				a := int(pl[uint(ta0+bx)&lutMask]) + int(pl[uint(ta1+bx)&lutMask])
				bb := int(pl[uint(tb0+bx)&lutMask]) + int(pl[uint(tb1+bx)&lutMask])
				k0 := int(sl[uint(tc0+bx)&lutMask]) + int(sl[uint(tc1+bx)&lutMask]) +
					int(sl[uint(tc2+bx)&lutMask]) + int(sl[uint(tc3+bx)&lutMask])
				k1 := int(sl[uint(td0+bx)&lutMask]) + int(sl[uint(td1+bx)&lutMask]) +
					int(sl[uint(td2+bx)&lutMask]) + int(sl[uint(td3+bx)&lutMask])
				mx := max(x, ta0, ta1, tb0, tb1, tc0, tc1, tc2, tc3, td0, td1, td2, td3)
				mn := min(x, ta0, ta1, tb0, tb1, tc0, tc1, tc2, tc3, td0, td1, td2, td3)
				sum := pt0*a + pt1*bb + 2*k0 + k1
				v := x + ((8 + sum + (sum >> (intBits - 1))) >> 4)
				drow[j] = uint16(min(max(v, mn), mx))
			}
		}
	}
}

// cdefLut is a constrain() table: entry d + R holds
// constrain(d, threshold, shift) for d = -R .. R (R = 2^BitDepth - 1 <=
// 4095); indices are masked with lutMask so lookups need no bounds check.
type cdefLut [lutMask + 1]int16

const lutMask = 8191

var cdefZeroLut cdefLut

// lut returns the table for threshold and shift; slot selects a one-entry
// cache in front of the map (0 primary, 1 secondary).
func (c *cdef) lut(slot, threshold, shift int) *cdefLut {
	key := threshold<<5 | shift&31
	slot &= 1
	if c.lastLut[slot] != nil && c.lastKey[slot] == key {
		return c.lastLut[slot]
	}
	if t, ok := c.luts[key]; ok {
		c.lastKey[slot], c.lastLut[slot] = key, t
		return t
	}
	if c.luts == nil {
		c.luts = make(map[int]*cdefLut)
	}
	r := c.lutR
	t := new(cdefLut)
	for i := 0; i <= 2*r && i <= lutMask; i++ {
		t[i] = int16(constrain(i-r, threshold, shift))
	}
	c.luts[key] = t
	c.lastKey[slot], c.lastLut[slot] = key, t
	return t
}

// reuse returns b[:n] when b has the capacity (contents unspecified), else
// a new slice.
func reuse[T any](b []T, n int) []T {
	if cap(b) >= n {
		return b[:n]
	}
	return make([]T, n)
}
