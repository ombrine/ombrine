// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.
// AVX2 port co-authored by Claude Opus 5.5 (Anthropic) for Ombrine.

//go:build goexperiment.simd && amd64

package lf

import (
	"encoding/binary"
	"simd/archsimd"
)

// AVX2 loop filter for the experimental GOEXPERIMENT=simd build. Eight
// positions along an edge are filtered at once, one int16 lane each: the
// samples p7..q7 (or p3..q3) across the edge are gathered into eight or
// sixteen vectors (directly for horizontal edges, through an 8x8 transpose
// for vertical ones), the libvpx mask / flat / flat2 decisions become lane
// masks, every candidate output (filter4, the 7-tap and 15-tap smoothing)
// is computed for all lanes and the right one is selected per lane. The
// arithmetic is the scalar kernels' (filter_gen.go) on the same integers:
// every intermediate fits in int16 (8..12-bit samples), except the 15-tap
// running sum, which is non-negative and below 2^16 and is therefore
// computed modulo 2^16 and shifted logically. Output is bit-identical to
// the scalar path; edges it does not handle (fewer than 8 positions,
// unusual addressing, named sample types, 16-bit samples above the bit
// depth's maximum) go to the scalar kernels.
//
// Writes: only the rows (columns for vertical edges) the scalar kernel may
// modify for the width are stored (p1..q1 for filter4, p2..q2 for the
// 8-wide filter, p6..q6 for the 16-wide one when some position takes the
// 15-tap path); positions the scalar code leaves alone in those rows are
// rewritten with their unchanged values.

// useAVX2 selects the AVX2 kernels; tests clear it to get the scalar
// reference.
var useAVX2 = archsimd.X86.AVX2()

type vec = archsimd.Int16x8

// filterSIMD filters the edge with AVX2 and reports whether it did;
// called by filter after argument validation.
func filterSIMD[P Pixel](s []P, off, across, along, n int, blimit, limit, thresh uint8, bd, w int) bool {
	if !useAVX2 || n < 8 {
		return false
	}
	vertical := across == 1
	if vertical {
		if along < 16 {
			return false
		}
	} else if along != 1 || across < 16 {
		return false
	}
	sh := uint(bd - 8)
	k := lfConsts{
		lim:  int16(int(limit) << sh),
		blim: int16(int(blimit) << sh),
		thr:  int16(int(thresh) << sh),
		one:  int16(1 << sh),
		bias: int16(128 << sh),
		maxv: uint16(1<<bd - 1),
	}
	g := n &^ 7
	switch s := any(s).(type) {
	case []uint8:
		for i := 0; i < g; i += 8 {
			if vertical {
				lfV8(s, off+i*along, along, w, &k)
			} else {
				lfH8(s, off+i, across, w, &k)
			}
		}
		if g < n {
			scalar8(s, off+g*along, across, along, n-g, blimit, limit, thresh, w, vertical)
		}
	case []uint16:
		for i := 0; i < g; i += 8 {
			o := off + i*along
			var ok bool
			if vertical {
				ok = lfV16(s, o, along, w, &k)
			} else {
				ok = lfH16(s, o, across, w, &k)
			}
			if !ok {
				scalarN(s, o, across, along, 8, blimit, limit, thresh, bd, w, vertical)
			}
		}
		if g < n {
			scalarN(s, off+g*along, across, along, n-g, blimit, limit, thresh, bd, w, vertical)
		}
	default:
		return false
	}
	return true
}

func scalar8(s []uint8, off, across, along, n int, blimit, limit, thresh uint8, w int, vertical bool) {
	switch {
	case w == 4 && vertical:
		filter4V8(s, off, across, along, n, blimit, limit, thresh)
	case w == 4:
		filter4H8(s, off, across, along, n, blimit, limit, thresh)
	case w == 8 && vertical:
		filter8V8(s, off, across, along, n, blimit, limit, thresh)
	case w == 8:
		filter8H8(s, off, across, along, n, blimit, limit, thresh)
	case vertical:
		filter16V8(s, off, across, along, n, blimit, limit, thresh)
	default:
		filter16H8(s, off, across, along, n, blimit, limit, thresh)
	}
}

