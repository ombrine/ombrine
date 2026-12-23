package mc

import (
	"math/bits"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// Constants the spec defines by expressions (not in package spec).
const (
	warpedModelTransClamp         = 1 << 23 // WARPEDMODEL_TRANS_CLAMP
	warpedModelNondiagaffineClamp = 1 << 13 // WARPEDMODEL_NONDIAGAFFINE_CLAMP
	warpedPixelPrecShifts         = 1 << 6  // WARPEDPIXEL_PREC_SHIFTS
)

// Argument bounds for the warp functions. They are far outside anything a
// conformant stream produces (warp matrix entries are within 2^16 +- 2^13,
// translations within 2^23 or the global motion ranges) and keep all
// arithmetic inside int64.
const (
	maxWarpMatrix = 1 << 24 // |params[2..5]|
	maxWarpTrans  = 1 << 40 // |params[0..1]|
	maxWarpPos    = 1 << 22 // |x|, |y| of BlockWarp
)

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func round2Signed64(x int64, n uint) int64 {
	if n == 0 {
		return x
	}
	if x >= 0 {
		return (x + 1<<(n-1)) >> n
	}
	return -((-x + 1<<(n-1)) >> n)
}

func clip3(lo, hi, v int64) int64 { return min(max(v, lo), hi) }

// resolveDivisor is 7.11.3.7 for d != 0.
func resolveDivisor(d int64) (divShift uint, divFactor int64) {
	a := uint64(abs64(d))
	n := uint(bits.Len64(a) - 1)
	e := a - 1<<n
	var f uint64
	if n > DIV_LUT_BITS {
		f = (e + 1<<(n-DIV_LUT_BITS-1)) >> (n - DIV_LUT_BITS)
	} else {
		f = e << (DIV_LUT_BITS - n)
	}
	divShift = n + DIV_LUT_PREC_BITS
	divFactor = int64(Div_Lut[f])
	if d < 0 {
		divFactor = -divFactor
	}
	return
}

func setupShear(p *[6]int) (alpha, beta, gamma, delta int, valid bool) {
	if p == nil {
		return 0, 0, 0, 0, false
	}
	for _, v := range p[2:] {
		if v > maxWarpMatrix || v < -maxWarpMatrix {
			return 0, 0, 0, 0, false
		}
	}
	p2, p3, p4, p5 := int64(p[2]), int64(p[3]), int64(p[4]), int64(p[5])
	if p2 == 0 {
		return 0, 0, 0, 0, false // FloorLog2(0) is undefined; impossible in conformant streams
	}
	const one = 1 << WARPEDMODEL_PREC_BITS
	alpha0 := clip3(-32768, 32767, p2-one)
	beta0 := clip3(-32768, 32767, p3)
	divShift, divFactor := resolveDivisor(p2)
	v := p4 << WARPEDMODEL_PREC_BITS
	gamma0 := clip3(-32768, 32767, round2Signed64(v*divFactor, divShift))
	w := p3 * p4
	delta0 := clip3(-32768, 32767, p5-round2Signed64(w*divFactor, divShift)-one)
	red := func(v int64) int {
		return int(round2Signed64(v, WARP_PARAM_REDUCE_BITS) << WARP_PARAM_REDUCE_BITS)
	}
	alpha, beta, gamma, delta = red(alpha0), red(beta0), red(gamma0), red(delta0)
	valid = 4*absInt(alpha)+7*absInt(beta) < one && 4*absInt(gamma)+4*absInt(delta) < one
	return
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// warpJob is one 8x8 block warp.
type warpJob struct {
	ref                    *Plane
	p                      *[6]int
	x, y, subX, subY       int
	r0, r1, post           uint
	pmax                   int
	alpha, beta, gamma, dl int
}

func (j *warpJob) setup(ref *Plane, params *[6]int, x, y, subX, subY, round0, round1 int) bool {
	if !planeOK(ref) || params == nil || subX < 0 || subX > 1 || subY < 0 || subY > 1 ||
		round0 < 0 || round0 > 14 || round1 < 0 || round1 > 20 ||
		x > maxWarpPos || x < -maxWarpPos || y > maxWarpPos || y < -maxWarpPos {
		return false
	}
	for _, v := range params[:2] {
		if int64(v) > maxWarpTrans || int64(v) < -maxWarpTrans {
			return false
		}
	}
	a, b, g, d, ok := setupShear(params)
	if !ok {
		return false
	}
	*j = warpJob{ref: ref, p: params, x: x, y: y, subX: subX, subY: subY,
		r0: uint(round0), r1: uint(round1), alpha: a, beta: b, gamma: g, dl: d}
	return true
}

// warpG holds Warped_Filters as packed tap pairs for the two-tap dot
// product below: warpG[i][t] = f[2t+1] + f[2t]<<32 with f =
// Warped_Filters[i]. It has 256 rows so that indexing with idx&255 needs no
// bounds check; valid shears keep every index in [0, 192] (7.11.3.6), so
// the mask never changes a value.
//
// For a = s[2t], b = s[2t+1] packed as P = a + b<<32 (exact integers),
// P*G = a*f[2t+1] + (a*f[2t] + b*f[2t+1])<<32 + b*f[2t]<<64. Modulo 2^64
// the sum of four such products is L + D<<32, where D is the 8-tap sum
// wanted and L = sum a*f[2t+1]; with |L|, |D| < 2^31 (true for any uint16
// samples and for the intermediate values, |f| <= 128) D is recovered
// exactly as (v - int32(v)) >> 32. One multiplication does two taps.
var warpG = func() (t [256][4]int64) {
	for i, f := range warpedFilters {
		for k := range 4 {
			t[i][k] = int64(f[2*k+1]) + int64(f[2*k])<<32
		}
	}
	return
}()

func warpIdx(pos int) int {
	return ((pos+512)>>WARPEDDIFF_PREC_BITS + warpedPixelPrecShifts) & 255
}

// warpH computes the 8 horizontal filter outputs of one 15-sample row
// (7.11.3.5, first stage): output i2 uses the filter for position
// sx + i2*alpha.
func warpH(out *[8]int64, s *[15]uint16, sx, alpha, off int, sh uint) {
	var p [14]int64
	for k := range p {
		p[k] = int64(s[k]) | int64(s[k+1])<<32
	}
	pk := int64(off) << 32
	for i2 := 0; i2 < 8; i2++ {
		g := &warpG[warpIdx(sx)]
		q := (*[7]int64)(p[i2 : i2+7])
		v := q[0]*g[0] + q[2]*g[1] + q[4]*g[2] + q[6]*g[3] + pk
		out[i2] = ((v - int64(int32(v))) >> 32) >> (sh & 63)
		sx += alpha
	}
}

// filter computes the 8x8 block (7.11.3.5) into res, rounding the
// vertical sums with (v + off) >> sh.
func (j *warpJob) filter(res *[64]int32, off int, sh uint) {
	p := j.p
	srcX := int64((j.x + 4) << j.subX)
	srcY := int64((j.y + 4) << j.subY)
	dstX := int64(p[2])*srcX + int64(p[3])*srcY + int64(p[0])
	dstY := int64(p[4])*srcX + int64(p[5])*srcY + int64(p[1])
	x4 := dstX >> j.subX
	y4 := dstY >> j.subY
	const mask = 1<<WARPEDMODEL_PREC_BITS - 1
	sx4 := int(x4 & mask)
	sy4 := int(y4 & mask)
	ref := j.ref
	// Columns ix4-7 .. ix4+7 and rows iy4-7 .. iy4+7 are read; far outside
	// the plane every read clamps to the same edge sample, so clamping
	// ix4/iy4 to just outside is exact and keeps the arithmetic small.
	ix4 := int(clip3(-16, int64(ref.LastX)+16, x4>>WARPEDMODEL_PREC_BITS))
	iy4 := int(clip3(-16, int64(ref.LastY)+16, y4>>WARPEDMODEL_PREC_BITS))

	// Horizontal stage over source rows iy4-7 .. iy4+7, columns
	// ix4-7 .. ix4+7: read in place when inside the plane, else from a
	// clamped copy.
	var inter [15][8]int64
	off0, sh0 := rnd(j.r0), j.r0&63
	sx := sx4 - 7*j.beta - 4*j.alpha
	if ix4 >= 7 && ix4+7 <= ref.LastX && iy4 >= 7 && iy4+7 <= ref.LastY {
		s := (iy4-7)*ref.Stride + ix4 - 7
		for r := range inter {
			warpH(&inter[r], (*[15]uint16)(ref.Pix[s+r*ref.Stride:]), sx, j.alpha, off0, sh0)
			sx += j.beta
		}
	} else {
		var row [15]uint16
		for r := range inter {
			line := ref.Pix[min(max(iy4-7+r, 0), ref.LastY)*ref.Stride:][:ref.LastX+1]
			for c := range row {
				row[c] = line[min(max(ix4-7+c, 0), ref.LastX)]
			}
			warpH(&inter[r], &row, sx, j.alpha, off0, sh0)
			sx += j.beta
		}
	}

	// Vertical stage on rows packed in pairs, in place: q[r][c] =
	// inter[r][c] + inter[r+1][c]<<32 (the same two-tap products as warpH).
	q := &inter
	for r := 0; r < 14; r++ {
		a, b := &q[r], &q[r+1]
		for c := range a {
			a[c] += b[c] << 32
		}
	}
	pk := int64(off) << 32
	sy := sy4 - 4*j.dl - 4*j.gamma
	for i1 := 0; i1 < 8; i1++ {
		c := (*[7][8]int64)(q[i1 : i1+7])
		o := (*[8]int32)(res[i1*8 : i1*8+8])
		s := sy
		for i2 := 0; i2 < 8; i2++ {
			g := &warpG[warpIdx(s)]
			v := c[0][i2]*g[0] + c[2][i2]*g[1] + c[4][i2]*g[2] + c[6][i2]*g[3] + pk
			o[i2] = int32(((v - int64(int32(v))) >> 32) >> (sh & 63))
			s += j.gamma
		}
		sy += j.dl
	}
}

func blockWarp(dst []int32, dstStride int, ref *Plane, params *[6]int, x, y, subX, subY, round0, round1 int) {
	var j warpJob
	if !spanOK(len(dst), dstStride, 8, 8) || !j.setup(ref, params, x, y, subX, subY, round0, round1) {
		return
	}
	var res [64]int32
	j.filter(&res, rnd(j.r1), j.r1&63)
	for r := 0; r < 8; r++ {
		copy(dst[r*dstStride:r*dstStride+8], res[r*8:r*8+8])
	}
}

func blockWarpPixels(dst []uint16, dstStride int, ref *Plane, params *[6]int, x, y, subX, subY, round0, round1, postRound, bd int) {
	var j warpJob
	if !spanOK(len(dst), dstStride, 8, 8) || postRound < 0 || postRound > 20 || bd < 1 || bd > 16 ||
		!j.setup(ref, params, x, y, subX, subY, round0, round1) {
		return
	}
	// Round2(Round2(v, r1), post) == Round2 of v by r1+post with the
	// combined offset (exact for integer shifts).
	post := uint(postRound)
	var res [64]int32
	j.filter(&res, rnd(j.r1)+rnd(post)<<j.r1, (j.r1+post)&63)
	pmax := int32(1<<bd - 1)
	for r := 0; r < 8; r++ {
		d := (*[8]uint16)(dst[r*dstStride : r*dstStride+8])
		s := (*[8]int32)(res[r*8 : r*8+8])
		for c := range d {
			d[c] = uint16(min(max(s[c], 0), pmax))
		}
	}
}

// mulRound2Signed returns Round2Signed(v*f, n) clamped to [lo, hi], with the
// product computed exactly (128 bits), as the spec's arbitrary-precision
// arithmetic requires.
func mulRound2Signed(v, f int64, n uint, lo, hi int64) int64 {
	neg := (v < 0) != (f < 0)
	h, l := bits.Mul64(uint64(abs64(v)), uint64(abs64(f)))
	if n > 0 {
		var c uint64
		l, c = bits.Add64(l, 1<<(n-1), 0)
		h += c
		l = l>>n | h<<(64-n)
		h >>= n
	}
	var r int64
	if h != 0 || l > 1<<62 {
		r = 1 << 62
	} else {
		r = int64(l)
	}
	if neg {
		r = -r
	}
	return clip3(lo, hi, r)
}

// maxLSCoord bounds |sx|, |sy| of the warp estimation samples (in 1/8
// units). Samples come from blocks adjacent to the current one, so a
// conformant stream stays below ~2^11; the bound keeps every sum and
// product inside int64.
const maxLSCoord = 1 << 14

func warpEstimation(cand [][4]int, bw, bh, miRow, miCol int, mv [2]int) (params [6]int, valid bool) {
	if len(cand) > LEAST_SQUARES_SAMPLES_MAX || bw < 4 || bw > maxBlock || bh < 4 || bh > maxBlock ||
		miRow < 0 || miRow > maxLast || miCol < 0 || miCol > maxLast ||
		mv[0] > 1<<20 || mv[0] < -(1<<20) || mv[1] > 1<<20 || mv[1] < -(1<<20) {
		return params, false
	}
	w4, h4 := int64(bw>>2), int64(bh>>2)
	midY := int64(miRow)*4 + h4*2 - 1
	midX := int64(miCol)*4 + w4*2 - 1
	suy, sux := midY*8, midX*8
	duy, dux := suy+int64(mv[0]), sux+int64(mv[1])
	var a00, a01, a11, bx0, bx1, by0, by1 int64
	ls := func(a, b int64) int64 { return ((a * b) >> 2) + (a + b) }
	for _, c := range cand {
		for _, v := range c {
			if int64(v) > 1<<40 || int64(v) < -(1<<40) {
				return params, false
			}
		}
		sy := int64(c[0]) - suy
		sx := int64(c[1]) - sux
		dy := int64(c[2]) - duy
		dx := int64(c[3]) - dux
		if abs64(sx-dx) < LS_MV_MAX && abs64(sy-dy) < LS_MV_MAX {
			if abs64(sx) >= maxLSCoord || abs64(sy) >= maxLSCoord {
				return params, false
			}
			a00 += ls(sx, sx) + 8
			a01 += ls(sx, sy) + 4
			a11 += ls(sy, sy) + 8
			bx0 += ls(sx, dx) + 8
			bx1 += ls(sy, dx) + 4
			by0 += ls(sx, dy) + 4
			by1 += ls(sy, dy) + 8
		}
	}
	det := a00*a11 - a01*a01
	if det == 0 {
		return params, false
	}
	divShift, divFactor := resolveDivisor(det)
	if divShift < WARPEDMODEL_PREC_BITS {
		divFactor <<= WARPEDMODEL_PREC_BITS - divShift
		divShift = 0
	} else {
		divShift -= WARPEDMODEL_PREC_BITS
	}
	const one = 1 << WARPEDMODEL_PREC_BITS
	nondiag := func(v int64) int64 {
		return mulRound2Signed(v, divFactor, divShift, -warpedModelNondiagaffineClamp+1, warpedModelNondiagaffineClamp-1)
	}
	diag := func(v int64) int64 {
		return mulRound2Signed(v, divFactor, divShift, one-warpedModelNondiagaffineClamp+1, one+warpedModelNondiagaffineClamp-1)
	}
	p2 := diag(a11*bx0 - a01*bx1)
	p3 := nondiag(-a01*bx0 + a00*bx1)
	p4 := nondiag(a11*by0 - a01*by1)
	p5 := diag(-a01*by0 + a00*by1)
	mvx, mvy := int64(mv[1]), int64(mv[0])
	vx := mvx*(1<<(WARPEDMODEL_PREC_BITS-3)) - (midX*(p2-one) + midY*p3)
	vy := mvy*(1<<(WARPEDMODEL_PREC_BITS-3)) - (midX*p4 + midY*(p5-one))
	params[0] = int(clip3(-warpedModelTransClamp, warpedModelTransClamp-1, vx))
	params[1] = int(clip3(-warpedModelTransClamp, warpedModelTransClamp-1, vy))
	params[2], params[3], params[4], params[5] = int(p2), int(p3), int(p4), int(p5)
	return params, true
}
