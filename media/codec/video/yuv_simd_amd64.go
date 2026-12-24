//go:build goexperiment.simd && amd64

package video

import (
	"encoding/binary"
	"image"
	"simd/archsimd"
	"sync"
)

// AVX2 paths of the YUV -> RGBA conversion, built only with
// GOEXPERIMENT=simd on amd64 (the experimental SIMD variant; see
// docs/building.md). Every function here returns false when it does not
// handle a case, and the caller then runs the scalar code; the results are
// bit-identical to the scalar kernels for every input
// (yuv_simd_amd64_test.go compares both).
//
// Exactness. The scalar kernels compute in int and index the clamp table
// with ((y + t) >> fixBits) & (clampLen-1), i.e. bits 20..29 of the sum,
// and the chroma terms are stored as int32 (truncated). Bits 0..31 of
// sums and products are the same in 32-bit wrapping arithmetic, and the
// odd-column mean (t0 + t1) >> 1 only contributes its bits 0..29 (bits
// 1..30 of t0 + t1) to that index, so int32 lanes reproduce the scalar
// results exactly whatever the magnitudes. After the shift, the sums are
// in [-2048, 2047] and pack to int16 without saturation; the mask, the
// bias and the clamp to [0, 255] then replicate clampTab.

// useAVX2 selects the AVX2 paths (tests clear it to get the scalar
// reference).
var useAVX2 = archsimd.X86.AVX2()

// soa holds chroma terms (see cterm) as three int32 rows.
type soa struct{ r, g, b []int32 }

func (t *soa) grow(n int) {
	if cap(t.r) < n {
		t.r, t.g, t.b = make([]int32, n), make([]int32, n), make([]int32, n)
	}
	t.r, t.g, t.b = t.r[:n], t.g[:n], t.b[:n]
}

type simdBufs struct {
	t [2]soa
	// scaled path: interpolated Y, U, V rows (int32) for the kernel.
	y, u, v []int32
}

var simdPool = sync.Pool{New: func() any { return new(simdBufs) }}

func growI32s(b []int32, n int) []int32 {
	if cap(b) < n {
		return make([]int32, n)
	}
	return b[:n]
}

// rows1to1SIMD is rows1to1 for frames with chroma (YCbCr kernel, any
// subsampling); false for monochrome and the general kernel.
func rows1to1SIMD(s *yuvSrc, dst *image.RGBA, org image.Point, x0, x1, y0, y1 int) bool {
	if !useAVX2 || s.mono || s.c.gen {
		return false
	}
	b := simdPool.Get().(*simdBufs)
	defer simdPool.Put(b)
	n := x1 - x0
	c0 := x0 >> s.sx
	cn := ((x1 - 1) >> s.sx) + 2 - c0
	ta, tb := &b.t[0], &b.t[1]
	ta.grow(cn)
	tb.grow(cn)
	cB := s.c.shifted(0, 2) // chroma x4
	odd := x0&1 == 1
	ce := min(c0+cn, s.cw)
	m := ce - c0
	for y := y0; y < y1; y++ {
		off := dst.PixOffset(org.X+x0, org.Y+y)
		d := dst.Pix[off : off+4*n]
		r0, r1, w0, w1 := s.chromaRows(y)
		s.termsSIMD(ta, r0, r1, c0, m, w0, w1, &cB)
		s.rowSIMD(d, y, x0, x1, ta, odd, &cB)
		if s.sy == 1 && y&1 == 1 && y+1 < y1 {
			// Row 2j+2 blends the same chroma rows j, j+1 as row 2j+1
			// with weights 1, 3 (chromaRows(y+1) gives the same rows).
			s.termsSIMD(tb, r0, r1, c0, m, 1, 3, &cB)
			off2 := dst.PixOffset(org.X+x0, org.Y+y+1)
			s.rowSIMD(dst.Pix[off2:off2+4*n], y+1, x0, x1, tb, odd, &cB)
			y++
		}
	}
	return true
}

// termsSIMD fills t with the terms of chroma columns [c0, c0+m) blended
// from rows r0, r1, padded by replication to len(t.r).
func (s *yuvSrc) termsSIMD(t *soa, r0, r1, c0, m, w0, w1 int, c *coefs) {
	if s.hi {
		termsV16(t.r[:m], t.g[:m], t.b[:m], s.u16[r0*s.cs+c0:], s.u16[r1*s.cs+c0:], s.v16[r0*s.cs+c0:], s.v16[r1*s.cs+c0:], w0, w1, s.maxv, c)
	} else {
		termsV8(t.r[:m], t.g[:m], t.b[:m], s.u8[r0*s.cs+c0:], s.u8[r1*s.cs+c0:], s.v8[r0*s.cs+c0:], s.v8[r1*s.cs+c0:], w0, w1, c)
	}
	for i := m; i < len(t.r); i++ {
		t.r[i], t.g[i], t.b[i] = t.r[m-1], t.g[m-1], t.b[m-1]
	}
}

