package mc

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

//go:generate go run gen.go

// Limits on arguments. Anything outside them makes the entry points return
// without writing.
const (
	maxBlock = MAX_SB_SIZE // w, h
	// maxStep is the largest xStep/yStep a conformant stream yields
	// (2 * FrameWidth >= RefUpscaledWidth gives xScale <= 2 << 14).
	maxStep = 2 << SCALE_SUBPEL_BITS
	// maxLast bounds LastX/LastY (AV1 frames are at most 65536 samples per
	// side; intra block copy and padding stay far below this).
	maxLast = 1 << 20
	// stripW is the widest column strip the general path filters at once
	// (bounds the intermediate array: stripW * maxInterRows int32).
	stripW = 64
	// maxInterRows is the largest intermediateHeight of the spec:
	// ((127*maxStep + 1023) >> 10) + 8.
	maxInterRows = ((maxBlock-1)*maxStep+(1<<SCALE_SUBPEL_BITS)-1)>>SCALE_SUBPEL_BITS + 8
	// rowBufLen holds the samples of one intermediate row of a scaled
	// strip: ((stripW-1)*maxStep >> 10) + 1 + 8 taps.
	rowBufLen = ((stripW-1)*maxStep)>>SCALE_SUBPEL_BITS + 8 + 2
)

// filterLo/filterN give the window of taps of each Subpel_Filters type that
// are non-zero for some phase: taps outside it are zero for every phase, so
// skipping them is exact.
var filterLo, filterN [6]int

func init() {
	for ft := range Subpel_Filters {
		lo, hi := 8, -1
		for ph := range Subpel_Filters[ft] {
			for t, c := range Subpel_Filters[ft][ph] {
				if c != 0 {
					lo = min(lo, t)
					hi = max(hi, t)
				}
			}
		}
		n := hi - lo + 1
		if n&1 != 0 { // kernels exist for even tap counts only
			if lo > 0 {
				lo--
			}
			n++
		}
		filterLo[ft], filterN[ft] = lo, n
	}
}

// rnd is the rounding offset of Round2(x, n).
func rnd(n uint) int { return (1 << n) >> 1 }

// planeOK reports whether every sample (x, y) with 0 <= x <= LastX and
// 0 <= y <= LastY lies inside Pix.
func planeOK(p *Plane) bool {
	if p == nil || p.LastX < 0 || p.LastY < 0 || p.LastX >= maxLast || p.LastY >= maxLast ||
		p.Stride <= p.LastX || len(p.Pix) <= p.LastX {
		return false
	}
	return p.LastY <= (len(p.Pix)-1-p.LastX)/p.Stride
}

// spanOK reports whether a w x h block at stride fits in a slice of length n.
func spanOK(n, stride, w, h int) bool {
	if w <= 0 || h <= 0 || stride < w {
		return false
	}
	if h == 1 {
		return w <= n
	}
	if stride > n || w > n {
		return false
	}
	return h-1 <= (n-w)/stride // (h-1)*stride+w <= n without overflow
}

// smallFilter applies the spec's 4-tap substitution for blocks of size <= 4.
func smallFilter(f, size int) int {
	if size <= 4 {
		switch f {
		case EIGHTTAP, EIGHTTAP_SHARP:
			return 4
		case EIGHTTAP_SMOOTH:
			return 5
		}
	}
	return f
}

// interJob carries one block inter prediction.
type interJob struct {
	pix                  []uint16
	stride, lastX, lastY int
	x, y, xStep, yStep   int
	w, h                 int
	fh, fv               int // Subpel_Filters indices after the 4-tap rule
	r0, r1, post         uint
	pmax                 int
	pixels               bool // write d16 (rounded with post and clipped) instead of d32
	b8                   bool // samples are 8-bit: the four-lane kernels apply
	d32                  []int32
	d16                  []uint16
	ds                   int
}

// setup validates the arguments and fills j. It returns false when the call
// must not write anything.
func (j *interJob) setup(ref *Plane, x, y, xStep, yStep, w, h, filterH, filterV, round0, round1 int) bool {
	if !planeOK(ref) || w < 1 || w > maxBlock || h < 1 || h > maxBlock ||
		xStep < 1 || xStep > maxStep || yStep < 1 || yStep > maxStep ||
		filterH < 0 || filterH > 5 || filterV < 0 || filterV > 5 ||
		round0 < 0 || round0 > 14 || round1 < 0 || round1 > 20 {
		return false
	}
	j.pix, j.stride, j.lastX, j.lastY = ref.Pix, ref.Stride, ref.LastX, ref.LastY
	// Positions far outside the plane read only clamped edge samples; any
	// such position gives the same result, so clamp them into a range where
	// no arithmetic can overflow (also with 32-bit ints).
	const posMin = -(1 << 19) // (p >> 10) + 4 < 0 for every p of the block
	x = min(max(x, posMin), (ref.LastX+4)<<SCALE_SUBPEL_BITS)
	y = min(max(y, posMin), (ref.LastY+4)<<SCALE_SUBPEL_BITS)
	j.x, j.y, j.xStep, j.yStep, j.w, j.h = x, y, xStep, yStep, w, h
	j.fh, j.fv = smallFilter(filterH, w), smallFilter(filterV, h)
	j.r0, j.r1 = uint(round0), uint(round1)
	j.b8 = ref.BitDepth == 8
	return true
}

