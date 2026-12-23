package post

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// Loop restoration process (spec 7.17).
//
// The filters run in place on the (upscaled) CDEF output. For each 64-row
// stripe (StripeStartY .. StripeEndY, offset upwards by 8 luma rows) the
// samples the get source sample process (7.17.6) can return are first
// gathered into a padded stripe buffer: rows inside the stripe come from the
// CDEF output, the up to two rows above and below from the deblocked,
// pre-CDEF frame (UpscaledCurrFrame), saved by saveLrLines before CDEF ran,
// and columns/rows outside the plane are replicated as the clamping in 7.17.6
// does. Each restoration unit of the stripe then filters from that buffer
// into the output, so filtering in place is exact.

// lrLines holds, for every boundary between two stripes of a plane, the four
// deblocked rows around it: rows B-2, B-1, B, B+1 (clamped to PlaneEndY),
// where B is StripeStartY of the lower stripe.
type lrLines struct {
	w    int // samples per row
	n    int // number of boundaries
	rows []uint16
}

// stripeGeom returns the stripe height and the upward offset of plane rows.
func stripeGeom(subY int) (stripeH, off int) {
	return 64 >> subY, 8 >> subY
}

func saveLrLines(f *Frame, p int) *lrLines {
	l := newLrLines(f, p, nil)
	for b := 1; b <= l.n; b++ {
		l.save(f, p, b)
	}
	return l
}

// newLrLines sizes the saved lines of plane p (reusing l's buffer when
// non-nil).
func newLrLines(f *Frame, p int, l *lrLines) *lrLines {
	subX, subY := f.planeSub(p)
	planeEndY := round2(f.FrameHeight, subY) - 1
	stripeH, off := stripeGeom(subY)
	w := round2(f.FrameWidth, subX)
	if f.UseSuperres {
		w = (f.MiCols * MI_SIZE) >> subX // upscaling reads up to miW*MI_SIZE-1
	}
	n := 0
	for b := 1; b*stripeH-off <= planeEndY; b++ {
		n++
	}
	if l == nil {
		l = &lrLines{}
	}
	l.w, l.n = w, n
	if cap(l.rows) < n*4*w {
		l.rows = make([]uint16, n*4*w)
	}
	l.rows = l.rows[:n*4*w]
	return l
}

// save copies the deblocked rows around stripe boundary b (1..n) of plane
// p. They lie in the 64-luma-row band b-1 and are final once that band's
// horizontal loop filter edges are done.
func (l *lrLines) save(f *Frame, p, b int) {
	_, subY := f.planeSub(p)
	planeEndY := round2(f.FrameHeight, subY) - 1
	stripeH, off := stripeGeom(subY)
	src := f.CurrFrame[p]
	stride := f.Stride[p]
	w := l.w
	B := b*stripeH - off
	for k := 0; k < 4; k++ {
		y := min(B-2+k, planeEndY)
		copy(l.rows[((b-1)*4+k)*w:((b-1)*4+k+1)*w], src[y*stride:y*stride+w])
	}
}

// upscale replaces the saved rows by their upscaled versions (7.16 applied
// to UpscaledCurrFrame; upscaling works row by row).
func (l *lrLines) upscale(f *Frame, p int) {
	u := newUpscaler(f, p)
	rows := make([]uint16, l.n*4*u.dstW)
	for i := 0; i < l.n*4; i++ {
		u.row(rows[i*u.dstW:], l.rows[i*l.w:])
	}
	l.rows, l.w = rows, u.dstW
}

func (l *lrLines) row(boundary, k int) []uint16 {
	i := ((boundary-1)*4 + k) * l.w
	return l.rows[i : i+l.w]
}

// lrPlane is the working state of loop restoration for one plane.
type lrPlane struct {
	f                  *Frame
	out                []uint16
	outStride          int
	planeW, planeH     int
	bitDepth, pixMax   int
	buf                []uint16 // stripe buffer, stride sbs, columns -3 .. planeW+2
	sbs                int
	bufY0              int // plane row of buffer row 0
	inter              []int32
	a0, b0, a1, b1     []int32
	flt0, flt1         []int32
	colA, colB         []int32
	interRound0        int
	interRound1        int
	unitSize           int
	unitRows, unitCols int
	subY               int
	units              []LrUnit
	maxW               int
}