// rowSIMD converts luma row y, columns [x0, x1), with the terms t.
func (s *yuvSrc) rowSIMD(d []byte, y, x0, x1 int, t *soa, odd bool, c *coefs) {
	o := y * s.ys
	if s.sx == 0 {
		if s.hi {
			rowDirect16(d, s.y16[o+x0:o+x1], t, c)
		} else {
			rowDirect8(d, s.y8[o+x0:o+x1], t, c)
		}
		return
	}
	if s.hi {
		rowFused16(d, s.y16[o+x0:o+x1], t, odd, c)
	} else {
		rowFused8(d, s.y8[o+x0:o+x1], t, odd, c)
	}
}

// ld8x8 zero-extends 8 bytes to int32 lanes.
func ld8x8(b []byte) archsimd.Int32x8 {
	var z archsimd.Uint64x2
	return z.SetElem(0, binary.LittleEndian.Uint64(b[:8])).AsUint8x16().ExtendLo8ToUint32().AsInt32x8()
}

// ld16x8 loads 8 samples clamped to maxv as int32 lanes.
func ld16x8(s []uint16, maxv archsimd.Uint16x8) archsimd.Int32x8 {
	return archsimd.LoadUint16x8(s[:8]).Min(maxv).ExtendToUint32().AsInt32x8()
}

// termsV8 is termsV for 8-bit chroma, stored as three int32 rows.
func termsV8(tr, tg, tb []int32, ua, ub, va, vb []byte, w0, w1 int, c *coefs) {
	n := len(tr)
	tg, tb = tg[:n], tb[:n]
	ua, ub, va, vb = ua[:n], ub[:n], va[:n], vb[:n]
	W0, W1 := archsimd.BroadcastInt32x8(int32(w0)), archsimd.BroadcastInt32x8(int32(w1))
	crv, cgu := archsimd.BroadcastInt32x8(int32(c.crv)), archsimd.BroadcastInt32x8(int32(c.cgu))
	cgv, cbu := archsimd.BroadcastInt32x8(int32(c.cgv)), archsimd.BroadcastInt32x8(int32(c.cbu))
	kr, kg, kb := archsimd.BroadcastInt32x8(int32(c.kr)), archsimd.BroadcastInt32x8(int32(c.kg)), archsimd.BroadcastInt32x8(int32(c.kb))
	i := 0
	for ; i+8 <= n; i += 8 {
		u := ld8x8(ua[i:]).Mul(W0).Add(ld8x8(ub[i:]).Mul(W1))
		v := ld8x8(va[i:]).Mul(W0).Add(ld8x8(vb[i:]).Mul(W1))
		crv.Mul(v).Add(kr).Store(tr[i : i+8])
		kg.Sub(cgu.Mul(u)).Sub(cgv.Mul(v)).Store(tg[i : i+8])
		cbu.Mul(u).Add(kb).Store(tb[i : i+8])
	}
	for ; i < n; i++ {
		u := w0*int(ua[i]) + w1*int(ub[i])
		v := w0*int(va[i]) + w1*int(vb[i])
		tr[i], tg[i], tb[i] = int32(c.crv*v+c.kr), int32(c.kg-c.cgu*u-c.cgv*v), int32(c.cbu*u+c.kb)
	}
}

// termsV16 is termsV8 for 16-bit chroma (samples clamped to maxv).
func termsV16(tr, tg, tb []int32, ua, ub, va, vb []uint16, w0, w1, maxv int, c *coefs) {
	n := len(tr)
	tg, tb = tg[:n], tb[:n]
	ua, ub, va, vb = ua[:n], ub[:n], va[:n], vb[:n]
	mx := archsimd.BroadcastUint16x8(uint16(maxv))
	W0, W1 := archsimd.BroadcastInt32x8(int32(w0)), archsimd.BroadcastInt32x8(int32(w1))
	crv, cgu := archsimd.BroadcastInt32x8(int32(c.crv)), archsimd.BroadcastInt32x8(int32(c.cgu))
	cgv, cbu := archsimd.BroadcastInt32x8(int32(c.cgv)), archsimd.BroadcastInt32x8(int32(c.cbu))
	kr, kg, kb := archsimd.BroadcastInt32x8(int32(c.kr)), archsimd.BroadcastInt32x8(int32(c.kg)), archsimd.BroadcastInt32x8(int32(c.kb))
	i := 0
	for ; i+8 <= n; i += 8 {
		u := ld16x8(ua[i:], mx).Mul(W0).Add(ld16x8(ub[i:], mx).Mul(W1))
		v := ld16x8(va[i:], mx).Mul(W0).Add(ld16x8(vb[i:], mx).Mul(W1))
		crv.Mul(v).Add(kr).Store(tr[i : i+8])
		kg.Sub(cgu.Mul(u)).Sub(cgv.Mul(v)).Store(tg[i : i+8])
		cbu.Mul(u).Add(kb).Store(tb[i : i+8])
	}
	for ; i < n; i++ {
		u := w0*min(int(ua[i]), maxv) + w1*min(int(ub[i]), maxv)
		v := w0*min(int(va[i]), maxv) + w1*min(int(vb[i]), maxv)
		tr[i], tg[i], tb[i] = int32(c.crv*v+c.kr), int32(c.kg-c.cgu*u-c.cgv*v), int32(c.cbu*u+c.kb)
	}
}

