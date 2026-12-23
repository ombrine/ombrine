package mc

import "encoding/binary"

// 8-bit fast path: SIMD-within-a-register arithmetic on four 16-bit lanes
// of a uint64. A group of 8 output columns x..x+7 is held as two words:
// "even" lanes (outputs x, x+2, x+4, x+6) and "odd" lanes (x+1, x+3, x+5,
// x+7). For the horizontal filter, tap k of the even outputs is simply
// load64(s[x+k:]) & 0x00FF00FF00FF00FF (bytes k, k+2, k+4, k+6) and tap k
// of the odd outputs is tap k+1 of the even ones, so 8 outputs cost 8
// unaligned loads and 16 multiplies. A width-4 group uses the same scheme
// with 32-bit loads (two lanes per word).
//
// Exactness: for lane words X_k the integer W = bias + sum_k f_k * X_k
// equals sum_lane (v_lane + 64 + 16384) << (16*lane), where v_lane is the
// lane's signed 8-tap sum. Over all VP9 kernels and 8-bit inputs v lies in
// [-13770, 46410] (TestSWARLaneRange), so every lane term lies in [2678,
// 62858], inside [0, 65535]: the packed representation is exact and uint64
// arithmetic mod 2^64 with two's-complement taps computes it without
// inter-lane carries. (W >> 7) per lane is then Round2(v, 7) + 128, which
// clamp4 maps to clip(Round2(v, 7), 0, 255) exactly like libvpx's
// clip_pixel.

const (
	lanes1 = 0x0001000100010001
	biasW  = (64 + 16384) * lanes1
	mask9  = 0x01FF * lanes1
	mEven  = 0x00FF * lanes1
)

// kern64[f][phase][k] is the tap as a two's-complement uint64.
var kern64 [4][16][8]uint64

func init() {
	for f := range kernels {
		for p := range kernels[f] {
			for k, v := range kernels[f][p] {
				kern64[f][p][k] = uint64(int64(v))
			}
		}
	}
}

func ld64(b []byte) uint64     { return binary.LittleEndian.Uint64(b) }
func ld32(b []byte) uint64     { return uint64(binary.LittleEndian.Uint32(b)) }
func st64(b []byte, v uint64)  { binary.LittleEndian.PutUint64(b, v) }
func st32(b []byte, v uint64)  { binary.LittleEndian.PutUint32(b, uint32(v)) }
func avg8(a, b uint64) uint64  { return (a | b) - ((a^b)&0xFEFEFEFEFEFEFEFE)>>1 }
func avg4(a, b uint64) uint64  { return (a | b) - ((a^b)&0xFEFEFEFE)>>1 }
func merge(e, o uint64) uint64 { return e | o<<8 }

// clamp4 turns biased sums W into clip(Round2(v, 7), 0, 255) lanes.
// r = (W>>7) & 0x1ff = Round2(v, 7) + 128 lies in [20, 491]; u = r +
// 0x8000 - 128 has bit 15 set iff r >= 128 and, when all lanes are in
// range, u & 0xff00 == 0x8000 in every lane (the common case).
func clamp4(w uint64) uint64 {
	u := (w>>7)&mask9 + 0x7F80*lanes1
	if u&(0xFF00*lanes1) == 0x8000*lanes1 {
		return u & mEven
	}
	return clamp4slow(u)
}

func clamp4slow(u uint64) uint64 {
	low := u >> 15 & lanes1                     // 1 where r >= 128
	v := u & (0x01FF * lanes1) & (low<<9 - low) // r-128 where r >= 128, else 0; in [0, 363]
	hi := v >> 8 & lanes1                       // 1 where r-128 > 255
	return (v | (hi<<8 - hi)) & mEven
}

// h8 filters outputs 0..7 of s (s[j] = source column j-3; needs s[0:15]).
func h8(s []byte, k *[8]uint64) (e, o uint64) {
	s = s[:15]
	a := ld64(s[0:]) & mEven
	e = biasW + a*k[0]
	a = ld64(s[1:]) & mEven
	e += a * k[1]
	o = biasW + a*k[0]
	a = ld64(s[2:]) & mEven
	e += a * k[2]
	o += a * k[1]
	a = ld64(s[3:]) & mEven
	e += a * k[3]
	o += a * k[2]
	a = ld64(s[4:]) & mEven
	e += a * k[4]
	o += a * k[3]
	a = ld64(s[5:]) & mEven
	e += a * k[5]
	o += a * k[4]
	a = ld64(s[6:]) & mEven
	e += a * k[6]
	o += a * k[5]
	l := ld64(s[7:])
	e += (l & mEven) * k[7]
	o += (l&mEven)*k[6] + (l>>8&mEven)*k[7]
	return clamp4(e), clamp4(o)
}