// sgrXByX[z] is ((z << SGRPROJ_SGR_BITS) + (z/2)) / (z + 1) with the z == 0
// and z >= 255 cases of the box filter process folded in.
var sgrXByX = func() (t [256]int32) {
	for z := 0; z < 256; z++ {
		switch {
		case z >= 255:
			t[z] = 256
		case z == 0:
			t[z] = 1
		default:
			t[z] = int32(((z << SGRPROJ_SGR_BITS) + (z / 2)) / (z + 1))
		}
	}
	return
}()

func restorePlane(f *Frame, p int, out []uint16, outStride int, lines *lrLines) {
	lp := newLrPlane(f, p, out, outStride)
	// Stripes are independent: each reads only its own rows of the CDEF
	// output (the rows around it come from the saved deblocked lines) and
	// writes only its own rows, so they can be filtered concurrently.
	var stripes []int
	for s := 0; s < lp.numStripes(); s++ {
		if lp.stripeActive(s) {
			stripes = append(stripes, s)
		}
	}
	lps := make([]*lrPlane, workerCount(f.Threads, len(stripes)))
	for i := range lps {
		w := *lp
		w.buf = nil
		lps[i] = &w
	}
	forEach(f.Threads, len(stripes), func(wi, i int) {
		lps[wi].stripe(stripes[i], lines)
	})
}

// newLrPlane returns the loop restoration state of plane p writing to out
// (no stripe buffer yet).
func newLrPlane(f *Frame, p int, out []uint16, outStride int) *lrPlane {
	subX, subY := f.planeSub(p)
	lp := &lrPlane{
		f:         f,
		out:       out,
		outStride: outStride,
		planeW:    round2(f.UpscaledWidth, subX),
		planeH:    round2(f.FrameHeight, subY),
		bitDepth:  f.BitDepth,
		pixMax:    (1 << f.BitDepth) - 1,
		unitSize:  f.LoopRestorationSize[p],
	}
	lp.subY = subY
	lp.unitRows, lp.unitCols = LrUnitDims(lp.unitSize, f.FrameHeight, f.UpscaledWidth, subX, subY)
	// Rounding variables derivation process (7.11.3.2) with isCompound 0.
	lp.interRound0, lp.interRound1 = 3, 11
	if f.BitDepth == 12 {
		lp.interRound0, lp.interRound1 = 5, 9
	}
	lp.units = f.LrUnits[p][:lp.unitRows*lp.unitCols]
	lp.sbs = lp.planeW + 6
	lp.maxW = max(min(lp.unitSize, lp.planeW), lp.planeW-(lp.unitCols-1)*lp.unitSize)
	return lp
}

// numStripes returns the number of 64-row stripes of the plane.
func (lp *lrPlane) numStripes() int {
	stripeH, off := stripeGeom(lp.subY)
	return (lp.planeH - 1 + off + stripeH) / stripeH
}

// stripeActive reports whether stripe s has a unit to filter.
func (lp *lrPlane) stripeActive(s int) bool {
	stripeH, off := stripeGeom(lp.subY)
	stripeStartY := s*stripeH - off
	stripeEndY := stripeStartY + stripeH - 1
	y0, y1 := max(0, stripeStartY), min(lp.planeH, stripeEndY+1)
	if y0 >= y1 {
		return false
	}
	urA, urB := lp.unitRow(y0, off), lp.unitRow(y1-1, off)
	for i := urA * lp.unitCols; i < (urB+1)*lp.unitCols; i++ {
		if t := lp.units[i].Type; t == RESTORE_WIENER || t == RESTORE_SGRPROJ {
			return true
		}
	}
	return false
}