// Luma lanes for 16 pixels: A holds pixels 0-3 and 8-11, B pixels 4-7
// and 12-15 (the order of vpunpck{l,h}wd on the zero-extended row), which
// is also the order the fused chroma terms come out in and the order
// vpackssdw(A, B) turns back into pixels 0..15.

func lumaAB8(ys []byte, cy archsimd.Int32x8) (a, b archsimd.Int32x8) {
	var z archsimd.Uint16x16
	y := archsimd.LoadUint8x16(ys[:16]).ExtendToUint16()
	return y.InterleaveLoGrouped(z).AsInt32x8().Mul(cy), y.InterleaveHiGrouped(z).AsInt32x8().Mul(cy)
}

func lumaAB16(ys []uint16, cy archsimd.Int32x8, maxY archsimd.Uint16x16) (a, b archsimd.Int32x8) {
	var z archsimd.Uint16x16
	y := archsimd.LoadUint16x16(ys[:16]).Min(maxY)
	return y.InterleaveLoGrouped(z).AsInt32x8().Mul(cy), y.InterleaveHiGrouped(z).AsInt32x8().Mul(cy)
}

// fusedCh returns (yA/yB + term) >> fixBits for 16 pixels of a 2:1
// subsampled row (even pixels t[k], odd ones the mean of t[k], t[k+1];
// needs t[0:9]), packed to int16 in pixel order.
func fusedCh(yA, yB archsimd.Int32x8, t []int32) archsimd.Int16x16 {
	t = t[:9]
	t0 := archsimd.LoadInt32x8(t[0:8])
	av := t0.Add(archsimd.LoadInt32x8(t[1:9])).ShiftAllRight(1)
	sA := yA.Add(t0.InterleaveLoGrouped(av)).ShiftAllRight(fixBits)
	sB := yB.Add(t0.InterleaveHiGrouped(av)).ShiftAllRight(fixBits)
	return sA.SaturateToInt16ConcatGrouped(sB)
}

// directCh is fusedCh for chroma at luma resolution (needs t[0:16]).
func directCh(yA, yB archsimd.Int32x8, t []int32) archsimd.Int16x16 {
	t = t[:16]
	t0 := archsimd.LoadInt32x8(t[0:8])
	t1 := archsimd.LoadInt32x8(t[8:16])
	sA := yA.Add(t0.ConcatPermute128Scalars(0, 2, t1)).ShiftAllRight(fixBits)
	sB := yB.Add(t0.ConcatPermute128Scalars(1, 3, t1)).ShiftAllRight(fixBits)
	return sA.SaturateToInt16ConcatGrouped(sB)
}

// clampPack maps shifted sums through the clampTab equivalent and stores
// 16 RGBA pixels (alpha 255) into d[0:64].
func clampPack(r, g, b archsimd.Int16x16, d []byte) {
	d = d[:64]
	m := archsimd.BroadcastInt16x16(clampLen - 1)
	bias := archsimd.BroadcastInt16x16(clampBias)
	top := archsimd.BroadcastInt16x16(255)
	var z archsimd.Int16x16
	r = r.And(m).Sub(bias).Max(z).Min(top)
	g = g.And(m).Sub(bias).Max(z).Min(top)
	b = b.And(m).Sub(bias).Max(z).Min(top)
	rg := r.Or(g.ShiftAllLeft(8)).AsUint16x16()
	ba := b.Or(archsimd.BroadcastInt16x16(-256)).AsUint16x16()
	lo := rg.InterleaveLoGrouped(ba) // pixels 0-3, 8-11
	hi := rg.InterleaveHiGrouped(ba) // pixels 4-7, 12-15
	lo.ConcatPermute128Scalars(0, 2, hi).AsUint8x32().Store(d[0:32])
	lo.ConcatPermute128Scalars(1, 3, hi).AsUint8x32().Store(d[32:64])
}