// h4 filters outputs 0..3 of s (needs s[0:11]); lanes 0 and 1 only.
func h4(s []byte, k *[8]uint64) (e, o uint64) {
	s = s[:11]
	a := ld32(s[0:]) & mEven
	e = biasW + a*k[0]
	a = ld32(s[1:]) & mEven
	e += a * k[1]
	o = biasW + a*k[0]
	a = ld32(s[2:]) & mEven
	e += a * k[2]
	o += a * k[1]
	a = ld32(s[3:]) & mEven
	e += a * k[3]
	o += a * k[2]
	a = ld32(s[4:]) & mEven
	e += a * k[4]
	o += a * k[3]
	a = ld32(s[5:]) & mEven
	e += a * k[5]
	o += a * k[4]
	a = ld32(s[6:]) & mEven
	e += a * k[6]
	o += a * k[5]
	l := ld32(s[7:])
	e += (l & mEven) * k[7]
	o += (l&mEven)*k[6] + (l>>8&mEven)*k[7]
	return clamp4(e), clamp4(o)
}

// Bilinear versions: taps 3 and 4 only, both >= 0, no clipping needed.
func h8bil(s []byte, k3, k4 uint64) (e, o uint64) {
	s = s[3:13]
	a3 := ld64(s[0:]) & mEven
	l := ld64(s[1:])
	a4 := l & mEven
	a5 := l >> 8 & mEven
	e = (64*lanes1 + a3*k3 + a4*k4) >> 7 & mEven
	o = (64*lanes1 + a4*k3 + a5*k4) >> 7 & mEven
	return
}

func h4bil(s []byte, k3, k4 uint64) (e, o uint64) {
	s = s[3:9]
	a3 := ld32(s[0:]) & mEven
	l := ld32(s[1:])
	a4 := l & mEven
	a5 := l >> 8 & mEven
	e = (64*lanes1 + a3*k3 + a4*k4) >> 7 & mEven
	o = (64*lanes1 + a4*k3 + a5*k4) >> 7 & mEven
	return
}

// hfunc filters 8 (or 4) outputs horizontally from s (s[j] = column j-3).
type hfunc func(s []byte, k *[8]uint64) (e, o uint64)

func h8b(s []byte, k *[8]uint64) (e, o uint64) { return h8bil(s, k[3], k[4]) }
func h4b(s []byte, k *[8]uint64) (e, o uint64) { return h4bil(s, k[3], k[4]) }

// put8 / put4 store merged lanes (8 or 4 bytes), averaging with d if avg.
func put8(d []byte, e, o uint64, avg bool) {
	m := e | o<<8
	if avg {
		m = avg8(ld64(d[:8]), m)
	}
	st64(d[:8], m)
}

func put4(d []byte, e, o uint64, avg bool) {
	m := e | o<<8
	if avg {
		m = avg4(ld32(d[:4]), m)
	}
	st32(d[:4], m)
}

// predict8 is Predict for 8-bit samples with w%8 == 0 or w == 4 and at
// least one non-zero phase; parameters already validated.
func predict8(dst []byte, dstOff, dstStride int, ref []byte, refOff, refStride, w, h, mx, my, filter int, avg bool) {
	bil := filter == Bilinear
	w4 := w == 4
	if mx == 0 {
		vdirect8(dst, dstOff, dstStride, ref, refOff, refStride, w, h, &kern64[filter][my], bil, avg)
		return
	}
	hf := hfunc(h8)
	switch {
	case w4 && bil:
		hf = h4b
	case w4:
		hf = h4
	case bil:
		hf = h8b
	}
	kx := &kern64[filter][mx]
	if my == 0 {
		for y := 0; y < h; y++ {
			for x := 0; x < w; x += 8 {
				e, o := hf(ref[refOff+x-3:], kx)
				if w4 {
					put4(dst[dstOff+x:], e, o, avg)
				} else {
					put8(dst[dstOff+x:], e, o, avg)
				}
			}
			dstOff += dstStride
			refOff += refStride
		}
		return
	}
	ky := &kern64[filter][my]
	for x := 0; x < w; x += 8 {
		if bil {
			strip2DBil(dst[dstOff+x:], dstStride, ref, refOff+x, refStride, h, hf, kx, ky, w4, avg)
		} else {
			strip2D(dst[dstOff+x:], dstStride, ref, refOff+x, refStride, h, hf, kx, ky, w4, avg)
		}
	}
}