func scalarN(s []uint16, off, across, along, n int, blimit, limit, thresh uint8, bd, w int, vertical bool) {
	switch {
	case w == 4 && vertical:
		filter4VN(s, off, across, along, n, blimit, limit, thresh, bd)
	case w == 4:
		filter4HN(s, off, across, along, n, blimit, limit, thresh, bd)
	case w == 8 && vertical:
		filter8VN(s, off, across, along, n, blimit, limit, thresh, bd)
	case w == 8:
		filter8HN(s, off, across, along, n, blimit, limit, thresh, bd)
	case vertical:
		filter16VN(s, off, across, along, n, blimit, limit, thresh, bd)
	default:
		filter16HN(s, off, across, along, n, blimit, limit, thresh, bd)
	}
}

// lfConsts holds the thresholds scaled to the bit depth.
type lfConsts struct {
	lim, blim, thr, one, bias int16
	maxv                      uint16
}

// Rows changed by lfCore: indexes into the 16-vector layout v[0] = p7 ..
// v[7] = p0, v[8] = q0 .. v[15] = q7. lo == hi means nothing changed.
type span struct{ lo, hi int }

func sel(m, a, b vec) vec { return a.And(m).Or(b.AndNot(m)) }

func absd(a, b vec) vec { return a.Sub(b).Abs() }