// stripe filters stripe s (rows StripeStartY .. StripeEndY of 7.17).
func (lp *lrPlane) stripe(s int, lines *lrLines) {
	stripeH, off := stripeGeom(lp.subY)
	if need := lp.sbs * (stripeH + 6); len(lp.buf) != need {
		lp.buf = make([]uint16, need)
	}
	stripeStartY := s*stripeH - off
	stripeEndY := stripeStartY + stripeH - 1
	y0, y1 := max(0, stripeStartY), min(lp.planeH, stripeEndY+1)
	urA, urB := lp.unitRow(y0, off), lp.unitRow(y1-1, off)
	lp.loadStripe(s, stripeStartY, stripeEndY, y0, y1, lines)
	for ur := urA; ur <= urB; ur++ {
		ry0, ry1 := y0, y1
		if ur > urA {
			ry0 = ur*lp.unitSize - off
		}
		if ur < urB {
			ry1 = (ur+1)*lp.unitSize - off
		}
		for uc := 0; uc < lp.unitCols; uc++ {
			u := &lp.units[ur*lp.unitCols+uc]
			cx0 := uc * lp.unitSize
			cx1 := cx0 + lp.unitSize
			if uc == lp.unitCols-1 {
				cx1 = lp.planeW
			}
			switch u.Type {
			case RESTORE_WIENER:
				lp.wiener(u, cx0, cx1, ry0, ry1, lp.maxW)
			case RESTORE_SGRPROJ:
				lp.selfGuided(u, cx0, cx1, ry0, ry1, lp.maxW)
			}
		}
	}
}

func (lp *lrPlane) unitRow(y, off int) int {
	return min(lp.unitRows-1, (y+off)/lp.unitSize)
}

// loadStripe fills the stripe buffer with rows y0-3 .. y1+2 as returned by
// the get source sample process for stripe s.
func (lp *lrPlane) loadStripe(s, stripeStartY, stripeEndY, y0, y1 int, lines *lrLines) {
	planeEndY := lp.planeH - 1
	w := lp.planeW
	lp.bufY0 = y0 - 3
	for rr := y0 - 3; rr < y1+3; rr++ {
		y := clip3(0, planeEndY, rr)
		var src []uint16
		switch {
		case y < stripeStartY:
			y = max(stripeStartY-2, y)
			src = lines.row(s, y-(stripeStartY-2))
		case y > stripeEndY:
			y = min(stripeEndY+2, y)
			src = lines.row(s+1, 2+y-(stripeEndY+1))
		default:
			src = lp.out[y*lp.outStride : y*lp.outStride+w]
		}
		src = src[:w]
		d := lp.buf[(rr-lp.bufY0)*lp.sbs : (rr-lp.bufY0+1)*lp.sbs]
		d[0], d[1], d[2] = src[0], src[0], src[0]
		copy(d[3:3+w], src)
		d[w+3], d[w+4], d[w+5] = src[w-1], src[w-1], src[w-1]
	}
}

// bufIdx returns the stripe buffer index of plane sample (x, y).
func (lp *lrPlane) bufIdx(x, y int) int {
	return (y-lp.bufY0)*lp.sbs + x + 3
}

func growI32(s []int32, n int) []int32 {
	if cap(s) < n {
		return make([]int32, n)
	}
	return s[:n]
}

