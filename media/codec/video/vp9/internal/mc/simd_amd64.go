//go:build goexperiment.simd && amd64

// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.
// AVX2 version co-authored by Claude Opus 5.5 (Anthropic) for Ombrine.

package mc

import "simd/archsimd"

// Experimental AVX2 paths for Predict (unscaled, any filter, w = 4 or a
// multiple of 8, at least one non-zero phase), built only with
// GOEXPERIMENT=simd on amd64 and used when the CPU has AVX2. They compute
// exactly what mc.go / swar8.go compute: the spec's 2-D formula with the
// horizontal pass rounded and clipped to pixels, then the vertical pass.
//
// 8-bit. The horizontal pass pairs taps (0,1), (2,3), (4,5), (6,7) with
// pmaddubsw (pixels unsigned, taps int8). For every VP9 kernel with a
// non-zero phase all taps fit int8 and no pair sum leaves int16 (the
// largest is 127*255 = 32385, sharp tap 3 with tap 2 <= 0), so the
// saturating instruction never saturates. The four pair sums are added
// with wrapping 16-bit adds; the vertical pass multiplies 16-bit words
// (pmullw, low 16 bits) and adds with wrapping too. In both cases the true
// sum v lies in [-13770, 46410] (TestSWARLaneRange), so v + 64 + 16384,
// taken mod 2^16 as unsigned, is exact (in [2678, 62858]): a logical shift
// by 7 gives Round2(v, 7) + 128, and clamping that to [128, 383] then
// subtracting 128 is clip(Round2(v, 7), 0, 255): the SWAR scheme of
// swar8.go with 16 lanes per vector.
//
// 16-bit (10/12-bit streams, any uint16 contents). Samples are biased to
// signed with x ^ 0x8000 (= x - 32768 as int16) and tap pairs are applied
// with pmaddwd into 32-bit sums; since every kernel sums to 128 the bias
// removes as 32768*128, added back with the rounding constant. The sums
// are exact (|sum| < 2^23), then shifted, clamped to maxV and packed with
// vpackusdw (which also clamps negative values to 0).
//
// Averaging (compound prediction) uses pavgb / pavgw, (a + b + 1) >> 1.
//
// The vector loads read up to 13 samples past the right edge of the block
// (always inside the row stride or the following rows); predictSIMD8/16
// return false, leaving the block to the scalar code, when that slack is
// not inside ref.

var useAVX2 = archsimd.X86.AVX2()

var (
	// shufPair[p]: pshufb indices picking, in each 128-bit lane, bytes
	// (i+2p, i+2p+1) for i = 0..7 (the pixels taps 2p, 2p+1 of output i
	// weigh, the lane starting at output 0's column -3).
	shufPair [4][32]int8
	// packLo: pshufb indices moving the low bytes of a lane's 8 words to
	// its first 8 bytes.
	packLo [32]int8
	// perm0123_2345 / perm0145: vpermd indices.
	perm0123_2345 = [8]uint32{0, 1, 2, 3, 2, 3, 4, 5}
	perm0145      = [8]uint32{0, 1, 4, 5, 0, 1, 4, 5}
	// Constant vectors are loaded from these tables rather than built
	// with Broadcast*: the compiler otherwise materialises the scalars
	// early and spills them with legacy-SSE moves, which costs more than
	// the whole 8x8 filter.
	//
	// tapPair8[f][ph][p]: taps 2p (low byte) and 2p+1 as int8, 16 times.
	tapPair8 [4][16][4][16]uint16
	// tap16[f][ph][k]: tap k as a 16-bit two's-complement word, 16 times.
	tap16 [4][16][8][16]uint16
	// tapPair32[f][ph][p]: taps 2p (low half) and 2p+1 as int16, 8 times.
	tapPair32 [4][16][4][8]uint32
	// 8-bit rounding/clamping words (fin8), 16-bit sign bias.
	c8bias, c8lo, c8hi, cSgn [16]uint16
	// 16-bit rounding (rnd16) and the clamp values for 8/10/12 bits and
	// for bilinear (no clamp).
	cRnd16                      [8]int32
	cMax255, cMax1023, cMax4095 [8]int32
	cMax65535                   [8]int32
)

func init() {
	for p := 0; p < 4; p++ {
		for lane := 0; lane < 2; lane++ {
			for i := 0; i < 8; i++ {
				shufPair[p][16*lane+2*i] = int8(i + 2*p)
				shufPair[p][16*lane+2*i+1] = int8(i + 2*p + 1)
			}
		}
	}
	for i := range packLo {
		packLo[i] = -1
	}
	for lane := 0; lane < 2; lane++ {
		for i := 0; i < 8; i++ {
			packLo[16*lane+i] = int8(2 * i)
		}
	}
	for f := range kernels {
		for ph := range kernels[f] {
			k := &kernels[f][ph]
			for t := 0; t < 8; t++ {
				for i := range tap16[f][ph][t] {
					tap16[f][ph][t][i] = uint16(int16(k[t]))
				}
			}
			for p := 0; p < 4; p++ {
				// Phase 0 (tap 128) does not fit int8; it is never used
				// for a horizontal pass (mx != 0 there).
				for i := range tapPair8[f][ph][p] {
					tapPair8[f][ph][p][i] = uint16(uint8(int8(k[2*p]))) | uint16(uint8(int8(k[2*p+1])))<<8
				}
				for i := range tapPair32[f][ph][p] {
					tapPair32[f][ph][p][i] = uint32(uint16(int16(k[2*p]))) | uint32(uint16(int16(k[2*p+1])))<<16
				}
			}
		}
	}
	for i := 0; i < 16; i++ {
		c8bias[i], c8lo[i], c8hi[i], cSgn[i] = 64+16384, 128, 383, 0x8000
	}
	for i := 0; i < 8; i++ {
		cRnd16[i] = rnd16
		cMax255[i], cMax1023[i], cMax4095[i], cMax65535[i] = 255, 1023, 4095, 65535
	}
}