// rowFused8 is rowFusedT for 8-bit luma with terms in three rows.
func rowFused8(d []byte, ys []byte, t *soa, odd bool, c *coefs) {
	tr, tg, tb := t.r, t.g[:len(t.r)], t.b[:len(t.r)]
	cy, a := c.cy, c.alpha
	j := 0
	if odd && len(ys) > 0 && len(tr) > 1 {
		yv := cy * int(ys[0])
		binary.LittleEndian.PutUint32(d[0:4], pack(yv, (int(tr[0])+int(tr[1]))>>1, (int(tg[0])+int(tg[1]))>>1, (int(tb[0])+int(tb[1]))>>1, a))
		ys, d, j = ys[1:], d[4:], 1
	}
	cyv := archsimd.BroadcastInt32x8(int32(cy))
	for len(ys) >= 16 && len(tr)-j >= 9 && len(d) >= 64 {
		yA, yB := lumaAB8(ys, cyv)
		clampPack(fusedCh(yA, yB, tr[j:]), fusedCh(yA, yB, tg[j:]), fusedCh(yA, yB, tb[j:]), d)
		ys, d, j = ys[16:], d[64:], j+8
	}
	for len(ys) >= 2 && len(tr)-j >= 2 && len(d) >= 8 {
		r0, g0, b0 := int(tr[j]), int(tg[j]), int(tb[j])
		p0 := pack(cy*int(ys[0]), r0, g0, b0, a)
		p1 := pack(cy*int(ys[1]), (r0+int(tr[j+1]))>>1, (g0+int(tg[j+1]))>>1, (b0+int(tb[j+1]))>>1, a)
		binary.LittleEndian.PutUint64(d, uint64(p0)|uint64(p1)<<32)
		ys, d, j = ys[2:], d[8:], j+1
	}
	if len(ys) == 1 && len(tr)-j >= 1 && len(d) >= 4 {
		binary.LittleEndian.PutUint32(d, pack(cy*int(ys[0]), int(tr[j]), int(tg[j]), int(tb[j]), a))
	}
}

// rowFused16 is rowFused8 for 16-bit luma (clamped to maxY).
func rowFused16(d []byte, ys []uint16, t *soa, odd bool, c *coefs) {
	tr, tg, tb := t.r, t.g[:len(t.r)], t.b[:len(t.r)]
	cy, maxY, a := c.cy, c.maxY, c.alpha
	j := 0
	if odd && len(ys) > 0 && len(tr) > 1 {
		yv := cy * min(int(ys[0]), maxY)
		binary.LittleEndian.PutUint32(d[0:4], pack(yv, (int(tr[0])+int(tr[1]))>>1, (int(tg[0])+int(tg[1]))>>1, (int(tb[0])+int(tb[1]))>>1, a))
		ys, d, j = ys[1:], d[4:], 1
	}
	cyv := archsimd.BroadcastInt32x8(int32(cy))
	mx := archsimd.BroadcastUint16x16(uint16(maxY))
	for len(ys) >= 16 && len(tr)-j >= 9 && len(d) >= 64 {
		yA, yB := lumaAB16(ys, cyv, mx)
		clampPack(fusedCh(yA, yB, tr[j:]), fusedCh(yA, yB, tg[j:]), fusedCh(yA, yB, tb[j:]), d)
		ys, d, j = ys[16:], d[64:], j+8
	}
	for len(ys) >= 2 && len(tr)-j >= 2 && len(d) >= 8 {
		r0, g0, b0 := int(tr[j]), int(tg[j]), int(tb[j])
		p0 := pack(cy*min(int(ys[0]), maxY), r0, g0, b0, a)
		p1 := pack(cy*min(int(ys[1]), maxY), (r0+int(tr[j+1]))>>1, (g0+int(tg[j+1]))>>1, (b0+int(tb[j+1]))>>1, a)
		binary.LittleEndian.PutUint64(d, uint64(p0)|uint64(p1)<<32)
		ys, d, j = ys[2:], d[8:], j+1
	}
	if len(ys) == 1 && len(tr)-j >= 1 && len(d) >= 4 {
		binary.LittleEndian.PutUint32(d, pack(cy*min(int(ys[0]), maxY), int(tr[j]), int(tg[j]), int(tb[j]), a))
	}
}

// rowDirect8 converts a row whose chroma terms are per pixel (rowFull).
func rowDirect8(d []byte, ys []byte, t *soa, c *coefs) {
	n := len(ys)
	tr, tg, tb := t.r[:n], t.g[:n], t.b[:n]
	d = d[:4*n]
	cy, a := c.cy, c.alpha
	cyv := archsimd.BroadcastInt32x8(int32(cy))
	i := 0
	for ; i+16 <= n; i += 16 {
		yA, yB := lumaAB8(ys[i:], cyv)
		clampPack(directCh(yA, yB, tr[i:]), directCh(yA, yB, tg[i:]), directCh(yA, yB, tb[i:]), d[4*i:])
	}
	for ; i < n; i++ {
		binary.LittleEndian.PutUint32(d[4*i:4*i+4], pack(cy*int(ys[i]), int(tr[i]), int(tg[i]), int(tb[i]), a))
	}
}