func (j *interJob) run() {
	if j.xStep == 1<<SCALE_SUBPEL_BITS && j.yStep == 1<<SCALE_SUBPEL_BITS && j.fast() {
		return
	}
	rlo, rhi := j.interRows()
	for c0 := 0; c0 < j.w; c0 += stripW {
		sw := min(j.w-c0, stripW)
		switch n := (sw + 1) / 2 * (rhi - rlo); {
		case n <= 64:
			j.strip64(c0, sw)
		case n <= 256:
			j.strip256(c0, sw)
		case n <= 1024:
			j.strip1024(c0, sw)
		case n <= 4096:
			j.strip4096(c0, sw)
		default:
			j.stripMax(c0, sw)
		}
	}
}

// The strip functions provide intermediate arrays of increasing size, so
// small blocks do not pay for zeroing a large one. The intermediate array
// holds two columns per int64 (see gen.go).
func (j *interJob) strip64(c0, sw int) {
	var b [64]int64
	j.strip(b[:], c0, sw)
}

func (j *interJob) strip256(c0, sw int) {
	var b [256]int64
	j.strip(b[:], c0, sw)
}

func (j *interJob) strip1024(c0, sw int) {
	var b [1024]int64
	j.strip(b[:], c0, sw)
}

func (j *interJob) strip4096(c0, sw int) {
	var b [4096]int64
	j.strip(b[:], c0, sw)
}

func (j *interJob) stripMax(c0, sw int) {
	var b [stripW / 2 * maxInterRows]int64
	j.strip(b[:], c0, sw)
}

// interRows returns the rows [rlo, rhi) of the spec's intermediate array
// that the vertical filter reads (rows outside its tap window are not
// needed).
func (j *interJob) interRows() (rlo, rhi int) {
	lo, n := filterLo[j.fv], filterN[j.fv]
	maxBase := ((j.y & 1023) + j.yStep*(j.h-1)) >> SCALE_SUBPEL_BITS
	return lo, maxBase + lo + n
}

// strip computes output columns [c0, c0+sw) through the spec's
// intermediate array (any step, any position).
func (j *interJob) strip(inter []int64, c0, sw int) {
	rlo, rhi := j.interRows()
	nw := (sw + 1) >> 1
	y0 := j.y >> SCALE_SUBPEL_BITS
	xs := j.x + j.xStep*c0 // position of column c0
	off0, r0 := rnd(j.r0), j.r0
	hlo, hn := filterLo[j.fh], filterN[j.fh]
	if j.xStep == 1<<SCALE_SUBPEL_BITS {
		f := Subpel_Filters[j.fh][(xs>>6)&SUBPEL_MASK][hlo : hlo+hn]
		c := (xs >> SCALE_SUBPEL_BITS) - 3 + hlo // first sample read
		ra, rb := y0+rlo-3, y0+rhi-1-3           // first and last row read
		if c >= 0 && c+sw+hn-1 <= j.lastX+1 && ra >= 0 && rb <= j.lastY {
			// Everything inside the plane: filter all rows in place.
			if (xs>>6)&SUBPEL_MASK == 0 && r0 <= 7 {
				// Phase 0: Round2(128*v, r0) = v << (7-r0) exactly.
				hQcopy(inter, nw, j.pix[ra*j.stride+c+3-hlo:], j.stride, rhi-rlo, sw, 7-r0)
			} else {
				src := j.pix[ra*j.stride+c:]
				if j.b8 {
					hQb(hn, inter, nw, src, j.stride, rhi-rlo, sw, f, off0, r0)
				} else {
					hQ(hn, inter, nw, src, j.stride, rhi-rlo, sw, f, off0, r0)
				}
			}
		} else {
			for r := rlo; r < rhi; r++ {
				row := min(max(y0+r-3, 0), j.lastY) * j.stride
				line := j.pix[row : row+j.lastX+1]
				out := inter[(r-rlo)*nw : (r-rlo)*nw+nw]
				if c >= 0 && c+sw+hn-1 <= len(line) {
					hQ(hn, out, nw, line[c:], 0, 1, sw, f, off0, r0)
				} else {
					hClamped(out, line, c, sw, hn, f, off0, r0)
				}
			}
		}
	} else {
		for r := rlo; r < rhi; r++ {
			row := min(max(y0+r-3, 0), j.lastY) * j.stride
			j.hScaled(inter[(r-rlo)*nw:(r-rlo)*nw+nw], j.pix[row:row+j.lastX+1], xs, sw)
		}
	}
	// Vertical filter (the phase is constant along a row also when scaled,
	// and for the whole block when unscaled).
	vlo, vn := filterLo[j.fv], filterN[j.fv]
	off, sh := rnd(j.r1), j.r1
	if j.pixels {
		off += rnd(j.post) << j.r1
		sh += j.post
	}
	rows := 1
	if j.yStep == 1<<SCALE_SUBPEL_BITS {
		rows = j.h
	}
	for r := 0; r < j.h; r += rows {
		p := (j.y & 1023) + j.yStep*r
		f := Subpel_Filters[j.fv][(p>>6)&SUBPEL_MASK][vlo : vlo+vn]
		pos := ((p >> SCALE_SUBPEL_BITS) + vlo - rlo) * nw
		if j.pixels {
			vQP(vn, j.d16[r*j.ds+c0:], j.ds, inter, pos, nw, rows, sw, f, off, sh, j.pmax)
		} else {
			vQI(vn, j.d32[r*j.ds+c0:], j.ds, inter, pos, nw, rows, sw, f, off, sh)
		}
	}
}