// wiener is the Wiener filter process (7.17.4) for the rectangle
// [cx0, cx1) x [ry0, ry1) of one restoration unit.
func (lp *lrPlane) wiener(u *LrUnit, cx0, cx1, ry0, ry1, maxW int) {
	w, h := cx1-cx0, ry1-ry0
	if w <= 0 || h <= 0 {
		return
	}
	var vfilter, hfilter [7]int
	wienerCoeff(&u.Wiener[0], &vfilter)
	wienerCoeff(&u.Wiener[1], &hfilter)
	lp.inter = growI32(lp.inter, (lp.buf2rows())*maxW)
	inter := lp.inter[:(h+6)*w]
	bd := lp.bitDepth
	r0 := uint(lp.interRound0)
	offset := 1 << (bd + FILTER_BITS - lp.interRound0 - 1)
	limit := (1 << (bd + 1 + FILTER_BITS - lp.interRound0)) - 1
	lo, hi := -offset, limit-offset
	rnd0 := 1 << (r0 - 1)
	buf := lp.buf
	for r := 0; r < h+6; r++ {
		base := lp.bufIdx(cx0-3, ry0-3+r)
		src := buf[base : base+w+6]
		dst := inter[r*w : (r+1)*w]
		for c := range dst {
			s := src[c : c+7]
			v := hfilter[0]*int(s[0]) + hfilter[1]*int(s[1]) + hfilter[2]*int(s[2]) + hfilter[3]*int(s[3]) +
				hfilter[4]*int(s[4]) + hfilter[5]*int(s[5]) + hfilter[6]*int(s[6])
			v = (v + rnd0) >> r0
			if v < lo {
				v = lo
			} else if v > hi {
				v = hi
			}
			dst[c] = int32(v)
		}
	}
	r1 := uint(lp.interRound1)
	rnd1 := 1 << (r1 - 1)
	pixMax := lp.pixMax
	for r := 0; r < h; r++ {
		o := (ry0+r)*lp.outStride + cx0
		dst := lp.out[o : o+w]
		i0 := inter[r*w : r*w+w]
		i1 := inter[(r+1)*w : (r+1)*w+w]
		i2 := inter[(r+2)*w : (r+2)*w+w]
		i3 := inter[(r+3)*w : (r+3)*w+w]
		i4 := inter[(r+4)*w : (r+4)*w+w]
		i5 := inter[(r+5)*w : (r+5)*w+w]
		i6 := inter[(r+6)*w : (r+6)*w+w]
		for c := range dst {
			v := vfilter[0]*int(i0[c]) + vfilter[1]*int(i1[c]) + vfilter[2]*int(i2[c]) + vfilter[3]*int(i3[c]) +
				vfilter[4]*int(i4[c]) + vfilter[5]*int(i5[c]) + vfilter[6]*int(i6[c])
			v = (v + rnd1) >> r1
			if v < 0 {
				v = 0
			} else if v > pixMax {
				v = pixMax
			}
			dst[c] = uint16(v)
		}
	}
}

// buf2rows is the number of rows the stripe buffer can hold.
func (lp *lrPlane) buf2rows() int { return len(lp.buf) / lp.sbs }

// wienerCoeff is the Wiener coefficient process (7.17.5).
func wienerCoeff(coeff *[3]int8, filter *[7]int) {
	filter[3] = 128
	for i := 0; i < 3; i++ {
		c := int(coeff[i])
		filter[i] = c
		filter[6-i] = c
		filter[3] -= 2 * c
	}
}

// selfGuided is the self guided filter process (7.17.2) for the rectangle
// [cx0, cx1) x [ry0, ry1) of one restoration unit.
func (lp *lrPlane) selfGuided(u *LrUnit, cx0, cx1, ry0, ry1, maxW int) {
	w, h := cx1-cx0, ry1-ry0
	if w <= 0 || h <= 0 {
		return
	}
	set := int(u.SgrSet) & ((1 << SGRPROJ_PARAMS_BITS) - 1)
	rows := lp.buf2rows()
	lp.flt0 = growI32(lp.flt0, rows*maxW)
	lp.flt1 = growI32(lp.flt1, rows*maxW)
	flt0 := lp.flt0[:h*w]
	flt1 := lp.flt1[:h*w]
	r0 := Sgr_Params[set][0]
	r1 := Sgr_Params[set][2]
	if r0 != 0 {
		lp.boxFilter(flt0, cx0, ry0, w, h, set, 0, maxW)
	}
	if r1 != 0 {
		lp.boxFilter(flt1, cx0, ry0, w, h, set, 1, maxW)
	}
	w0 := int(u.SgrXqd[0])
	w1 := int(u.SgrXqd[1])
	w2 := (1 << SGRPROJ_PRJ_BITS) - w0 - w1
	const sh = SGRPROJ_RST_BITS + SGRPROJ_PRJ_BITS
	pixMax := lp.pixMax
	for i := 0; i < h; i++ {
		o := (ry0+i)*lp.outStride + cx0
		dst := lp.out[o : o+w]
		bi := lp.bufIdx(cx0, ry0+i)
		src := lp.buf[bi : bi+w]
		f0 := flt0[i*w : i*w+w]
		f1 := flt1[i*w : i*w+w]
		for j := range dst {
			uu := int(src[j]) << SGRPROJ_RST_BITS
			v := w1 * uu
			if r0 != 0 {
				v += w0 * int(f0[j])
			} else {
				v += w0 * uu
			}
			if r1 != 0 {
				v += w2 * int(f1[j])
			} else {
				v += w2 * uu
			}
			s := (v + (1 << (sh - 1))) >> sh
			if s < 0 {
				s = 0
			} else if s > pixMax {
				s = pixMax
			}
			dst[j] = uint16(s)
		}
	}
}