// rowDirect16 is rowDirect8 for 16-bit luma.
func rowDirect16(d []byte, ys []uint16, t *soa, c *coefs) {
	n := len(ys)
	tr, tg, tb := t.r[:n], t.g[:n], t.b[:n]
	d = d[:4*n]
	cy, maxY, a := c.cy, c.maxY, c.alpha
	cyv := archsimd.BroadcastInt32x8(int32(cy))
	mx := archsimd.BroadcastUint16x16(uint16(maxY))
	i := 0
	for ; i+16 <= n; i += 16 {
		yA, yB := lumaAB16(ys[i:], cyv, mx)
		clampPack(directCh(yA, yB, tr[i:]), directCh(yA, yB, tg[i:]), directCh(yA, yB, tb[i:]), d[4*i:])
	}
	for ; i < n; i++ {
		binary.LittleEndian.PutUint32(d[4*i:4*i+4], pack(cy*min(int(ys[i]), maxY), int(tr[i]), int(tg[i]), int(tb[i]), a))
	}
}

// ---- scaled path (yuv_scale.go) ----

// clampPackN is clampPack for sums packed from natural-order lanes
// (vpackssdw(px 0-7, px 8-15) gives pixels 0-3, 8-11 | 4-7, 12-15, which
// the word interleave turns back into pixel order).
func clampPackN(r, g, b archsimd.Int16x16, d []byte) {
	d = d[:64]
	m := archsimd.BroadcastInt16x16(clampLen - 1)
	bias := archsimd.BroadcastInt16x16(clampBias)
	top := archsimd.BroadcastInt16x16(255)
	var z archsimd.Int16x16
	r = r.And(m).Sub(bias).Max(z).Min(top)
	g = g.And(m).Sub(bias).Max(z).Min(top)
	b = b.And(m).Sub(bias).Max(z).Min(top)
	rg := r.Or(g.ShiftAllLeft(8)).AsUint16x16()
	ba := b.Or(archsimd.BroadcastInt16x16(-256)).AsUint16x16()
	rg.InterleaveLoGrouped(ba).AsUint8x32().Store(d[0:32])
	rg.InterleaveHiGrouped(ba).AsUint8x32().Store(d[32:64])
}

// hconvBilinearSIMD is hconvBilinear: the per-pixel interpolation stays
// scalar (it gathers), the conversion and packing run 16 pixels at a time.
// Fewer than 16 pixels: false (the scalar loop does them).
func hconvBilinearSIMD(d []byte, vY, vUV []uint16, ents []hent, c *coefs) bool {
	n := len(ents)
	if !useAVX2 || n < 16 {
		return false
	}
	d = d[:4*n]
	const half = 1 << (wBits - 1)
	cy, crv, cgu := archsimd.BroadcastInt32x8(int32(c.cy)), archsimd.BroadcastInt32x8(int32(c.crv)), archsimd.BroadcastInt32x8(int32(c.cgu))
	cgv, cbu := archsimd.BroadcastInt32x8(int32(c.cgv)), archsimd.BroadcastInt32x8(int32(c.cbu))
	kr, kg, kb := archsimd.BroadcastInt32x8(int32(c.kr)), archsimd.BroadcastInt32x8(int32(c.kg)), archsimd.BroadcastInt32x8(int32(c.kb))
	var ya, ua, va [16]int32
	o := 0
	for ; o+16 <= n; o += 16 {
		es := ents[o : o+16]
		for k := range es {
			e := es[k]
			li, ci := int(e.li), 2*int(e.ci)
			y1, y0 := int(vY[li+1]), int(vY[li])
			v1, u1, v0, u0 := int(vUV[ci+3]), int(vUV[ci+2]), int(vUV[ci+1]), int(vUV[ci])
			ya[k] = int32((y0<<wBits + int(e.lw)*(y1-y0) + half) >> wBits)
			ua[k] = int32((u0<<wBits + int(e.cw)*(u1-u0) + half) >> wBits)
			va[k] = int32((v0<<wBits + int(e.cw)*(v1-v0) + half) >> wBits)
		}
		y0, y1 := archsimd.LoadInt32x8(ya[0:8]).Mul(cy), archsimd.LoadInt32x8(ya[8:16]).Mul(cy)
		u0, u1 := archsimd.LoadInt32x8(ua[0:8]), archsimd.LoadInt32x8(ua[8:16])
		v0, v1 := archsimd.LoadInt32x8(va[0:8]), archsimd.LoadInt32x8(va[8:16])
		r := y0.Add(crv.Mul(v0).Add(kr)).ShiftAllRight(fixBits).SaturateToInt16ConcatGrouped(
			y1.Add(crv.Mul(v1).Add(kr)).ShiftAllRight(fixBits))
		g := y0.Add(kg.Sub(cgu.Mul(u0)).Sub(cgv.Mul(v0))).ShiftAllRight(fixBits).SaturateToInt16ConcatGrouped(
			y1.Add(kg.Sub(cgu.Mul(u1)).Sub(cgv.Mul(v1))).ShiftAllRight(fixBits))
		b := y0.Add(cbu.Mul(u0).Add(kb)).ShiftAllRight(fixBits).SaturateToInt16ConcatGrouped(
			y1.Add(cbu.Mul(u1).Add(kb)).ShiftAllRight(fixBits))
		clampPackN(r, g, b, d[4*o:])
	}
	if o < n {
		hconvBilinear(d[4*o:], vY, vUV, ents[o:], c)
	}
	return true
}