// hQcopy is the horizontal stage for phase 0 (no filtering): it packs
// v << k of rows of w samples into the intermediate format.
func hQcopy(dst []int64, ds int, src []uint16, ss, rows, w int, k uint) {
	nw := (w + 1) >> 1
	k &= 31
	for r := 0; r < rows; r++ {
		sr := src[r*ss : r*ss+w]
		d := dst[r*ds : r*ds+nw]
		i := 0
		for ; i+1 < w; i += 2 {
			s := sr[i : i+2 : i+2]
			d[i>>1] = int64(s[0])<<k | int64(s[1])<<(32+k)
		}
		if i < w {
			d[i>>1] = int64(sr[i]) << k
		}
	}
}

// hClamped filters one row of w outputs whose taps start at column c of
// line, clamping the columns to the line (Clip3(0, lastX, ...)).
func hClamped(out []int64, line []uint16, c, w, taps int, f []int, off int, sh uint) {
	var buf [stripW + 8]uint16
	src := buf[:w+taps-1]
	last := len(line) - 1
	for i := range src {
		src[i] = line[min(max(c+i, 0), last)]
	}
	hQ(taps, out, len(out), src, 0, 1, w, f, off, sh)
}

// hScaled is the horizontal filter of one intermediate row of a strip
// for xStep != 1024 (each column has its own phase), all 8 taps.
func (j *interJob) hScaled(out []int64, line []uint16, xs, sw int) {
	var buf [rowBufLen]uint16
	cs := (xs >> SCALE_SUBPEL_BITS) - 3
	ce := ((xs + j.xStep*(sw-1)) >> SCALE_SUBPEL_BITS) + 4
	src := buf[:ce-cs+1]
	if cs >= 0 && ce <= j.lastX {
		copy(src, line[cs:ce+1])
	} else {
		for i := range src {
			src[i] = line[min(max(cs+i, 0), j.lastX)]
		}
	}
	off, sh := rnd(j.r0), j.r0&63
	filt := &Subpel_Filters[j.fh]
	one := func(c int) int64 {
		p := xs + j.xStep*c
		f := &filt[(p>>6)&SUBPEL_MASK]
		s := src[(p>>SCALE_SUBPEL_BITS)-3-cs:]
		s = s[:8]
		v := f[0]*int(s[0]) + f[1]*int(s[1]) + f[2]*int(s[2]) + f[3]*int(s[3]) +
			f[4]*int(s[4]) + f[5]*int(s[5]) + f[6]*int(s[6]) + f[7]*int(s[7])
		return int64((v + off) >> sh)
	}
	for c := 0; c < sw; c += 2 {
		v := one(c)
		if c+1 < sw {
			v += one(c+1) << 32
		}
		out[c>>1] = v
	}
}