// strip2D runs the 2-D 8-tap filter on one 8-column (or 4-column) strip:
// horizontal pass into a ring of 8 intermediate rows (lane words), vertical
// pass from the ring.
func strip2D(d []byte, dStride int, ref []byte, rOff, rStride, h int, hf hfunc, kx, ky *[8]uint64, w4, avg bool) {
	var re, ro [8]uint64
	p := rOff - 3*rStride - 3
	for i := 0; i < 7; i++ {
		re[i], ro[i] = hf(ref[p:], kx)
		p += rStride
	}
	k0, k1, k2, k3, k4, k5, k6, k7 := ky[0], ky[1], ky[2], ky[3], ky[4], ky[5], ky[6], ky[7]
	dOff := 0
	for y := 0; y < h; y++ {
		re[(y+7)&7], ro[(y+7)&7] = hf(ref[p:], kx)
		p += rStride
		e := biasW + re[y&7]*k0 + re[(y+1)&7]*k1 + re[(y+2)&7]*k2 + re[(y+3)&7]*k3 +
			re[(y+4)&7]*k4 + re[(y+5)&7]*k5 + re[(y+6)&7]*k6 + re[(y+7)&7]*k7
		o := biasW + ro[y&7]*k0 + ro[(y+1)&7]*k1 + ro[(y+2)&7]*k2 + ro[(y+3)&7]*k3 +
			ro[(y+4)&7]*k4 + ro[(y+5)&7]*k5 + ro[(y+6)&7]*k6 + ro[(y+7)&7]*k7
		if w4 {
			put4(d[dOff:], clamp4(e), clamp4(o), avg)
		} else {
			put8(d[dOff:], clamp4(e), clamp4(o), avg)
		}
		dOff += dStride
	}
}

// strip2DBil is strip2D for the bilinear kernels (intermediate rows 0 and
// +1 only).
func strip2DBil(d []byte, dStride int, ref []byte, rOff, rStride, h int, hf hfunc, kx, ky *[8]uint64, w4, avg bool) {
	p := rOff - 3
	pe, po := hf(ref[p:], kx)
	k3, k4 := ky[3], ky[4]
	dOff := 0
	for y := 0; y < h; y++ {
		p += rStride
		ne, no := hf(ref[p:], kx)
		e := (64*lanes1 + pe*k3 + ne*k4) >> 7 & mEven
		o := (64*lanes1 + po*k3 + no*k4) >> 7 & mEven
		if w4 {
			put4(d[dOff:], e, o, avg)
		} else {
			put8(d[dOff:], e, o, avg)
		}
		pe, po = ne, no
		dOff += dStride
	}
}

// vdirect8 is the vertical-only filter reading the source rows directly
// (w%8 == 0 or w == 4).
func vdirect8(dst []byte, dstOff, dstStride int, ref []byte, refOff, refStride, w, h int, k *[8]uint64, bil, avg bool) {
	rs := refStride
	for y := 0; y < h; y++ {
		d := dst[dstOff : dstOff+w]
		for x := 0; x < w; x += 8 {
			var e, o uint64
			if w == 4 {
				if bil {
					e, o = v4bil(ref[refOff:], rs, k[3], k[4])
				} else {
					e, o = v4(ref[refOff-3*rs:], rs, k)
				}
				res := merge(e, o)
				if avg {
					res = avg4(ld32(d[:4]), res)
				}
				st32(d[:4], res)
				break
			}
			if bil {
				e, o = v8bil(ref[refOff+x:], rs, k[3], k[4])
			} else {
				e, o = v8(ref[refOff-3*rs+x:], rs, k)
			}
			res := merge(e, o)
			if avg {
				res = avg8(ld64(d[x:x+8]), res)
			}
			st64(d[x:x+8], res)
		}
		dstOff += dstStride
		refOff += rs
	}
}

// vrowScaled8 filters one output row vertically from the 64-wide
// intermediate of PredictScaled (t starts at intermediate row -3 of the
// output's position).
func vrowScaled8(d, t []byte, w int, k *[8]uint64, bil, avg bool) {
	w4 := w == 4
	for x := 0; x < w; x += 8 {
		var e, o uint64
		switch {
		case bil && w4:
			e, o = v4bil(t[3*64:], 64, k[3], k[4])
		case bil:
			e, o = v8bil(t[3*64+x:], 64, k[3], k[4])
		case w4:
			e, o = v4(t, 64, k)
		default:
			e, o = v8(t[x:], 64, k)
		}
		if w4 {
			put4(d[x:], e, o, avg)
		} else {
			put8(d[x:], e, o, avg)
		}
	}
}