// vpassSIMD dispatches the two-tap vpass to the 8- or 16-bit kernel.
func vpassSIMD[T uint8 | uint16](dst []uint16, p []T, stride, x0, start int, w []int16, maxv int) bool {
	switch p := any(p).(type) {
	case []uint8:
		return vpassSIMD8(dst, p, stride, x0, start, w)
	case []uint16:
		return vpassSIMD16(dst, p, stride, x0, start, w, maxv)
	}
	return false
}

// vpassUVSIMD dispatches the two-tap vpassUV.
func vpassUVSIMD[T uint8 | uint16](dst []uint16, pu, pv []T, stride, x0, start int, w []int16, maxv int) bool {
	switch pu := any(pu).(type) {
	case []uint8:
		return vpassUVSIMD8(dst, pu, any(pv).([]uint8), stride, x0, start, w)
	case []uint16:
		return vpassUVSIMD16(dst, pu, any(pv).([]uint16), stride, x0, start, w, maxv)
	}
	return false
}

// vpass2 computes (w0*a + w1*b + 128) >> 8 for 16 samples given as
// A/B-ordered int32 lanes and packs them to uint16 in pixel order.
func vpass2(a0, b0, a1, b1, w0, w1, rnd archsimd.Int32x8) archsimd.Uint16x16 {
	sa := a0.Mul(w0).Add(a1.Mul(w1)).Add(rnd).ShiftAllRight(wBits - baseFrac)
	sb := b0.Mul(w0).Add(b1.Mul(w1)).Add(rnd).ShiftAllRight(wBits - baseFrac)
	return sa.SaturateToUint16ConcatGrouped(sb)
}

func ab8(p []byte) (a, b archsimd.Int32x8) {
	var z archsimd.Uint16x16
	y := archsimd.LoadUint8x16(p[:16]).ExtendToUint16()
	return y.InterleaveLoGrouped(z).AsInt32x8(), y.InterleaveHiGrouped(z).AsInt32x8()
}

func ab16(p []uint16, mx archsimd.Uint16x16) (a, b archsimd.Int32x8) {
	var z archsimd.Uint16x16
	y := archsimd.LoadUint16x16(p[:16]).Min(mx)
	return y.InterleaveLoGrouped(z).AsInt32x8(), y.InterleaveHiGrouped(z).AsInt32x8()
}

// vpassSIMD is vpass for two taps with w[1] != 0 (8-bit planes); false
// otherwise.
func vpassSIMD8(dst []uint16, p []byte, stride, x0, start int, w []int16) bool {
	if !useAVX2 || len(w) != 2 || w[1] == 0 || len(dst) < 16 {
		return false
	}
	n := len(dst)
	r0 := p[start*stride+x0:][:n]
	r1 := p[(start+1)*stride+x0:][:n]
	W0, W1 := archsimd.BroadcastInt32x8(int32(w[0])), archsimd.BroadcastInt32x8(int32(w[1]))
	rnd := archsimd.BroadcastInt32x8(1 << (wBits - baseFrac - 1))
	i := 0
	for ; i+16 <= n; i += 16 {
		a0, b0 := ab8(r0[i:])
		a1, b1 := ab8(r1[i:])
		vpass2(a0, b0, a1, b1, W0, W1, rnd).Store(dst[i : i+16])
	}
	w0, w1 := int(w[0]), int(w[1])
	for ; i < n; i++ {
		dst[i] = uint16((w0*int(r0[i]) + w1*int(r1[i]) + 1<<(wBits-baseFrac-1)) >> (wBits - baseFrac))
	}
	return true
}