// lfCore filters the eight lanes held in v (layout above; for w 4 and 8
// only v[4..11] = p3..q3 are read) in place and returns the rows it may
// have changed.
func lfCore(v *[16]vec, w int, k *lfConsts) span {
	p3, p2, p1, p0 := v[4], v[5], v[6], v[7]
	q0, q1, q2, q3 := v[8], v[9], v[10], v[11]
	// filter_mask
	ap1p0, aq1q0 := absd(p1, p0), absd(q1, q0)
	m1 := ap1p0.Max(aq1q0).Max(absd(p3, p2)).Max(absd(p2, p1)).Max(absd(q2, q1)).Max(absd(q3, q2))
	apq0 := absd(p0, q0)
	bs := apq0.Add(apq0).Add(absd(p1, q1).ShiftAllRight(1))
	nm := m1.Greater(archsimd.BroadcastInt16x8(k.lim)).ToInt16x8().Or(bs.Greater(archsimd.BroadcastInt16x8(k.blim)).ToInt16x8())
	if nm.Not().IsZero() {
		return span{}
	}
	m := nm.Not()
	// flat_mask4 (only used for w >= 8)
	var flat vec
	if w >= 8 {
		fl := ap1p0.Max(aq1q0).Max(absd(p2, p0)).Max(absd(q2, q0)).Max(absd(p3, p0)).Max(absd(q3, q0))
		flat = m.AndNot(fl.Greater(archsimd.BroadcastInt16x8(k.one)).ToInt16x8())
	}
	// filter4 on all lanes
	thr := archsimd.BroadcastInt16x8(k.thr)
	hev := ap1p0.Greater(thr).ToInt16x8().Or(aq1q0.Greater(thr).ToInt16x8())
	bias := archsimd.BroadcastInt16x8(k.bias)
	lo := archsimd.BroadcastInt16x8(-k.bias)
	hi := archsimd.BroadcastInt16x8(k.bias - 1)
	ps1, ps0, qs0, qs1 := p1.Sub(bias), p0.Sub(bias), q0.Sub(bias), q1.Sub(bias)
	f := ps1.Sub(qs1).Max(lo).Min(hi).And(hev)
	d := qs0.Sub(ps0)
	f = f.Add(d).Add(d).Add(d).Max(lo).Min(hi)
	f1 := f.Add(archsimd.BroadcastInt16x8(4)).Min(hi).ShiftAllRight(3)
	f2 := f.Add(archsimd.BroadcastInt16x8(3)).Min(hi).ShiftAllRight(3)
	oq0 := qs0.Sub(f1).Max(lo).Min(hi).Add(bias)
	op0 := ps0.Add(f2).Max(lo).Min(hi).Add(bias)
	f3 := f1.Add(archsimd.BroadcastInt16x8(1)).ShiftAllRight(1)
	oq1 := sel(hev, q1, qs1.Sub(f3).Max(lo).Min(hi).Add(bias))
	op1 := sel(hev, p1, ps1.Add(f3).Max(lo).Min(hi).Add(bias))
	f4m := m.AndNot(flat)
	v[6] = sel(f4m, op1, p1)
	v[7] = sel(f4m, op0, p0)
	v[8] = sel(f4m, oq0, q0)
	v[9] = sel(f4m, oq1, q1)
	if w == 4 || flat.IsZero() {
		return span{6, 10}
	}
	// 7-tap filter (sums <= 8*4095+4: int16 is exact)
	four := archsimd.BroadcastInt16x8(4)
	sum := p3.Add(p3).Add(p3).Add(p2).Add(p2).Add(p1).Add(p0).Add(q0)
	o2 := sum.Add(four).ShiftAllRight(3)
	sum = sum.Sub(p3).Sub(p2).Add(p1).Add(q1)
	o1 := sum.Add(four).ShiftAllRight(3)
	sum = sum.Sub(p3).Sub(p1).Add(p0).Add(q2)
	o0 := sum.Add(four).ShiftAllRight(3)
	sum = sum.Sub(p3).Sub(p0).Add(q0).Add(q3)
	r0 := sum.Add(four).ShiftAllRight(3)
	sum = sum.Sub(p2).Sub(q0).Add(q1).Add(q3)
	r1 := sum.Add(four).ShiftAllRight(3)
	sum = sum.Sub(p1).Sub(q1).Add(q2).Add(q3)
	r2 := sum.Add(four).ShiftAllRight(3)
	v[5] = sel(flat, o2, p2)
	v[6] = sel(flat, o1, v[6])
	v[7] = sel(flat, o0, v[7])
	v[8] = sel(flat, r0, v[8])
	v[9] = sel(flat, r1, v[9])
	v[10] = sel(flat, r2, q2)
	if w != 16 {
		return span{5, 11}
	}
	// flat_mask5
	p7, p6, p5, p4 := v[0], v[1], v[2], v[3]
	q4, q5, q6, q7 := v[12], v[13], v[14], v[15]
	fl2 := absd(p4, p0).Max(absd(q4, q0)).Max(absd(p5, p0)).Max(absd(q5, q0)).Max(absd(p6, p0)).Max(absd(q6, q0)).Max(absd(p7, p0)).Max(absd(q7, q0))
	flat2 := flat.AndNot(fl2.Greater(archsimd.BroadcastInt16x8(k.one)).ToInt16x8())
	if flat2.IsZero() {
		return span{5, 11}
	}
	// 15-tap filter: the running sum is < 2^16, so wrap-around int16
	// arithmetic and a logical shift give the exact value.
	eight := archsimd.BroadcastInt16x8(8)
	t := func(x vec) vec { return x.Add(eight).AsUint16x8().ShiftAllRight(4).AsInt16x8() }
	s := p7.Add(p7).Add(p7).Add(p7).Add(p7).Add(p7).Add(p7).Add(p6).Add(p6).Add(p5).Add(p4).Add(p3).Add(p2).Add(p1).Add(p0).Add(q0)
	v[1] = sel(flat2, t(s), p6)
	s = s.Sub(p7).Sub(p6).Add(p5).Add(q1)
	v[2] = sel(flat2, t(s), p5)
	s = s.Sub(p7).Sub(p5).Add(p4).Add(q2)
	v[3] = sel(flat2, t(s), p4)
	s = s.Sub(p7).Sub(p4).Add(p3).Add(q3)
	v[4] = sel(flat2, t(s), p3)
	s = s.Sub(p7).Sub(p3).Add(p2).Add(q4)
	v[5] = sel(flat2, t(s), v[5])
	s = s.Sub(p7).Sub(p2).Add(p1).Add(q5)
	v[6] = sel(flat2, t(s), v[6])
	s = s.Sub(p7).Sub(p1).Add(p0).Add(q6)
	v[7] = sel(flat2, t(s), v[7])
	s = s.Sub(p7).Sub(p0).Add(q0).Add(q7)
	v[8] = sel(flat2, t(s), v[8])
	s = s.Sub(p6).Sub(q0).Add(q1).Add(q7)
	v[9] = sel(flat2, t(s), v[9])
	s = s.Sub(p5).Sub(q1).Add(q2).Add(q7)
	v[10] = sel(flat2, t(s), v[10])
	s = s.Sub(p4).Sub(q2).Add(q3).Add(q7)
	v[11] = sel(flat2, t(s), q3)
	s = s.Sub(p3).Sub(q3).Add(q4).Add(q7)
	v[12] = sel(flat2, t(s), q4)
	s = s.Sub(p2).Sub(q4).Add(q5).Add(q7)
	v[13] = sel(flat2, t(s), q5)
	s = s.Sub(p1).Sub(q5).Add(q6).Add(q7)
	v[14] = sel(flat2, t(s), q6)
	return span{1, 15}
}

// taps returns the first row index read for width w (p3 or p7) and the
// number of rows.
func taps(w int) (first, rows int) {
	if w == 16 {
		return 0, 16
	}
	return 4, 8
}