func ld16(a *[16]uint16) archsimd.Uint16x16 { return archsimd.LoadUint16x16Array(a) }
func ld16x(a *[16]uint16) archsimd.Uint16x8 {
	return archsimd.LoadUint16x8Array((*[8]uint16)(a[:8]))
}
func ldPair8(a *[16]uint16) archsimd.Int8x32 { return archsimd.LoadUint16x16Array(a).AsInt8x32() }
func ldPair8x(a *[16]uint16) archsimd.Int8x16 {
	return archsimd.LoadUint16x8Array((*[8]uint16)(a[:8])).AsInt8x16()
}
func ldPair32(a *[8]uint32) archsimd.Int16x16 { return archsimd.LoadUint32x8Array(a).AsInt16x16() }
func ldPair32x(a *[8]uint32) archsimd.Int16x8 {
	return archsimd.LoadUint32x4Array((*[4]uint32)(a[:4])).AsInt16x8()
}
func ldI32(a *[8]int32) archsimd.Int32x8 { return archsimd.LoadInt32x8Array(a) }
func ldI32x(a *[8]int32) archsimd.Int32x4 {
	return archsimd.LoadInt32x4Array((*[4]int32)(a[:4]))
}

// maxTable returns the clamp vector table for maxV (nil if none).
func maxTable(maxV int) *[8]int32 {
	switch maxV {
	case 255:
		return &cMax255
	case 1023:
		return &cMax1023
	case 4095:
		return &cMax4095
	case 65535:
		return &cMax65535
	}
	return nil
}

// slackOK reports whether the vector loads of a block stay inside ref:
// rows up to h-1 (+4 with a vertical pass), columns up to w+12 (hrow16's
// 32-byte load at column w-19).
func slackOK(n, refOff, refStride, w, h, my int) bool {
	rows := h - 1
	if my != 0 {
		rows += 4
	}
	return refOff+rows*refStride+w+13 <= n
}

// ---------------------------------------------------------------------------
// 8-bit

// fin8 turns wrapped 16-bit sums v into clip(Round2(v, 7), 0, 255).
func fin8(v, bias, lo, hi archsimd.Uint16x16) archsimd.Uint16x16 {
	return v.Add(bias).ShiftAllRight(7).Max(lo).Min(hi).Sub(lo)
}

func fin8x(v, bias, lo, hi archsimd.Uint16x8) archsimd.Uint16x8 {
	return v.Add(bias).ShiftAllRight(7).Max(lo).Min(hi).Sub(lo)
}

// pack8 narrows 16 words in [0, 255] (outputs 0..7 in the low lane, 8..15
// in the high one) to 16 bytes.
func pack8(v archsimd.Uint16x16, pk archsimd.Int8x32, perm archsimd.Uint32x8) archsimd.Uint8x16 {
	return v.AsUint8x32().PermuteOrZeroGrouped(pk).AsUint32x8().Permute(perm).AsUint8x32().GetLo()
}

// pack8x narrows 8 words in [0, 255] to 8 bytes (as a little-endian word).
func pack8x(v archsimd.Uint16x8, pk archsimd.Int8x16) uint64 {
	return v.AsUint8x16().PermuteOrZero(pk).AsUint64x2().GetElem(0)
}

func store16(d []byte, v archsimd.Uint8x16, avg bool) {
	d = d[:16]
	if avg {
		v = v.Average(archsimd.LoadUint8x16(d))
	}
	v.Store(d)
}

// store8or4 stores the low w (8 or 4) bytes of m.
func store8or4(d []byte, m uint64, w int, avg bool) {
	if w == 8 {
		if avg {
			m = avg8(ld64(d[:8]), m)
		}
		st64(d[:8], m)
		return
	}
	if avg {
		m = avg4(ld32(d[:4]), m)
	}
	st32(d[:4], m)
}

// predictSIMD is the hook called by Predict (parameters validated, at
// least one non-zero phase); false leaves the block to the scalar code.
func predictSIMD[P Pixel](dst []P, dstOff, dstStride int, ref []P, refOff, refStride, w, h, mx, my, filter int, avg bool, maxV int) bool {
	if !useAVX2 {
		return false
	}
	switch d := any(dst).(type) {
	case []uint8:
		return predictSIMD8(d, dstOff, dstStride, any(ref).([]uint8), refOff, refStride, w, h, mx, my, filter, avg)
	case []uint16:
		return predictSIMD16(d, dstOff, dstStride, any(ref).([]uint16), refOff, refStride, w, h, mx, my, filter, avg, maxV)
	}
	return false
}

func predictSIMD8(dst []uint8, dstOff, dstStride int, ref []uint8, refOff, refStride, w, h, mx, my, filter int, avg bool) bool {
	if (w != 4 && w&7 != 0) || !slackOK(len(ref), refOff, refStride, w, h, my) {
		return false
	}
	w16 := w &^ 15
	// The two-rows-per-vector paths of narrow blocks read up to two rows
	// further down and 32 bytes from column w16-3.
	rows := h + 1
	if my != 0 {
		rows += 4
	}
	pairOK := refOff+rows*refStride+w16+29 <= len(ref)
	switch {
	case my == 0:
		kp := &tapPair8[filter][mx]
		if w16 > 0 {
			hOnly8(dst, dstOff, dstStride, ref, refOff, refStride, w16, h, kp, avg)
		}
		if w16 < w {
			if pairOK {
				hOnly8p(dst, dstOff+w16, dstStride, ref, refOff+w16, refStride, w-w16, h, kp, avg)
			} else {
				hOnly8x(dst, dstOff+w16, dstStride, ref, refOff+w16, refStride, w-w16, h, kp, avg)
			}
		}
	case mx == 0:
		k := &tap16[filter][my]
		if w16 > 0 {
			vOnly8(dst, dstOff, dstStride, ref, refOff, refStride, w16, h, k, avg)
		}
		if w16 < w {
			if pairOK {
				vOnly8p(dst, dstOff+w16, dstStride, ref, refOff+w16, refStride, w-w16, h, k, avg)
			} else {
				vOnly8x(dst, dstOff+w16, dstStride, ref, refOff+w16, refStride, w-w16, h, k, avg)
			}
		}
	default:
		kp, k := &tapPair8[filter][mx], &tap16[filter][my]
		if w16 > 0 {
			twoD8(dst, dstOff, dstStride, ref, refOff, refStride, w16, h, kp, k, avg)
		}
		if w16 < w {
			if pairOK {
				twoD8p(dst, dstOff+w16, dstStride, ref, refOff+w16, refStride, w-w16, h, kp, k, avg)
			} else {
				twoD8x(dst, dstOff+w16, dstStride, ref, refOff+w16, refStride, w-w16, h, kp, k, avg)
			}
		}
	}
	return true
}