// v8 filters 8 columns vertically; s starts at source row -3.
func v8(s []byte, rs int, k *[8]uint64) (e, o uint64) {
	l := ld64(s[:8])
	e = biasW + (l&mEven)*k[0]
	o = biasW + (l>>8&mEven)*k[0]
	l = ld64(s[rs : rs+8])
	e += (l & mEven) * k[1]
	o += (l >> 8 & mEven) * k[1]
	l = ld64(s[2*rs : 2*rs+8])
	e += (l & mEven) * k[2]
	o += (l >> 8 & mEven) * k[2]
	l = ld64(s[3*rs : 3*rs+8])
	e += (l & mEven) * k[3]
	o += (l >> 8 & mEven) * k[3]
	l = ld64(s[4*rs : 4*rs+8])
	e += (l & mEven) * k[4]
	o += (l >> 8 & mEven) * k[4]
	l = ld64(s[5*rs : 5*rs+8])
	e += (l & mEven) * k[5]
	o += (l >> 8 & mEven) * k[5]
	l = ld64(s[6*rs : 6*rs+8])
	e += (l & mEven) * k[6]
	o += (l >> 8 & mEven) * k[6]
	l = ld64(s[7*rs : 7*rs+8])
	e += (l & mEven) * k[7]
	o += (l >> 8 & mEven) * k[7]
	return clamp4(e), clamp4(o)
}

func v4(s []byte, rs int, k *[8]uint64) (e, o uint64) {
	l := ld32(s[:4])
	e = biasW + (l&mEven)*k[0]
	o = biasW + (l>>8&mEven)*k[0]
	l = ld32(s[rs : rs+4])
	e += (l & mEven) * k[1]
	o += (l >> 8 & mEven) * k[1]
	l = ld32(s[2*rs : 2*rs+4])
	e += (l & mEven) * k[2]
	o += (l >> 8 & mEven) * k[2]
	l = ld32(s[3*rs : 3*rs+4])
	e += (l & mEven) * k[3]
	o += (l >> 8 & mEven) * k[3]
	l = ld32(s[4*rs : 4*rs+4])
	e += (l & mEven) * k[4]
	o += (l >> 8 & mEven) * k[4]
	l = ld32(s[5*rs : 5*rs+4])
	e += (l & mEven) * k[5]
	o += (l >> 8 & mEven) * k[5]
	l = ld32(s[6*rs : 6*rs+4])
	e += (l & mEven) * k[6]
	o += (l >> 8 & mEven) * k[6]
	l = ld32(s[7*rs : 7*rs+4])
	e += (l & mEven) * k[7]
	o += (l >> 8 & mEven) * k[7]
	return clamp4(e), clamp4(o)
}

func v8bil(s []byte, rs int, k3, k4 uint64) (e, o uint64) {
	l0, l1 := ld64(s[:8]), ld64(s[rs:rs+8])
	e = (64*lanes1 + (l0&mEven)*k3 + (l1&mEven)*k4) >> 7 & mEven
	o = (64*lanes1 + (l0>>8&mEven)*k3 + (l1>>8&mEven)*k4) >> 7 & mEven
	return
}

func v4bil(s []byte, rs int, k3, k4 uint64) (e, o uint64) {
	l0, l1 := ld32(s[:4]), ld32(s[rs:rs+4])
	e = (64*lanes1 + (l0&mEven)*k3 + (l1&mEven)*k4) >> 7 & mEven
	o = (64*lanes1 + (l0>>8&mEven)*k3 + (l1>>8&mEven)*k4) >> 7 & mEven
	return
}

// avgBlock8 is avgBlock for bytes, 8 samples per step.
func avgBlock8(dst []byte, dstOff, dstStride int, ref []byte, refOff, refStride, w, h int) {
	for y := 0; y < h; y++ {
		d := dst[dstOff : dstOff+w]
		s := ref[refOff : refOff+w]
		s = s[:len(d)]
		x := 0
		for ; x+8 <= len(d); x += 8 {
			st64(d[x:x+8], avg8(ld64(d[x:x+8]), ld64(s[x:x+8])))
		}
		for ; x < len(d); x++ {
			d[x] = byte((uint(d[x]) + uint(s[x]) + 1) >> 1)
		}
		dstOff += dstStride
		refOff += refStride
	}
}