// ld8 loads 8 bytes as eight int16 lanes.
func ld8(s []uint8, a int) vec {
	var z archsimd.Uint64x2
	return z.SetElem(0, binary.LittleEndian.Uint64(s[a:a+8])).AsUint8x16().ExtendLo8ToUint16().AsInt16x8()
}

var packIdx = [16]int8{0, 2, 4, 6, 8, 10, 12, 14, 0, 2, 4, 6, 8, 10, 12, 14}

// narrow returns the low bytes of the eight lanes (values 0..255) as a
// little-endian uint64.
func narrow(x vec, idx archsimd.Int8x16) uint64 {
	return x.AsUint8x16().PermuteOrZero(idx).AsUint64x2().GetElem(0)
}

// transpose8 transposes the 8x8 matrix of int16 held in r[a:a+8] into
// c[b:b+8].
func transpose8(r *[16]vec, a int, c *[16]vec, b int) {
	a0 := r[a].InterleaveLo(r[a+1]).AsInt32x4()
	a1 := r[a].InterleaveHi(r[a+1]).AsInt32x4()
	a2 := r[a+2].InterleaveLo(r[a+3]).AsInt32x4()
	a3 := r[a+2].InterleaveHi(r[a+3]).AsInt32x4()
	a4 := r[a+4].InterleaveLo(r[a+5]).AsInt32x4()
	a5 := r[a+4].InterleaveHi(r[a+5]).AsInt32x4()
	a6 := r[a+6].InterleaveLo(r[a+7]).AsInt32x4()
	a7 := r[a+6].InterleaveHi(r[a+7]).AsInt32x4()
	b0 := a0.InterleaveLo(a2).AsInt64x2()
	b1 := a0.InterleaveHi(a2).AsInt64x2()
	b2 := a1.InterleaveLo(a3).AsInt64x2()
	b3 := a1.InterleaveHi(a3).AsInt64x2()
	b4 := a4.InterleaveLo(a6).AsInt64x2()
	b5 := a4.InterleaveHi(a6).AsInt64x2()
	b6 := a5.InterleaveLo(a7).AsInt64x2()
	b7 := a5.InterleaveHi(a7).AsInt64x2()
	c[b] = b0.InterleaveLo(b4).AsInt16x8()
	c[b+1] = b0.InterleaveHi(b4).AsInt16x8()
	c[b+2] = b1.InterleaveLo(b5).AsInt16x8()
	c[b+3] = b1.InterleaveHi(b5).AsInt16x8()
	c[b+4] = b2.InterleaveLo(b6).AsInt16x8()
	c[b+5] = b2.InterleaveHi(b6).AsInt16x8()
	c[b+6] = b3.InterleaveLo(b7).AsInt16x8()
	c[b+7] = b3.InterleaveHi(b7).AsInt16x8()
}

// lfH8 filters 8 positions s[o..o+7] of a horizontal edge (8-bit).
func lfH8(s []uint8, o, across, w int, k *lfConsts) {
	var v [16]vec
	first, rows := taps(w)
	a := o + (first-8)*across
	for j := first; j < first+rows; j++ {
		v[j] = ld8(s, a)
		a += across
	}
	sp := lfCore(&v, w, k)
	if sp.lo == sp.hi {
		return
	}
	idx := archsimd.LoadInt8x16Array(&packIdx)
	a = o + (sp.lo-8)*across
	for j := sp.lo; j < sp.hi; j++ {
		binary.LittleEndian.PutUint64(s[a:a+8], narrow(v[j], idx))
		a += across
	}
}