// hrow16 returns outputs 0..15 of the horizontal filter as words in
// [0, 255]; s[0] is output 0's column -3, s[:32] must be readable.
func hrow16(s []byte, s0, s1, s2, s3, k0, k1, k2, k3 archsimd.Int8x32, perm archsimd.Uint32x8, bias, lo, hi archsimd.Uint16x16) archsimd.Uint16x16 {
	v := archsimd.LoadUint8x32(s[:32]).AsUint32x8().Permute(perm).AsUint8x32()
	a := v.PermuteOrZeroGrouped(s0).DotProductPairsSaturated(k0)
	b := v.PermuteOrZeroGrouped(s1).DotProductPairsSaturated(k1)
	c := v.PermuteOrZeroGrouped(s2).DotProductPairsSaturated(k2)
	d := v.PermuteOrZeroGrouped(s3).DotProductPairsSaturated(k3)
	return fin8(a.Add(b).Add(c.Add(d)).AsUint16x16(), bias, lo, hi)
}

// hrow8 is hrow16 for outputs 0..7 (s[:16] readable).
func hrow8(s []byte, s0, s1, s2, s3, k0, k1, k2, k3 archsimd.Int8x16, bias, lo, hi archsimd.Uint16x8) archsimd.Uint16x8 {
	v := archsimd.LoadUint8x16(s[:16])
	a := v.PermuteOrZero(s0).DotProductPairsSaturated(k0)
	b := v.PermuteOrZero(s1).DotProductPairsSaturated(k1)
	c := v.PermuteOrZero(s2).DotProductPairsSaturated(k2)
	d := v.PermuteOrZero(s3).DotProductPairsSaturated(k3)
	return fin8x(a.Add(b).Add(c.Add(d)).AsUint16x8(), bias, lo, hi)
}

// hOnly8 filters a block of width w%16 == 0 horizontally.
func hOnly8(dst []byte, dstOff, dstStride int, ref []byte, refOff, refStride, w, h int, kp *[4][16]uint16, avg bool) {
	s0 := archsimd.LoadInt8x32Array(&shufPair[0])
	s1 := archsimd.LoadInt8x32Array(&shufPair[1])
	s2 := archsimd.LoadInt8x32Array(&shufPair[2])
	s3 := archsimd.LoadInt8x32Array(&shufPair[3])
	k0, k1, k2, k3 := ldPair8(&kp[0]), ldPair8(&kp[1]), ldPair8(&kp[2]), ldPair8(&kp[3])
	pk := archsimd.LoadInt8x32Array(&packLo)
	perm := archsimd.LoadUint32x8Array(&perm0123_2345)
	pperm := archsimd.LoadUint32x8Array(&perm0145)
	bias, lo, hi := ld16(&c8bias), ld16(&c8lo), ld16(&c8hi)
	for y := 0; y < h; y++ {
		s := ref[refOff-3:]
		d := dst[dstOff:]
		for x := 0; x < w; x += 16 {
			v := hrow16(s[x:], s0, s1, s2, s3, k0, k1, k2, k3, perm, bias, lo, hi)
			store16(d[x:], pack8(v, pk, pperm), avg)
		}
		refOff += refStride
		dstOff += dstStride
	}
}