// boxFilter is the box filter process (7.17.3); it writes the h x w output
// F to out.
//
// A and B are computed once per needed row (only odd rows for pass 0) from
// column sums of the stripe buffer; for each row the horizontal sums of
// three neighbouring entries (A3, B3) are kept as well, so the 3x3
// weighting of the output step reads few values:
//
//	pass 1: 4 * (cross) + 3 * (corners) = 3*(A3[i-1]+A3[i+1]) + 4*A3[i] + A[i-1][j] + A[i+1][j]
//	pass 0, odd row:  6*A[i][j] + 5*(A[i][j-1]+A[i][j+1]) = 5*A3[i] + A[i][j]
//	pass 0, even row: the same on rows i-1 and i+1.
func (lp *lrPlane) boxFilter(out []int32, x, y, w, h, set, pass, maxW int) {
	r := Sgr_Params[set][pass*2+0]
	eps := Sgr_Params[set][pass*2+1]
	if r != 1 && r != 2 {
		return
	}
	n := (2*r + 1) * (2*r + 1)
	n2e := n * n * eps
	s := int64(((1 << SGRPROJ_MTABLE_BITS) + n2e/2) / n2e)
	oneOverN := int64(((1 << SGRPROJ_RECIP_BITS) + (n / 2)) / n)
	bd8 := lp.bitDepth - 8
	aw := w + 2 // A and B cover j = -1 .. w
	rows := lp.buf2rows()
	sz := rows * (maxW + 2)
	lp.a0 = growI32(lp.a0, sz)
	lp.b0 = growI32(lp.b0, sz)
	lp.a1 = growI32(lp.a1, sz)
	lp.b1 = growI32(lp.b1, sz)
	A, B := lp.a0[:(h+2)*aw], lp.b0[:(h+2)*aw]
	A3, B3 := lp.a1[:(h+2)*aw], lp.b1[:(h+2)*aw] // entry j: sum of j-1 .. j+1 (j = 0 .. w-1 used)
	cw := w + 2 + 2*r                            // column sums cover x-1-r .. x+w+r
	lp.colA = growI32(lp.colA, maxW+6)
	lp.colB = growI32(lp.colB, maxW+6)
	colA, colB := lp.colA[:cw], lp.colB[:cw]
	rndA, rndD := 0, 0
	if bd8 > 0 {
		rndA = 1 << (2*bd8 - 1)
		rndD = 1 << (bd8 - 1)
	}
	for i := -1; i < h+1; i++ {
		if pass == 0 && (y+i)&1 == 0 {
			continue // only odd rows are used
		}
		// Vertical sums over rows y+i-r .. y+i+r.
		bi := lp.bufIdx(x-1-r, y+i-r)
		sbs := lp.sbs
		if r == 1 {
			s0 := lp.buf[bi : bi+cw]
			s1 := lp.buf[bi+sbs : bi+sbs+cw]
			s2 := lp.buf[bi+2*sbs : bi+2*sbs+cw]
			for k := range colA {
				a, b, c := int32(s0[k]), int32(s1[k]), int32(s2[k])
				colB[k] = a + b + c
				colA[k] = a*a + b*b + c*c
			}
		} else {
			s0 := lp.buf[bi : bi+cw]
			s1 := lp.buf[bi+sbs : bi+sbs+cw]
			s2 := lp.buf[bi+2*sbs : bi+2*sbs+cw]
			s3 := lp.buf[bi+3*sbs : bi+3*sbs+cw]
			s4 := lp.buf[bi+4*sbs : bi+4*sbs+cw]
			for k := range colA {
				a, b, c, d, e := int32(s0[k]), int32(s1[k]), int32(s2[k]), int32(s3[k]), int32(s4[k])
				colB[k] = a + b + c + d + e
				colA[k] = a*a + b*b + c*c + d*d + e*e
			}
		}
		arow := A[(i+1)*aw : (i+2)*aw]
		brow := B[(i+1)*aw : (i+2)*aw]
		win := 2*r + 1
		var a, b int32
		for k := 0; k < win-1; k++ {
			a += colA[k]
			b += colB[k]
		}
		for j := range arow {
			a += colA[j+win-1]
			b += colB[j+win-1]
			// a, b are the sums over the (2r+1)^2 window centred on j-1.
			aa := (int(a) + rndA) >> uint(2*bd8)
			d := (int(b) + rndD) >> uint(bd8)
			p := aa*n - d*d
			if p < 0 {
				p = 0
			}
			z := (int64(p)*s + (1 << (SGRPROJ_MTABLE_BITS - 1))) >> SGRPROJ_MTABLE_BITS
			if z > 255 {
				z = 255
			}
			a2 := sgrXByX[z]
			b2 := int64((1<<SGRPROJ_SGR_BITS)-a2) * int64(b) * oneOverN
			arow[j] = a2
			brow[j] = int32((b2 + (1 << (SGRPROJ_RECIP_BITS - 1))) >> SGRPROJ_RECIP_BITS)
			a -= colA[j]
			b -= colB[j]
		}
		a3 := A3[(i+1)*aw : (i+1)*aw+w]
		b3 := B3[(i+1)*aw : (i+1)*aw+w]
		for j := range a3 {
			a3[j] = arow[j] + arow[j+1] + arow[j+2]
			b3[j] = brow[j] + brow[j+1] + brow[j+2]
		}
	}
	for i := 0; i < h; i++ {
		bi := lp.bufIdx(x, y+i)
		src := lp.buf[bi : bi+w]
		dst := out[i*w : i*w+w]
		au := A[i*aw : i*aw+w+2]
		am := A[(i+1)*aw : (i+1)*aw+w+2]
		ad := A[(i+2)*aw : (i+2)*aw+w+2]
		bu := B[i*aw : i*aw+w+2]
		bm := B[(i+1)*aw : (i+1)*aw+w+2]
		bdn := B[(i+2)*aw : (i+2)*aw+w+2]
		a3u := A3[i*aw : i*aw+w]
		a3m := A3[(i+1)*aw : (i+1)*aw+w]
		a3d := A3[(i+2)*aw : (i+2)*aw+w]
		b3u := B3[i*aw : i*aw+w]
		b3m := B3[(i+1)*aw : (i+1)*aw+w]
		b3d := B3[(i+2)*aw : (i+2)*aw+w]
		switch {
		case pass == 1:
			const sh = SGRPROJ_SGR_BITS + 5 - SGRPROJ_RST_BITS
			for j := range dst {
				av := 3*(int(a3u[j])+int(a3d[j])) + 4*int(a3m[j]) + int(au[j+1]) + int(ad[j+1])
				bv := 3*(int(b3u[j])+int(b3d[j])) + 4*int(b3m[j]) + int(bu[j+1]) + int(bdn[j+1])
				v := av*int(src[j]) + bv
				dst[j] = int32((v + (1 << (sh - 1))) >> sh)
			}
		case (y+i)&1 != 0:
			// Odd row: weights 6 (centre) and 5 on row i only; shift 4.
			const sh = SGRPROJ_SGR_BITS + 4 - SGRPROJ_RST_BITS
			for j := range dst {
				av := 5*int(a3m[j]) + int(am[j+1])
				bv := 5*int(b3m[j]) + int(bm[j+1])
				v := av*int(src[j]) + bv
				dst[j] = int32((v + (1 << (sh - 1))) >> sh)
			}
		default:
			// Even row: weights 6 and 5 on rows i-1 and i+1; shift 5.
			const sh = SGRPROJ_SGR_BITS + 5 - SGRPROJ_RST_BITS
			for j := range dst {
				av := 5*(int(a3u[j])+int(a3d[j])) + int(au[j+1]) + int(ad[j+1])
				bv := 5*(int(b3u[j])+int(b3d[j])) + int(bu[j+1]) + int(bdn[j+1])
				v := av*int(src[j]) + bv
				dst[j] = int32((v + (1 << (sh - 1))) >> sh)
			}
		}
	}
}