// lfV8 filters 8 positions (rows o, o+along, ...) of a vertical edge
// (8-bit).
func lfV8(s []uint8, o, along, w int, k *lfConsts) {
	var r, v [16]vec
	if w == 16 {
		a := o
		for i := 0; i < 8; i++ {
			r[i] = ld8(s, a-8)
			r[i+8] = ld8(s, a)
			a += along
		}
		transpose8(&r, 0, &v, 0)
		transpose8(&r, 8, &v, 8)
	} else {
		a := o - 4
		for i := 0; i < 8; i++ {
			r[i] = ld8(s, a)
			a += along
		}
		transpose8(&r, 0, &v, 4)
	}
	sp := lfCore(&v, w, k)
	if sp.lo == sp.hi {
		return
	}
	idx := archsimd.LoadInt8x16Array(&packIdx)
	if sp.hi-sp.lo <= 6 {
		// p2..q2 (or p1..q1) within the middle 8 columns p3..q3.
		transpose8(&v, 4, &r, 0)
		a := o
		for i := 0; i < 8; i++ {
			u := narrow(r[i], idx) // bytes p3..q3
			if sp.lo == 6 {
				binary.LittleEndian.PutUint32(s[a-2:a+2], uint32(u>>16))
			} else {
				binary.LittleEndian.PutUint32(s[a-3:a+1], uint32(u>>8))
				binary.LittleEndian.PutUint16(s[a+1:a+3], uint16(u>>40))
			}
			a += along
		}
		return
	}
	// p6..q6
	transpose8(&v, 0, &r, 0)
	transpose8(&v, 8, &r, 8)
	a := o
	for i := 0; i < 8; i++ {
		l := narrow(r[i], idx)   // p7..p0
		h := narrow(r[i+8], idx) // q0..q7
		binary.LittleEndian.PutUint32(s[a-7:a-3], uint32(l>>8))
		binary.LittleEndian.PutUint16(s[a-3:a-1], uint16(l>>40))
		s[a-1] = byte(l >> 56)
		binary.LittleEndian.PutUint32(s[a:a+4], uint32(h))
		binary.LittleEndian.PutUint16(s[a+4:a+6], uint16(h>>32))
		s[a+6] = byte(h >> 48)
		a += along
	}
}

// ld16 loads 8 uint16 samples as int16 lanes and folds them into the
// running maximum.
func ld16(s []uint16, a int, mx *archsimd.Uint16x8) vec {
	x := archsimd.LoadUint16x8(s[a : a+8])
	*mx = mx.Max(x)
	return x.AsInt16x8()
}

// lfH16 is lfH8 for 16-bit samples; it returns false without writing when
// a sample exceeds the bit depth's maximum (the scalar kernel then runs).
func lfH16(s []uint16, o, across, w int, k *lfConsts) bool {
	var v [16]vec
	var mx archsimd.Uint16x8
	first, rows := taps(w)
	a := o + (first-8)*across
	for j := first; j < first+rows; j++ {
		v[j] = ld16(s, a, &mx)
		a += across
	}
	if !mx.SubSaturated(archsimd.BroadcastUint16x8(k.maxv)).IsZero() {
		return false
	}
	sp := lfCore(&v, w, k)
	a = o + (sp.lo-8)*across
	for j := sp.lo; j < sp.hi; j++ {
		v[j].AsUint16x8().Store(s[a : a+8])
		a += across
	}
	return true
}

// lfV16 is lfV8 for 16-bit samples (see lfH16 for the result).
func lfV16(s []uint16, o, along, w int, k *lfConsts) bool {
	var r, v [16]vec
	var mx archsimd.Uint16x8
	if w == 16 {
		a := o
		for i := 0; i < 8; i++ {
			r[i] = ld16(s, a-8, &mx)
			r[i+8] = ld16(s, a, &mx)
			a += along
		}
		transpose8(&r, 0, &v, 0)
		transpose8(&r, 8, &v, 8)
	} else {
		a := o - 4
		for i := 0; i < 8; i++ {
			r[i] = ld16(s, a, &mx)
			a += along
		}
		transpose8(&r, 0, &v, 4)
	}
	if !mx.SubSaturated(archsimd.BroadcastUint16x8(k.maxv)).IsZero() {
		return false
	}
	sp := lfCore(&v, w, k)
	if sp.lo == sp.hi {
		return true
	}
	var t [16]uint16
	if sp.hi-sp.lo <= 6 {
		transpose8(&v, 4, &r, 0)
		a := o
		for i := 0; i < 8; i++ {
			r[i].AsUint16x8().StoreArray((*[8]uint16)(t[:8]))
			// t[0..7] = p3..q3; rows sp.lo..sp.hi map to t[sp.lo-4..].
			copy(s[a+sp.lo-8:a+sp.hi-8], t[sp.lo-4:sp.hi-4])
			a += along
		}
		return true
	}
	transpose8(&v, 0, &r, 0)
	transpose8(&v, 8, &r, 8)
	a := o
	for i := 0; i < 8; i++ {
		r[i].AsUint16x8().StoreArray((*[8]uint16)(t[:8]))
		r[i+8].AsUint16x8().StoreArray((*[8]uint16)(t[8:]))
		copy(s[a-7:a+7], t[1:15])
		a += along
	}
	return true
}