// hOnly8x filters a block of width 8 or 4 horizontally.
func hOnly8x(dst []byte, dstOff, dstStride int, ref []byte, refOff, refStride, w, h int, kp *[4][16]uint16, avg bool) {
	s0 := archsimd.LoadInt8x16Array((*[16]int8)(shufPair[0][:16]))
	s1 := archsimd.LoadInt8x16Array((*[16]int8)(shufPair[1][:16]))
	s2 := archsimd.LoadInt8x16Array((*[16]int8)(shufPair[2][:16]))
	s3 := archsimd.LoadInt8x16Array((*[16]int8)(shufPair[3][:16]))
	k0, k1, k2, k3 := ldPair8x(&kp[0]), ldPair8x(&kp[1]), ldPair8x(&kp[2]), ldPair8x(&kp[3])
	pk := archsimd.LoadInt8x16Array((*[16]int8)(packLo[:16]))
	bias, lo, hi := ld16x(&c8bias), ld16x(&c8lo), ld16x(&c8hi)
	for y := 0; y < h; y++ {
		v := hrow8(ref[refOff-3:], s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
		store8or4(dst[dstOff:], pack8x(v, pk), w, avg)
		refOff += refStride
		dstOff += dstStride
	}
}

// vsum16 is the vertical 8-tap sum of eight word rows (wrapping).
func vsum16(r0, r1, r2, r3, r4, r5, r6, r7, t0, t1, t2, t3, t4, t5, t6, t7 archsimd.Uint16x16) archsimd.Uint16x16 {
	a := r0.Mul(t0).Add(r1.Mul(t1))
	b := r2.Mul(t2).Add(r3.Mul(t3))
	c := r4.Mul(t4).Add(r5.Mul(t5))
	d := r6.Mul(t6).Add(r7.Mul(t7))
	return a.Add(b).Add(c.Add(d))
}

func vsum8(r0, r1, r2, r3, r4, r5, r6, r7, t0, t1, t2, t3, t4, t5, t6, t7 archsimd.Uint16x8) archsimd.Uint16x8 {
	a := r0.Mul(t0).Add(r1.Mul(t1))
	b := r2.Mul(t2).Add(r3.Mul(t3))
	c := r4.Mul(t4).Add(r5.Mul(t5))
	d := r6.Mul(t6).Add(r7.Mul(t7))
	return a.Add(b).Add(c.Add(d))
}

func ldw16(s []byte) archsimd.Uint16x16 { return archsimd.LoadUint8x16(s[:16]).ExtendToUint16() }
func ldw8(s []byte) archsimd.Uint16x8   { return archsimd.LoadUint8x16(s[:16]).ExtendLo8ToUint16() }

// vOnly8 filters a block of width w%16 == 0 vertically.
func vOnly8(dst []byte, dstOff, dstStride int, ref []byte, refOff, refStride, w, h int, k *[8][16]uint16, avg bool) {
	t0, t1, t2, t3 := ld16(&k[0]), ld16(&k[1]), ld16(&k[2]), ld16(&k[3])
	t4, t5, t6, t7 := ld16(&k[4]), ld16(&k[5]), ld16(&k[6]), ld16(&k[7])
	pk := archsimd.LoadInt8x32Array(&packLo)
	pperm := archsimd.LoadUint32x8Array(&perm0145)
	bias, lo, hi := ld16(&c8bias), ld16(&c8lo), ld16(&c8hi)
	rs := refStride
	for x := 0; x < w; x += 16 {
		o := refOff - 3*rs + x
		r0, r1, r2 := ldw16(ref[o:]), ldw16(ref[o+rs:]), ldw16(ref[o+2*rs:])
		r3, r4, r5 := ldw16(ref[o+3*rs:]), ldw16(ref[o+4*rs:]), ldw16(ref[o+5*rs:])
		r6 := ldw16(ref[o+6*rs:])
		o += 7 * rs
		d := dstOff + x
		for y := 0; y < h; y++ {
			r7 := ldw16(ref[o:])
			v := fin8(vsum16(r0, r1, r2, r3, r4, r5, r6, r7, t0, t1, t2, t3, t4, t5, t6, t7), bias, lo, hi)
			store16(dst[d:], pack8(v, pk, pperm), avg)
			r0, r1, r2, r3, r4, r5, r6 = r1, r2, r3, r4, r5, r6, r7
			o += rs
			d += dstStride
		}
	}
}

// vOnly8x filters a block of width 8 or 4 vertically.
func vOnly8x(dst []byte, dstOff, dstStride int, ref []byte, refOff, refStride, w, h int, k *[8][16]uint16, avg bool) {
	t0, t1, t2, t3 := ld16x(&k[0]), ld16x(&k[1]), ld16x(&k[2]), ld16x(&k[3])
	t4, t5, t6, t7 := ld16x(&k[4]), ld16x(&k[5]), ld16x(&k[6]), ld16x(&k[7])
	pk := archsimd.LoadInt8x16Array((*[16]int8)(packLo[:16]))
	bias, lo, hi := ld16x(&c8bias), ld16x(&c8lo), ld16x(&c8hi)
	rs := refStride
	o := refOff - 3*rs
	r0, r1, r2 := ldw8(ref[o:]), ldw8(ref[o+rs:]), ldw8(ref[o+2*rs:])
	r3, r4, r5 := ldw8(ref[o+3*rs:]), ldw8(ref[o+4*rs:]), ldw8(ref[o+5*rs:])
	r6 := ldw8(ref[o+6*rs:])
	o += 7 * rs
	d := dstOff
	for y := 0; y < h; y++ {
		r7 := ldw8(ref[o:])
		v := fin8x(vsum8(r0, r1, r2, r3, r4, r5, r6, r7, t0, t1, t2, t3, t4, t5, t6, t7), bias, lo, hi)
		store8or4(dst[d:], pack8x(v, pk), w, avg)
		r0, r1, r2, r3, r4, r5, r6 = r1, r2, r3, r4, r5, r6, r7
		o += rs
		d += dstStride
	}
}

// twoD8 runs the horizontal pass row by row into a sliding window of
// eight filtered rows and the vertical pass from the window (no
// intermediate buffer); width w%16 == 0.
func twoD8(dst []byte, dstOff, dstStride int, ref []byte, refOff, refStride, w, h int, kp *[4][16]uint16, k *[8][16]uint16, avg bool) {
	s0 := archsimd.LoadInt8x32Array(&shufPair[0])
	s1 := archsimd.LoadInt8x32Array(&shufPair[1])
	s2 := archsimd.LoadInt8x32Array(&shufPair[2])
	s3 := archsimd.LoadInt8x32Array(&shufPair[3])
	k0, k1, k2, k3 := ldPair8(&kp[0]), ldPair8(&kp[1]), ldPair8(&kp[2]), ldPair8(&kp[3])
	perm := archsimd.LoadUint32x8Array(&perm0123_2345)
	bias, lo, hi := ld16(&c8bias), ld16(&c8lo), ld16(&c8hi)
	rs := refStride
	for x := 0; x < w; x += 16 {
		o := refOff - 3*rs - 3 + x
		r0 := hrow16(ref[o:], s0, s1, s2, s3, k0, k1, k2, k3, perm, bias, lo, hi)
		r1 := hrow16(ref[o+rs:], s0, s1, s2, s3, k0, k1, k2, k3, perm, bias, lo, hi)
		r2 := hrow16(ref[o+2*rs:], s0, s1, s2, s3, k0, k1, k2, k3, perm, bias, lo, hi)
		r3 := hrow16(ref[o+3*rs:], s0, s1, s2, s3, k0, k1, k2, k3, perm, bias, lo, hi)
		r4 := hrow16(ref[o+4*rs:], s0, s1, s2, s3, k0, k1, k2, k3, perm, bias, lo, hi)
		r5 := hrow16(ref[o+5*rs:], s0, s1, s2, s3, k0, k1, k2, k3, perm, bias, lo, hi)
		r6 := hrow16(ref[o+6*rs:], s0, s1, s2, s3, k0, k1, k2, k3, perm, bias, lo, hi)
		o += 7 * rs
		d := dstOff + x
		for y := 0; y < h; y++ {
			r7 := hrow16(ref[o:], s0, s1, s2, s3, k0, k1, k2, k3, perm, bias, lo, hi)
			v := fin8(vsum16(r0, r1, r2, r3, r4, r5, r6, r7, ld16(&k[0]), ld16(&k[1]), ld16(&k[2]), ld16(&k[3]),
				ld16(&k[4]), ld16(&k[5]), ld16(&k[6]), ld16(&k[7])), bias, lo, hi)
			store16(dst[d:], pack8(v, archsimd.LoadInt8x32Array(&packLo), archsimd.LoadUint32x8Array(&perm0145)), avg)
			r0, r1, r2, r3, r4, r5, r6 = r1, r2, r3, r4, r5, r6, r7
			o += rs
			d += dstStride
		}
	}
}

// twoD8x is twoD8 for width 8 or 4.
func twoD8x(dst []byte, dstOff, dstStride int, ref []byte, refOff, refStride, w, h int, kp *[4][16]uint16, k *[8][16]uint16, avg bool) {
	s0 := archsimd.LoadInt8x16Array((*[16]int8)(shufPair[0][:16]))
	s1 := archsimd.LoadInt8x16Array((*[16]int8)(shufPair[1][:16]))
	s2 := archsimd.LoadInt8x16Array((*[16]int8)(shufPair[2][:16]))
	s3 := archsimd.LoadInt8x16Array((*[16]int8)(shufPair[3][:16]))
	k0, k1, k2, k3 := ldPair8x(&kp[0]), ldPair8x(&kp[1]), ldPair8x(&kp[2]), ldPair8x(&kp[3])
	bias, lo, hi := ld16x(&c8bias), ld16x(&c8lo), ld16x(&c8hi)
	rs := refStride
	o := refOff - 3*rs - 3
	r0 := hrow8(ref[o:], s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
	r1 := hrow8(ref[o+rs:], s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
	r2 := hrow8(ref[o+2*rs:], s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
	r3 := hrow8(ref[o+3*rs:], s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
	r4 := hrow8(ref[o+4*rs:], s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
	r5 := hrow8(ref[o+5*rs:], s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
	r6 := hrow8(ref[o+6*rs:], s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
	o += 7 * rs
	d := dstOff
	for y := 0; y < h; y++ {
		r7 := hrow8(ref[o:], s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
		v := fin8x(vsum8(r0, r1, r2, r3, r4, r5, r6, r7, ld16x(&k[0]), ld16x(&k[1]), ld16x(&k[2]), ld16x(&k[3]),
			ld16x(&k[4]), ld16x(&k[5]), ld16x(&k[6]), ld16x(&k[7])), bias, lo, hi)
		store8or4(dst[d:], pack8x(v, archsimd.LoadInt8x16Array((*[16]int8)(packLo[:16]))), w, avg)
		r0, r1, r2, r3, r4, r5, r6 = r1, r2, r3, r4, r5, r6, r7
		o += rs
		d += dstStride
	}
}

// Narrow blocks (w = 8 or 4) with two rows per 256-bit vector: lane 0
// holds row j, lane 1 row j+1 ("pair" P_j). The vertical filter of output
// rows y, y+1 weighs P_y .. P_{y+7}; pairs at even offsets come from the
// loads / horizontal pass, those at odd offsets are recombined from their
// neighbours with vperm2i128 (Q_j = P_{j-1}.hi : P_{j+1}.lo). Up to two
// rows past the block's last source row are read (results unused).

// hpair returns the horizontal filter of rows 0 and 1 of s (outputs 0..7
// in each lane); s[0] is output 0's column -3, s[:32] and s[rs:rs+16]
// readable.
func hpair(s []byte, rs int, s0, s1, s2, s3, k0, k1, k2, k3 archsimd.Int8x32, bias, lo, hi archsimd.Uint16x16) archsimd.Uint16x16 {
	v := archsimd.LoadUint8x32(s[:32]).SetHi(archsimd.LoadUint8x16(s[rs : rs+16]))
	a := v.PermuteOrZeroGrouped(s0).DotProductPairsSaturated(k0)
	b := v.PermuteOrZeroGrouped(s1).DotProductPairsSaturated(k1)
	c := v.PermuteOrZeroGrouped(s2).DotProductPairsSaturated(k2)
	d := v.PermuteOrZeroGrouped(s3).DotProductPairsSaturated(k3)
	return fin8(a.Add(b).Add(c.Add(d)).AsUint16x16(), bias, lo, hi)
}

// vpair loads the first 8 bytes of rows 0 and 1 of s as words.
func vpair(s []byte, rs int) archsimd.Uint16x16 {
	a := archsimd.LoadUint8x16(s[:16]).AsUint64x2()
	b := archsimd.LoadUint8x16(s[rs : rs+16]).AsUint64x2()
	return a.InterleaveLo(b).AsUint8x16().ExtendToUint16()
}

// mid returns Q = p.hi : n.lo.
func mid(p, n archsimd.Uint16x16) archsimd.Uint16x16 { return p.ConcatPermute128Scalars(1, 2, n) }

// storePair stores output rows y (lane 0) and y+1 (lane 1, if y+1 < h) of
// v, words in [0, 255], w (8 or 4) bytes each.
func storePair(dst []byte, d, dstStride int, v archsimd.Uint16x16, pk archsimd.Int8x32, w int, second, avg bool) {
	p := v.AsUint8x32().PermuteOrZeroGrouped(pk)
	store8or4(dst[d:], p.GetLo().AsUint64x2().GetElem(0), w, avg)
	if second {
		store8or4(dst[d+dstStride:], p.GetHi().AsUint64x2().GetElem(0), w, avg)
	}
}

func hOnly8p(dst []byte, dstOff, dstStride int, ref []byte, refOff, refStride, w, h int, kp *[4][16]uint16, avg bool) {
	s0 := archsimd.LoadInt8x32Array(&shufPair[0])
	s1 := archsimd.LoadInt8x32Array(&shufPair[1])
	s2 := archsimd.LoadInt8x32Array(&shufPair[2])
	s3 := archsimd.LoadInt8x32Array(&shufPair[3])
	k0, k1, k2, k3 := ldPair8(&kp[0]), ldPair8(&kp[1]), ldPair8(&kp[2]), ldPair8(&kp[3])
	pk := archsimd.LoadInt8x32Array(&packLo)
	bias, lo, hi := ld16(&c8bias), ld16(&c8lo), ld16(&c8hi)
	o := refOff - 3
	for y := 0; y < h; y += 2 {
		v := hpair(ref[o:], refStride, s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
		storePair(dst, dstOff, dstStride, v, pk, w, y+1 < h, avg)
		o += 2 * refStride
		dstOff += 2 * dstStride
	}
}

func vOnly8p(dst []byte, dstOff, dstStride int, ref []byte, refOff, refStride, w, h int, k *[8][16]uint16, avg bool) {
	t0, t1, t2, t3 := ld16(&k[0]), ld16(&k[1]), ld16(&k[2]), ld16(&k[3])
	t4, t5, t6, t7 := ld16(&k[4]), ld16(&k[5]), ld16(&k[6]), ld16(&k[7])
	pk := archsimd.LoadInt8x32Array(&packLo)
	bias, lo, hi := ld16(&c8bias), ld16(&c8lo), ld16(&c8hi)
	rs := refStride
	o := refOff - 3*rs
	p0, p2, p4, p6 := vpair(ref[o:], rs), vpair(ref[o+2*rs:], rs), vpair(ref[o+4*rs:], rs), vpair(ref[o+6*rs:], rs)
	q1, q3, q5 := mid(p0, p2), mid(p2, p4), mid(p4, p6)
	o += 8 * rs
	for y := 0; y < h; y += 2 {
		p8 := vpair(ref[o:], rs)
		q7 := mid(p6, p8)
		v := fin8(vsum16(p0, q1, p2, q3, p4, q5, p6, q7, t0, t1, t2, t3, t4, t5, t6, t7), bias, lo, hi)
		storePair(dst, dstOff, dstStride, v, pk, w, y+1 < h, avg)
		p0, q1, p2, q3, p4, q5, p6 = p2, q3, p4, q5, p6, q7, p8
		o += 2 * rs
		dstOff += 2 * dstStride
	}
}

func twoD8p(dst []byte, dstOff, dstStride int, ref []byte, refOff, refStride, w, h int, kp *[4][16]uint16, k *[8][16]uint16, avg bool) {
	s0 := archsimd.LoadInt8x32Array(&shufPair[0])
	s1 := archsimd.LoadInt8x32Array(&shufPair[1])
	s2 := archsimd.LoadInt8x32Array(&shufPair[2])
	s3 := archsimd.LoadInt8x32Array(&shufPair[3])
	k0, k1, k2, k3 := ldPair8(&kp[0]), ldPair8(&kp[1]), ldPair8(&kp[2]), ldPair8(&kp[3])
	bias, lo, hi := ld16(&c8bias), ld16(&c8lo), ld16(&c8hi)
	rs := refStride
	o := refOff - 3*rs - 3
	p0 := hpair(ref[o:], rs, s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
	p2 := hpair(ref[o+2*rs:], rs, s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
	p4 := hpair(ref[o+4*rs:], rs, s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
	p6 := hpair(ref[o+6*rs:], rs, s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
	q1, q3, q5 := mid(p0, p2), mid(p2, p4), mid(p4, p6)
	o += 8 * rs
	for y := 0; y < h; y += 2 {
		p8 := hpair(ref[o:], rs, s0, s1, s2, s3, k0, k1, k2, k3, bias, lo, hi)
		q7 := mid(p6, p8)
		v := fin8(vsum16(p0, q1, p2, q3, p4, q5, p6, q7, ld16(&k[0]), ld16(&k[1]), ld16(&k[2]), ld16(&k[3]),
			ld16(&k[4]), ld16(&k[5]), ld16(&k[6]), ld16(&k[7])), bias, lo, hi)
		storePair(dst, dstOff, dstStride, v, archsimd.LoadInt8x32Array(&packLo), w, y+1 < h, avg)
		p0, q1, p2, q3, p4, q5, p6 = p2, q3, p4, q5, p6, q7, p8
		o += 2 * rs
		dstOff += 2 * dstStride
	}
}

// ---------------------------------------------------------------------------
// 16-bit

func predictSIMD16(dst []uint16, dstOff, dstStride int, ref []uint16, refOff, refStride, w, h, mx, my, filter int, avg bool, maxV int) bool {
	if (w != 4 && w&7 != 0) || !slackOK(len(ref), refOff, refStride, w, h, my) {
		return false
	}
	if filter == Bilinear {
		// The scalar bilinear code does not clip (its result cannot
		// exceed the input range); samples above maxV pass through.
		maxV = 0xFFFF
	}
	mt := maxTable(maxV)
	if mt == nil {
		return false
	}
	w16 := w &^ 15
	switch {
	case my == 0:
		kp := &tapPair32[filter][mx]
		if w16 > 0 {
			hOnly16(dst, dstOff, dstStride, ref, refOff, refStride, w16, h, kp, mt, avg)
		}
		if w16 < w {
			hOnly16x(dst, dstOff+w16, dstStride, ref, refOff+w16, refStride, w-w16, h, kp, mt, avg)
		}
	case mx == 0:
		kp := &tapPair32[filter][my]
		if w16 > 0 {
			vOnly16(dst, dstOff, dstStride, ref, refOff, refStride, w16, h, kp, mt, avg)
		}
		if w16 < w {
			vOnly16x(dst, dstOff+w16, dstStride, ref, refOff+w16, refStride, w-w16, h, kp, mt, avg)
		}
	default:
		kx, ky := &tapPair32[filter][mx], &tapPair32[filter][my]
		if w16 > 0 {
			twoD16(dst, dstOff, dstStride, ref, refOff, refStride, w16, h, kx, ky, mt, avg)
		}
		if w16 < w {
			twoD16x(dst, dstOff+w16, dstStride, ref, refOff+w16, refStride, w-w16, h, kx, ky, mt, avg)
		}
	}
	return true
}

// Rounding constant of the 16-bit paths: 64 plus the sample bias removed
// by the kernels (32768 * 128).
const rnd16 = 64 + 32768*128

// dotW16 returns the 8-tap sums (biased, see rnd16) of outputs 0, 2, 4,
// 6 | 8, 10, 12, 14 for s[0] = output 0's column -3 (s[:22] readable);
// dotW16(s[1:]) gives the odd outputs.
func dotW16(s []uint16, k0, k1, k2, k3 archsimd.Int16x16, sgn archsimd.Uint16x16) archsimd.Int32x8 {
	s = s[:22]
	a := archsimd.LoadUint16x16(s[0:16]).Xor(sgn).AsInt16x16().DotProductPairs(k0)
	b := archsimd.LoadUint16x16(s[2:18]).Xor(sgn).AsInt16x16().DotProductPairs(k1)
	c := archsimd.LoadUint16x16(s[4:20]).Xor(sgn).AsInt16x16().DotProductPairs(k2)
	d := archsimd.LoadUint16x16(s[6:22]).Xor(sgn).AsInt16x16().DotProductPairs(k3)
	return a.Add(b).Add(c.Add(d))
}

func dotW8(s []uint16, k0, k1, k2, k3 archsimd.Int16x8, sgn archsimd.Uint16x8) archsimd.Int32x4 {
	s = s[:14]
	a := archsimd.LoadUint16x8(s[0:8]).Xor(sgn).AsInt16x8().DotProductPairs(k0)
	b := archsimd.LoadUint16x8(s[2:10]).Xor(sgn).AsInt16x8().DotProductPairs(k1)
	c := archsimd.LoadUint16x8(s[4:12]).Xor(sgn).AsInt16x8().DotProductPairs(k2)
	d := archsimd.LoadUint16x8(s[6:14]).Xor(sgn).AsInt16x8().DotProductPairs(k3)
	return a.Add(b).Add(c.Add(d))
}

// finW16 rounds, clamps to [0, maxV] and interleaves even and odd output
// sums into 16 words in order.
func finW16(e, o, rnd, maxv archsimd.Int32x8) archsimd.Uint16x16 {
	e = e.Add(rnd).ShiftAllRight(7).Min(maxv)
	o = o.Add(rnd).ShiftAllRight(7).Min(maxv)
	return e.InterleaveLoGrouped(o).SaturateToUint16ConcatGrouped(e.InterleaveHiGrouped(o))
}

func finW8(e, o, rnd, maxv archsimd.Int32x4) archsimd.Uint16x8 {
	e = e.Add(rnd).ShiftAllRight(7).Min(maxv)
	o = o.Add(rnd).ShiftAllRight(7).Min(maxv)
	return e.InterleaveLo(o).SaturateToUint16Concat(e.InterleaveHi(o))
}

// vsumW16 applies the vertical filter to eight rows of 16 signed words
// (biased samples or clamped intermediates); the result is clamped to
// [0, maxV].
func vsumW16(r0, r1, r2, r3, r4, r5, r6, r7, k0, k1, k2, k3 archsimd.Int16x16, rnd, maxv archsimd.Int32x8) archsimd.Uint16x16 {
	lo := r0.InterleaveLoGrouped(r1).DotProductPairs(k0).Add(r2.InterleaveLoGrouped(r3).DotProductPairs(k1)).
		Add(r4.InterleaveLoGrouped(r5).DotProductPairs(k2).Add(r6.InterleaveLoGrouped(r7).DotProductPairs(k3)))
	hi := r0.InterleaveHiGrouped(r1).DotProductPairs(k0).Add(r2.InterleaveHiGrouped(r3).DotProductPairs(k1)).
		Add(r4.InterleaveHiGrouped(r5).DotProductPairs(k2).Add(r6.InterleaveHiGrouped(r7).DotProductPairs(k3)))
	lo = lo.Add(rnd).ShiftAllRight(7).Min(maxv)
	hi = hi.Add(rnd).ShiftAllRight(7).Min(maxv)
	return lo.SaturateToUint16ConcatGrouped(hi)
}

func vsumW8(r0, r1, r2, r3, r4, r5, r6, r7, k0, k1, k2, k3 archsimd.Int16x8, rnd, maxv archsimd.Int32x4) archsimd.Uint16x8 {
	lo := r0.InterleaveLo(r1).DotProductPairs(k0).Add(r2.InterleaveLo(r3).DotProductPairs(k1)).
		Add(r4.InterleaveLo(r5).DotProductPairs(k2).Add(r6.InterleaveLo(r7).DotProductPairs(k3)))
	hi := r0.InterleaveHi(r1).DotProductPairs(k0).Add(r2.InterleaveHi(r3).DotProductPairs(k1)).
		Add(r4.InterleaveHi(r5).DotProductPairs(k2).Add(r6.InterleaveHi(r7).DotProductPairs(k3)))
	lo = lo.Add(rnd).ShiftAllRight(7).Min(maxv)
	hi = hi.Add(rnd).ShiftAllRight(7).Min(maxv)
	return lo.SaturateToUint16Concat(hi)
}

func storeW16(d []uint16, v archsimd.Uint16x16, avg bool) {
	d = d[:16]
	if avg {
		v = v.Average(archsimd.LoadUint16x16(d))
	}
	v.Store(d)
}

// storeW8or4 stores the first w (8 or 4) words of v.
func storeW8or4(d []uint16, v archsimd.Uint16x8, w int, avg bool) {
	if w == 8 {
		d = d[:8]
		if avg {
			v = v.Average(archsimd.LoadUint16x8(d))
		}
		v.Store(d)
		return
	}
	d = d[:4]
	if avg {
		var t [8]uint16
		copy(t[:4], d)
		v = v.Average(archsimd.LoadUint16x8Array(&t))
	}
	q := v.AsUint64x2().GetElem(0)
	d[0], d[1], d[2], d[3] = uint16(q), uint16(q>>16), uint16(q>>32), uint16(q>>48)
}

func hOnly16(dst []uint16, dstOff, dstStride int, ref []uint16, refOff, refStride, w, h int, kp *[4][8]uint32, mt *[8]int32, avg bool) {
	k0, k1, k2, k3 := ldPair32(&kp[0]), ldPair32(&kp[1]), ldPair32(&kp[2]), ldPair32(&kp[3])
	sgn, rnd, mv := ld16(&cSgn), ldI32(&cRnd16), ldI32(mt)
	for y := 0; y < h; y++ {
		s := ref[refOff-3:]
		d := dst[dstOff:]
		for x := 0; x < w; x += 16 {
			e := dotW16(s[x:], k0, k1, k2, k3, sgn)
			o := dotW16(s[x+1:], k0, k1, k2, k3, sgn)
			storeW16(d[x:], finW16(e, o, rnd, mv), avg)
		}
		refOff += refStride
		dstOff += dstStride
	}
}

func hOnly16x(dst []uint16, dstOff, dstStride int, ref []uint16, refOff, refStride, w, h int, kp *[4][8]uint32, mt *[8]int32, avg bool) {
	k0, k1, k2, k3 := ldPair32x(&kp[0]), ldPair32x(&kp[1]), ldPair32x(&kp[2]), ldPair32x(&kp[3])
	sgn, rnd, mv := ld16x(&cSgn), ldI32x(&cRnd16), ldI32x(mt)
	for y := 0; y < h; y++ {
		s := ref[refOff-3:]
		e := dotW8(s, k0, k1, k2, k3, sgn)
		o := dotW8(s[1:], k0, k1, k2, k3, sgn)
		storeW8or4(dst[dstOff:], finW8(e, o, rnd, mv), w, avg)
		refOff += refStride
		dstOff += dstStride
	}
}

func ldsW16(s []uint16, sgn archsimd.Uint16x16) archsimd.Int16x16 {
	return archsimd.LoadUint16x16(s[:16]).Xor(sgn).AsInt16x16()
}

func ldsW8(s []uint16, sgn archsimd.Uint16x8) archsimd.Int16x8 {
	return archsimd.LoadUint16x8(s[:8]).Xor(sgn).AsInt16x8()
}

func vOnly16(dst []uint16, dstOff, dstStride int, ref []uint16, refOff, refStride, w, h int, kp *[4][8]uint32, mt *[8]int32, avg bool) {
	k0, k1, k2, k3 := ldPair32(&kp[0]), ldPair32(&kp[1]), ldPair32(&kp[2]), ldPair32(&kp[3])
	sgn, rnd, mv := ld16(&cSgn), ldI32(&cRnd16), ldI32(mt)
	rs := refStride
	for x := 0; x < w; x += 16 {
		o := refOff - 3*rs + x
		r0, r1, r2 := ldsW16(ref[o:], sgn), ldsW16(ref[o+rs:], sgn), ldsW16(ref[o+2*rs:], sgn)
		r3, r4, r5 := ldsW16(ref[o+3*rs:], sgn), ldsW16(ref[o+4*rs:], sgn), ldsW16(ref[o+5*rs:], sgn)
		r6 := ldsW16(ref[o+6*rs:], sgn)
		o += 7 * rs
		d := dstOff + x
		for y := 0; y < h; y++ {
			r7 := ldsW16(ref[o:], sgn)
			storeW16(dst[d:], vsumW16(r0, r1, r2, r3, r4, r5, r6, r7, k0, k1, k2, k3, rnd, mv), avg)
			r0, r1, r2, r3, r4, r5, r6 = r1, r2, r3, r4, r5, r6, r7
			o += rs
			d += dstStride
		}
	}
}

func vOnly16x(dst []uint16, dstOff, dstStride int, ref []uint16, refOff, refStride, w, h int, kp *[4][8]uint32, mt *[8]int32, avg bool) {
	k0, k1, k2, k3 := ldPair32x(&kp[0]), ldPair32x(&kp[1]), ldPair32x(&kp[2]), ldPair32x(&kp[3])
	sgn, rnd, mv := ld16x(&cSgn), ldI32x(&cRnd16), ldI32x(mt)
	rs := refStride
	o := refOff - 3*rs
	r0, r1, r2 := ldsW8(ref[o:], sgn), ldsW8(ref[o+rs:], sgn), ldsW8(ref[o+2*rs:], sgn)
	r3, r4, r5 := ldsW8(ref[o+3*rs:], sgn), ldsW8(ref[o+4*rs:], sgn), ldsW8(ref[o+5*rs:], sgn)
	r6 := ldsW8(ref[o+6*rs:], sgn)
	o += 7 * rs
	d := dstOff
	for y := 0; y < h; y++ {
		r7 := ldsW8(ref[o:], sgn)
		storeW8or4(dst[d:], vsumW8(r0, r1, r2, r3, r4, r5, r6, r7, k0, k1, k2, k3, rnd, mv), w, avg)
		r0, r1, r2, r3, r4, r5, r6 = r1, r2, r3, r4, r5, r6, r7
		o += rs
		d += dstStride
	}
}

// twoD16: the intermediate rows are biased like source samples (with
// bilinear they may exceed 2^15 when the input does).
func twoD16(dst []uint16, dstOff, dstStride int, ref []uint16, refOff, refStride, w, h int, kpx, kpy *[4][8]uint32, mt *[8]int32, avg bool) {
	h0, h1, h2, h3 := ldPair32(&kpx[0]), ldPair32(&kpx[1]), ldPair32(&kpx[2]), ldPair32(&kpx[3])
	sgn, rnd, mv := ld16(&cSgn), ldI32(&cRnd16), ldI32(mt)
	rs := refStride
	hr := func(s []uint16) archsimd.Int16x16 {
		return finW16(dotW16(s, h0, h1, h2, h3, sgn), dotW16(s[1:], h0, h1, h2, h3, sgn), rnd, mv).Xor(sgn).AsInt16x16()
	}
	for x := 0; x < w; x += 16 {
		o := refOff - 3*rs - 3 + x
		r0, r1, r2 := hr(ref[o:]), hr(ref[o+rs:]), hr(ref[o+2*rs:])
		r3, r4, r5 := hr(ref[o+3*rs:]), hr(ref[o+4*rs:]), hr(ref[o+5*rs:])
		r6 := hr(ref[o+6*rs:])
		o += 7 * rs
		d := dstOff + x
		for y := 0; y < h; y++ {
			r7 := hr(ref[o:])
			storeW16(dst[d:], vsumW16(r0, r1, r2, r3, r4, r5, r6, r7,
				ldPair32(&kpy[0]), ldPair32(&kpy[1]), ldPair32(&kpy[2]), ldPair32(&kpy[3]), rnd, mv), avg)
			r0, r1, r2, r3, r4, r5, r6 = r1, r2, r3, r4, r5, r6, r7
			o += rs
			d += dstStride
		}
	}
}

func twoD16x(dst []uint16, dstOff, dstStride int, ref []uint16, refOff, refStride, w, h int, kpx, kpy *[4][8]uint32, mt *[8]int32, avg bool) {
	h0, h1, h2, h3 := ldPair32x(&kpx[0]), ldPair32x(&kpx[1]), ldPair32x(&kpx[2]), ldPair32x(&kpx[3])
	sgn, rnd, mv := ld16x(&cSgn), ldI32x(&cRnd16), ldI32x(mt)
	rs := refStride
	hx := func(s []uint16) archsimd.Int16x8 {
		return finW8(dotW8(s, h0, h1, h2, h3, sgn), dotW8(s[1:], h0, h1, h2, h3, sgn), rnd, mv).Xor(sgn).AsInt16x8()
	}
	o := refOff - 3*rs - 3
	r0, r1, r2 := hx(ref[o:]), hx(ref[o+rs:]), hx(ref[o+2*rs:])
	r3, r4, r5 := hx(ref[o+3*rs:]), hx(ref[o+4*rs:]), hx(ref[o+5*rs:])
	r6 := hx(ref[o+6*rs:])
	o += 7 * rs
	d := dstOff
	for y := 0; y < h; y++ {
		r7 := hx(ref[o:])
		storeW8or4(dst[d:], vsumW8(r0, r1, r2, r3, r4, r5, r6, r7,
			ldPair32x(&kpy[0]), ldPair32x(&kpy[1]), ldPair32x(&kpy[2]), ldPair32x(&kpy[3]), rnd, mv), w, avg)
		r0, r1, r2, r3, r4, r5, r6 = r1, r2, r3, r4, r5, r6, r7
		o += rs
		d += dstStride
	}
}