// fast handles unscaled blocks whose samples (plus filter taps) lie inside
// the plane and where at least one direction needs no filtering: they are
// computed straight from the plane with the spec's successive roundings
// folded into one (exact: Round2(Round2(s, a) + b*2^? ...) identities
// below). It reports whether it handled the block.
func (j *interJob) fast() bool {
	x0, y0 := j.x>>SCALE_SUBPEL_BITS, j.y>>SCALE_SUBPEL_BITS
	if x0 < 3 || x0+j.w+4 > j.lastX || y0 < 3 || y0+j.h+4 > j.lastY {
		return false
	}
	fx, fy := (j.x>>6)&SUBPEL_MASK, (j.y>>6)&SUBPEL_MASK
	r0, r1, post := j.r0, j.r1, j.post
	if !j.pixels {
		post = 0
	}
	switch {
	case fx != 0 && fy != 0:
		return false
	case fx == 0 && fy == 0:
		// intermediate = v << (7-r0) (exact: Round2(128*v, r0) for r0 <= 7),
		// pred = Round2(v << (14-r0), r1).
		if r0 > 7 {
			return false
		}
		up := 14 - r0
		if r1 >= up {
			k := r1 - up
			off, sh := rnd(k)+rnd(post)<<k, k+post
			if j.pixels && sh == 0 {
				// Samples are < 1<<bd: the clip is a no-op.
				for r := 0; r < j.h; r++ {
					s := (y0+r)*j.stride + x0
					copy(j.d16[r*j.ds:r*j.ds+j.w], j.pix[s:s+j.w])
				}
				return true
			}
			for r := 0; r < j.h; r++ {
				s := j.pix[(y0+r)*j.stride+x0:][:j.w]
				if j.pixels {
					d := j.d16[r*j.ds:][:j.w]
					for i, v := range s {
						d[i] = uint16(min(max((int(v)+off)>>(sh&63), 0), j.pmax))
					}
				} else {
					d := j.d32[r*j.ds:][:j.w]
					for i, v := range s {
						d[i] = int32((int(v) + off) >> (sh & 63))
					}
				}
			}
			return true
		}
		if j.pixels {
			return false // unusual rounding: general path
		}
		k := up - r1
		for r := 0; r < j.h; r++ {
			s := j.pix[(y0+r)*j.stride+x0:][:j.w]
			d := j.d32[r*j.ds:][:j.w]
			for i, v := range s {
				d[i] = int32(int(v) << (k & 63))
			}
		}
		return true
	case fy == 0:
		// pred = Round2(Round2(s, r0) << 7, r1) = Round2(Round2(s, r0), r1-7);
		// Round2(Round2(s, a), b) = (s + 2^(a-1) + 2^(b-1)*2^a) >> (a+b).
		if r1 < 7 {
			return false
		}
		b := r1 - 7
		off, sh := rnd(r0)+rnd(b)<<r0, r0+b
		off += rnd(post) << sh
		sh += post
		lo, n := filterLo[j.fh], filterN[j.fh]
		f := Subpel_Filters[j.fh][fx][lo : lo+n]
		src := j.pix[y0*j.stride+x0-3+lo:]
		if j.pixels {
			if j.b8 {
				hPb(n, j.d16, j.ds, src, j.stride, j.h, j.w, f, off, sh, j.pmax)
			} else {
				hP(n, j.d16, j.ds, src, j.stride, j.h, j.w, f, off, sh, j.pmax)
			}
		} else {
			if j.b8 {
				hIb(n, j.d32, j.ds, src, j.stride, j.h, j.w, f, off, sh)
			} else {
				hI(n, j.d32, j.ds, src, j.stride, j.h, j.w, f, off, sh)
			}
		}
		return true
	default: // fx == 0: the 2D path with a copying horizontal stage is
		// faster than filtering uint16 rows vertically in place.
		return false
	}
}

func blockInter(dst []int32, dstStride int, ref *Plane, x, y, xStep, yStep, w, h, filterH, filterV, round0, round1 int) {
	var j interJob
	if !j.setup(ref, x, y, xStep, yStep, w, h, filterH, filterV, round0, round1) || !spanOK(len(dst), dstStride, w, h) {
		return
	}
	j.d32, j.ds = dst, dstStride
	j.run()
}

func blockInterPixels(dst []uint16, dstStride int, ref *Plane, x, y, xStep, yStep, w, h, filterH, filterV, round0, round1, postRound, bd int) {
	var j interJob
	if !j.setup(ref, x, y, xStep, yStep, w, h, filterH, filterV, round0, round1) || !spanOK(len(dst), dstStride, w, h) ||
		postRound < 0 || postRound > 20 || bd < 1 || bd > 16 {
		return
	}
	j.d16, j.ds = dst, dstStride
	j.pixels, j.post, j.pmax = true, uint(postRound), 1<<bd-1
	j.b8 = j.b8 || bd == 8
	j.run()
}