// vpassSIMD16 is vpassSIMD8 for 16-bit planes (samples clamped to maxv).
func vpassSIMD16(dst []uint16, p []uint16, stride, x0, start int, w []int16, maxv int) bool {
	if !useAVX2 || len(w) != 2 || w[1] == 0 || len(dst) < 16 {
		return false
	}
	n := len(dst)
	r0 := p[start*stride+x0:][:n]
	r1 := p[(start+1)*stride+x0:][:n]
	W0, W1 := archsimd.BroadcastInt32x8(int32(w[0])), archsimd.BroadcastInt32x8(int32(w[1]))
	rnd := archsimd.BroadcastInt32x8(1 << (wBits - baseFrac - 1))
	mx := archsimd.BroadcastUint16x16(uint16(maxv))
	i := 0
	for ; i+16 <= n; i += 16 {
		a0, b0 := ab16(r0[i:], mx)
		a1, b1 := ab16(r1[i:], mx)
		vpass2(a0, b0, a1, b1, W0, W1, rnd).Store(dst[i : i+16])
	}
	w0, w1 := int(w[0]), int(w[1])
	for ; i < n; i++ {
		dst[i] = uint16((w0*min(int(r0[i]), maxv) + w1*min(int(r1[i]), maxv) + 1<<(wBits-baseFrac-1)) >> (wBits - baseFrac))
	}
	return true
}

// vpassUVSIMD8 is the two-tap case of vpassUV (8-bit planes).
func vpassUVSIMD8(dst []uint16, pu, pv []byte, stride, x0, start int, w []int16) bool {
	n := len(dst) / 2
	if !useAVX2 || len(w) != 2 || w[1] == 0 || n < 16 {
		return false
	}
	u0 := pu[start*stride+x0:][:n]
	u1 := pu[(start+1)*stride+x0:][:n]
	v0 := pv[start*stride+x0:][:n]
	v1 := pv[(start+1)*stride+x0:][:n]
	W0, W1 := archsimd.BroadcastInt32x8(int32(w[0])), archsimd.BroadcastInt32x8(int32(w[1]))
	rnd := archsimd.BroadcastInt32x8(1 << (wBits - baseFrac - 1))
	i := 0
	for ; i+16 <= n; i += 16 {
		a0, b0 := ab8(u0[i:])
		a1, b1 := ab8(u1[i:])
		u := vpass2(a0, b0, a1, b1, W0, W1, rnd)
		a0, b0 = ab8(v0[i:])
		a1, b1 = ab8(v1[i:])
		v := vpass2(a0, b0, a1, b1, W0, W1, rnd)
		storeUV(dst[2*i:], u, v)
	}
	w0, w1 := int(w[0]), int(w[1])
	const rn = 1 << (wBits - baseFrac - 1)
	for ; i < n; i++ {
		dd := dst[2*i : 2*i+2]
		dd[0] = uint16((w0*int(u0[i]) + w1*int(u1[i]) + rn) >> (wBits - baseFrac))
		dd[1] = uint16((w0*int(v0[i]) + w1*int(v1[i]) + rn) >> (wBits - baseFrac))
	}
	return true
}

// vpassUVSIMD16 is vpassUVSIMD8 for 16-bit planes.
func vpassUVSIMD16(dst []uint16, pu, pv []uint16, stride, x0, start int, w []int16, maxv int) bool {
	n := len(dst) / 2
	if !useAVX2 || len(w) != 2 || w[1] == 0 || n < 16 {
		return false
	}
	u0 := pu[start*stride+x0:][:n]
	u1 := pu[(start+1)*stride+x0:][:n]
	v0 := pv[start*stride+x0:][:n]
	v1 := pv[(start+1)*stride+x0:][:n]
	W0, W1 := archsimd.BroadcastInt32x8(int32(w[0])), archsimd.BroadcastInt32x8(int32(w[1]))
	rnd := archsimd.BroadcastInt32x8(1 << (wBits - baseFrac - 1))
	mx := archsimd.BroadcastUint16x16(uint16(maxv))
	i := 0
	for ; i+16 <= n; i += 16 {
		a0, b0 := ab16(u0[i:], mx)
		a1, b1 := ab16(u1[i:], mx)
		u := vpass2(a0, b0, a1, b1, W0, W1, rnd)
		a0, b0 = ab16(v0[i:], mx)
		a1, b1 = ab16(v1[i:], mx)
		v := vpass2(a0, b0, a1, b1, W0, W1, rnd)
		storeUV(dst[2*i:], u, v)
	}
	w0, w1 := int(w[0]), int(w[1])
	const rn = 1 << (wBits - baseFrac - 1)
	for ; i < n; i++ {
		dd := dst[2*i : 2*i+2]
		dd[0] = uint16((w0*min(int(u0[i]), maxv) + w1*min(int(u1[i]), maxv) + rn) >> (wBits - baseFrac))
		dd[1] = uint16((w0*min(int(v0[i]), maxv) + w1*min(int(v1[i]), maxv) + rn) >> (wBits - baseFrac))
	}
	return true
}

// storeUV interleaves 16 U and 16 V values into d[0:32].
func storeUV(d []uint16, u, v archsimd.Uint16x16) {
	d = d[:32]
	lo := u.InterleaveLoGrouped(v) // pairs 0-3 | 8-11
	hi := u.InterleaveHiGrouped(v) // pairs 4-7 | 12-15
	lo.ConcatPermute128Scalars(0, 2, hi).Store(d[0:16])
	lo.ConcatPermute128Scalars(1, 3, hi).Store(d[16:32])
}

// vpassMultiSIMD is the multi-tap (box) case of vpass: 32-bit sums of
// all taps (weights are 12-bit, so a sum fits int32 exactly as in the
// scalar accumulator), rounded to 4 fractional bits.
func vpassMultiSIMD[T uint8 | uint16](dst []uint16, p []T, stride, x0, start int, w []int16, maxv int) bool {
	if !useAVX2 || len(w) < 3 || len(dst) < 16 {
		return false
	}
	switch p := any(p).(type) {
	case []uint8:
		vpassMulti8(dst, p, stride, x0, start, w)
		return true
	case []uint16:
		vpassMulti16(dst, p, stride, x0, start, w, maxv)
		return true
	}
	return false
}

func vpassMulti8(dst []uint16, p []byte, stride, x0, start int, w []int16) {
	n := len(dst)
	rnd := archsimd.BroadcastInt32x8(1 << (wBits - baseFrac - 1))
	i := 0
	for ; i+16 <= n; i += 16 {
		sa, sb := rnd, rnd
		for t, wt := range w {
			r := p[(start+t)*stride+x0+i:][:16]
			a, b := ab8(r)
			W := archsimd.BroadcastInt32x8(int32(wt))
			sa, sb = sa.Add(a.Mul(W)), sb.Add(b.Mul(W))
		}
		sa.ShiftAllRight(wBits - baseFrac).SaturateToUint16ConcatGrouped(sb.ShiftAllRight(wBits - baseFrac)).Store(dst[i : i+16])
	}
	for ; i < n; i++ {
		acc := int32(0)
		for t, wt := range w {
			acc += int32(wt) * int32(p[(start+t)*stride+x0+i])
		}
		dst[i] = uint16((acc + 1<<(wBits-baseFrac-1)) >> (wBits - baseFrac))
	}
}

func vpassMulti16(dst []uint16, p []uint16, stride, x0, start int, w []int16, maxv int) {
	n := len(dst)
	rnd := archsimd.BroadcastInt32x8(1 << (wBits - baseFrac - 1))
	mx := archsimd.BroadcastUint16x16(uint16(maxv))
	i := 0
	for ; i+16 <= n; i += 16 {
		sa, sb := rnd, rnd
		for t, wt := range w {
			r := p[(start+t)*stride+x0+i:][:16]
			a, b := ab16(r, mx)
			W := archsimd.BroadcastInt32x8(int32(wt))
			sa, sb = sa.Add(a.Mul(W)), sb.Add(b.Mul(W))
		}
		sa.ShiftAllRight(wBits - baseFrac).SaturateToUint16ConcatGrouped(sb.ShiftAllRight(wBits - baseFrac)).Store(dst[i : i+16])
	}
	for ; i < n; i++ {
		acc := int32(0)
		for t, wt := range w {
			acc += int32(wt) * int32(min(int(p[(start+t)*stride+x0+i]), maxv))
		}
		dst[i] = uint16((acc + 1<<(wBits-baseFrac-1)) >> (wBits - baseFrac))
	}
}

// rowMonoSIMD is rowMono (grey) for 8- or 16-bit luma.
func rowMonoSIMD[T uint8 | uint16](d []byte, ys []T, c *coefs) bool {
	if !useAVX2 || len(ys) < 16 {
		return false
	}
	n := len(ys)
	d = d[:4*n]
	cy, k := archsimd.BroadcastInt32x8(int32(c.monoCy)), archsimd.BroadcastInt32x8(int32(c.monoK))
	i := 0
	switch ys := any(ys).(type) {
	case []uint8:
		for ; i+16 <= n; i += 16 {
			a, b := ab8(ys[i:])
			v := a.Mul(cy).Add(k).ShiftAllRight(fixBits).SaturateToInt16ConcatGrouped(b.Mul(cy).Add(k).ShiftAllRight(fixBits))
			clampPack(v, v, v, d[4*i:])
		}
	case []uint16:
		mx := archsimd.BroadcastUint16x16(uint16(min(c.maxY, 0xffff)))
		for ; i+16 <= n; i += 16 {
			a, b := ab16(ys[i:], mx)
			v := a.Mul(cy).Add(k).ShiftAllRight(fixBits).SaturateToInt16ConcatGrouped(b.Mul(cy).Add(k).ShiftAllRight(fixBits))
			clampPack(v, v, v, d[4*i:])
		}
	default:
		return false
	}
	mc, mk, maxY, al := c.monoCy, c.monoK, c.maxY, c.alpha
	for ; i < n; i++ {
		v := int(clampTab[((mc*ld(ys[i], maxY)+mk)>>fixBits)&(clampLen-1)])
		binary.LittleEndian.PutUint32(d[4*i:4*i+4], uint32(v)*0x010101|al)
	}
	return true
}
