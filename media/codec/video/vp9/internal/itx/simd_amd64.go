// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

//go:build goexperiment.simd && amd64

// AVX2 paths (simd/archsimd, built only with GOEXPERIMENT=simd): the row
// and column passes of the 8x8..32x32 transforms (simd_tx_amd64.go,
// generated from the scalar code by gensimd.go), the residual add and the
// DC-only add. Every
// function returns false, before writing anything, when it does not handle
// the case; the scalar code then runs. Outputs are bit-identical to the
// scalar code for all inputs (simd_amd64_test.go).
//
// AVX2 paths written by Claude Opus 5.5 (Anthropic) for Ombrine.

package itx

import (
	"encoding/binary"
	"simd/archsimd"
)

// useAVX2 enables the vector paths; tests clear it for the scalar reference.
var useAVX2 = archsimd.X86.AVX2()

// lowBytes picks byte 0 of every int32 lane into the low dword of each
// 128-bit half (vpshufb; -1 zeroes).
var lowBytes = [32]int8{
	0, 4, 8, 12, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
	0, 4, 8, 12, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
}

// packQ gathers dwords 0, 1, 4, 5 (the vpackusdw results of both halves).
var packQ = [8]uint32{0, 1, 4, 5, 0, 1, 4, 5}

// colsAddSIMD is the column pass and residual add of pass2D for n >= 8:
// rows is the number of leading rows of tmp that may be non-zero (the rest
// is zero), kr the column transform's input count index. Inputs within
// colVLim use the plain 32-bit code (colV); larger ones, up to 2^24 (pass2D's row
// checks guarantee < 2^25), the exact split-product code (colW). It declines (before writing) for anything larger.
func colsAddSIMD[P Pixel](dst []P, off, stride int, tmp []int32, n, colT, kr, rows, maxv int) bool {
	if !useAVX2 || n < 8 || uint(colT*8+kr) >= uint(len(colVLim)) || rows < 1 || rows > n || len(tmp) < n*n {
		return false
	}
	lim := colVLim[colT*8+kr]
	if lim == 0 {
		return false
	}
	switch any(dst).(type) {
	case []uint8, []uint16:
	default:
		return false
	}
	t := tmp[: rows*n : rows*n]
	var acc archsimd.Int32x8
	for i := 0; i+8 <= len(t); i += 8 {
		v := archsimd.LoadInt32x8Array((*[8]int32)(t[i:]))
		acc = acc.Or(v.Xor(v.ShiftAllRight(31)))
	}
	var a [8]int32
	acc.StoreArray(&a)
	switch m := a[0] | a[1] | a[2] | a[3] | a[4] | a[5] | a[6] | a[7]; {
	case m < lim:
		for i := 0; i < n; i += 8 {
			colV(colT, kr, tmp[i:], tmp[i:])
		}
	case m < validRange/2: // |x| <= 2^24 < 2^25
		for i := 0; i < n; i += 8 {
			colW(colT, kr, tmp[i:], tmp[i:])
		}
	default:
		return false
	}
	return addResSIMD(dst, off, stride, tmp, n, maxv)
}

// addResSIMD is addRes for n >= 8 and plain uint8 / uint16 samples.
func addResSIMD[P Pixel](dst []P, off, stride int, res []int32, n, maxv int) bool {
	if !useAVX2 || n < 8 || n&7 != 0 || len(res) < n*n {
		return false
	}
	switch d := any(dst).(type) {
	case []uint8:
		addRes8V(d, off, stride, res, n)
		return true
	case []uint16:
		addRes16V(d, off, stride, res, n, maxv)
		return true
	}
	return false
}

// addRes8V adds 8 residuals at a time. The residual is first clamped to
// [-256, 256], which leaves clip(d + r, 0, 255) unchanged for d in
// [0, 255] and keeps the sum inside int32.
func addRes8V(d []uint8, off, stride int, res []int32, n int) {
	var zero archsimd.Int32x8
	lo := archsimd.BroadcastInt32x8(-256)
	hi := archsimd.BroadcastInt32x8(256)
	k255 := archsimd.BroadcastInt32x8(255)
	idx := archsimd.LoadInt8x32Array(&lowBytes)
	for j := 0; j < n; j++ {
		p := off + j*stride
		row := d[p : p+n : p+n]
		r := res[j*n : j*n+n : j*n+n]
		for k := 0; k+8 <= len(row); k += 8 {
			var z archsimd.Uint64x2
			px := z.SetElem(0, binary.LittleEndian.Uint64(row[k:k+8])).AsUint8x16().ExtendLo8ToUint32().AsInt32x8()
			rv := archsimd.LoadInt32x8Array((*[8]int32)(r[k : k+8])).Max(lo).Min(hi)
			x := px.Add(rv).Max(zero).Min(k255)
			b := x.AsUint8x32().PermuteOrZeroGrouped(idx).AsUint32x8()
			binary.LittleEndian.PutUint64(row[k:k+8], uint64(b.GetLo().GetElem(0))|uint64(b.GetHi().GetElem(0))<<32)
		}
	}
}

// addRes16V is addRes8V for 16-bit samples (bit depth 8, 10 or 12): the
// residual is clamped to [-65536, 65536] (maxv < 65536).
func addRes16V(d []uint16, off, stride int, res []int32, n, maxv int) {
	lo := archsimd.BroadcastInt32x8(-65536)
	hi := archsimd.BroadcastInt32x8(65536)
	km := archsimd.BroadcastInt32x8(int32(maxv))
	perm := archsimd.LoadUint32x8Array(&packQ)
	for j := 0; j < n; j++ {
		p := off + j*stride
		row := d[p : p+n : p+n]
		r := res[j*n : j*n+n : j*n+n]
		for k := 0; k+8 <= len(row); k += 8 {
			px := archsimd.LoadUint16x8Array((*[8]uint16)(row[k : k+8])).ExtendToUint32().AsInt32x8()
			rv := archsimd.LoadInt32x8Array((*[8]int32)(r[k : k+8])).Max(lo).Min(hi)
			x := px.Add(rv).Min(km) // vpackusdw clamps negatives to 0
			y := x.SaturateToUint16ConcatGrouped(x).AsUint32x8().Permute(perm)
			y.GetLo().AsUint16x8().StoreArray((*[8]uint16)(row[k : k+8]))
		}
	}
}

// addDCSIMD adds the constant a1 (non-zero) to the n x n block with
// clipping (addDC's loop) for n >= 16 (8-bit; n = 8 has a SWAR path) or
// n >= 8 (16-bit samples).
func addDCSIMD[P Pixel](dst []P, off, stride, n, a1, maxv int) bool {
	if !useAVX2 || n < 8 {
		return false
	}
	neg := a1 < 0
	a := a1
	if neg {
		a = -a
	}
	switch d := any(dst).(type) {
	case []uint8:
		if n < 16 {
			return false
		}
		a = min(a, 255)
		if n == 16 {
			v := archsimd.BroadcastUint8x16(uint8(a))
			for j := 0; j < 16; j++ {
				p := off + j*stride
				s := (*[16]uint8)(d[p : p+16])
				x := archsimd.LoadUint8x16Array(s)
				if neg {
					x = x.SubSaturated(v)
				} else {
					x = x.AddSaturated(v)
				}
				x.StoreArray(s)
			}
			return true
		}
		v := archsimd.BroadcastUint8x32(uint8(a))
		for j := 0; j < n; j++ {
			p := off + j*stride
			row := d[p : p+n : p+n]
			for k := 0; k+32 <= len(row); k += 32 {
				s := (*[32]uint8)(row[k : k+32])
				x := archsimd.LoadUint8x32Array(s)
				if neg {
					x = x.SubSaturated(v)
				} else {
					x = x.AddSaturated(v)
				}
				x.StoreArray(s)
			}
		}
		return true
	case []uint16:
		a = min(a, 65535)
		if n == 8 {
			v := archsimd.BroadcastUint16x8(uint16(a))
			m := archsimd.BroadcastUint16x8(uint16(maxv))
			for j := 0; j < 8; j++ {
				p := off + j*stride
				s := (*[8]uint16)(d[p : p+8])
				x := archsimd.LoadUint16x8Array(s)
				if neg {
					x = x.SubSaturated(v)
				} else {
					x = x.AddSaturated(v)
				}
				x.Min(m).StoreArray(s)
			}
			return true
		}
		v := archsimd.BroadcastUint16x16(uint16(a))
		m := archsimd.BroadcastUint16x16(uint16(maxv))
		for j := 0; j < n; j++ {
			p := off + j*stride
			row := d[p : p+n : p+n]
			for k := 0; k+16 <= len(row); k += 16 {
				s := (*[16]uint16)(row[k : k+16])
				x := archsimd.LoadUint16x16Array(s)
				if neg {
					x = x.SubSaturated(v)
				} else {
					x = x.AddSaturated(v)
				}
				x.Min(m).StoreArray(s)
			}
		}
		return true
	}
	return false
}

// transpose8 transposes the 8x8 block whose rows are r0..r7.
func transpose8(r0, r1, r2, r3, r4, r5, r6, r7 archsimd.Int32x8) (c0, c1, c2, c3, c4, c5, c6, c7 archsimd.Int32x8) {
	t0, t1 := r0.InterleaveLoGrouped(r1).AsInt64x4(), r0.InterleaveHiGrouped(r1).AsInt64x4()
	t2, t3 := r2.InterleaveLoGrouped(r3).AsInt64x4(), r2.InterleaveHiGrouped(r3).AsInt64x4()
	t4, t5 := r4.InterleaveLoGrouped(r5).AsInt64x4(), r4.InterleaveHiGrouped(r5).AsInt64x4()
	t6, t7 := r6.InterleaveLoGrouped(r7).AsInt64x4(), r6.InterleaveHiGrouped(r7).AsInt64x4()
	u0, u1 := t0.InterleaveLoGrouped(t2).AsInt32x8(), t0.InterleaveHiGrouped(t2).AsInt32x8()
	u2, u3 := t1.InterleaveLoGrouped(t3).AsInt32x8(), t1.InterleaveHiGrouped(t3).AsInt32x8()
	u4, u5 := t4.InterleaveLoGrouped(t6).AsInt32x8(), t4.InterleaveHiGrouped(t6).AsInt32x8()
	u6, u7 := t5.InterleaveLoGrouped(t7).AsInt32x8(), t5.InterleaveHiGrouped(t7).AsInt32x8()
	c0, c4 = u0.ConcatPermute128Scalars(0, 2, u4), u0.ConcatPermute128Scalars(1, 3, u4)
	c1, c5 = u1.ConcatPermute128Scalars(0, 2, u5), u1.ConcatPermute128Scalars(1, 3, u5)
	c2, c6 = u2.ConcatPermute128Scalars(0, 2, u6), u2.ConcatPermute128Scalars(1, 3, u6)
	c3, c7 = u3.ConcatPermute128Scalars(0, 2, u7), u3.ConcatPermute128Scalars(1, 3, u7)
	return
}

// ld8 loads 8 int32 at s[o:] (o >= 0, o+8 <= len(s) checked by the slice).
func ld8(s []int32, o int) archsimd.Int32x8 {
	return archsimd.LoadInt32x8Array((*[8]int32)(s[o : o+8]))
}

// rowsSIMD is pass2D's row pass for n >= 8 and at least 4 rows: 8 rows at
// a time, transposed so that each lane is one row. It returns the last
// row with a non-zero input (-1 if none) and nr (rows done), or last = -2
// when some row holds an input of magnitude >= lim (pass2D then returns
// false, before writing dst, like the scalar loop); done = 0 means not
// handled (the scalar loop runs).
func rowsSIMD(c, tmp []int32, n, rowT, ri, ci int, lim int32) (last, done int) {
	nr, kn := 1<<ri, 1<<ci
	if !useAVX2 || n < 8 || nr < 4 || nr > n || kn > n || len(c) < n*n || len(tmp) < n*n ||
		uint(rowT*8+ci) >= uint(len(rowVLim)) || rowVLim[rowT*8+ci] == 0 {
		return -1, 0
	}
	var inT, outT [32 * 8]int32
	kc := max(kn, 8)
	last = -1
	for r0 := 0; r0 < nr; r0 += 8 {
		nv := min(8, nr-r0)
		for k0 := 0; k0 < kc; k0 += 8 {
			o := r0*n + k0
			a0, a1, a2, a3 := ld8(c, o), ld8(c, o+n), ld8(c, o+2*n), ld8(c, o+3*n)
			var a4, a5, a6, a7 archsimd.Int32x8 // zero rows past nr
			if nv > 4 {
				a4, a5, a6, a7 = ld8(c, o+4*n), ld8(c, o+5*n), ld8(c, o+6*n), ld8(c, o+7*n)
			}
			c0, c1, c2, c3, c4, c5, c6, c7 := transpose8(a0, a1, a2, a3, a4, a5, a6, a7)
			b := inT[k0*8 : k0*8+64 : k0*8+64]
			c0.StoreArray((*[8]int32)(b[0:8]))
			c1.StoreArray((*[8]int32)(b[8:16]))
			c2.StoreArray((*[8]int32)(b[16:24]))
			c3.StoreArray((*[8]int32)(b[24:32]))
			c4.StoreArray((*[8]int32)(b[32:40]))
			c5.StoreArray((*[8]int32)(b[40:48]))
			c6.StoreArray((*[8]int32)(b[48:56]))
			c7.StoreArray((*[8]int32)(b[56:64]))
		}
		// Per-row OR of the inputs (nz) and of x^(x>>31) (mg), as row1D.
		var nzv, mgv archsimd.Int32x8
		for k := 0; k < kn; k++ {
			v := ld8(inT[:], k*8)
			nzv = nzv.Or(v)
			mgv = mgv.Or(v.Xor(v.ShiftAllRight(31)))
		}
		var nz, mg [8]int32
		nzv.StoreArray(&nz)
		mgv.StoreArray(&mg)
		m := mg[0] | mg[1] | mg[2] | mg[3] | mg[4] | mg[5] | mg[6] | mg[7]
		if m >= lim {
			return -2, 0
		}
		lastHere := -1
		for j := 0; j < nv; j++ {
			if nz[j] != 0 {
				lastHere = j
			}
		}
		if lastHere < 0 {
			continue // all-zero rows: the outputs stay zero
		}
		last = r0 + lastHere
		if m < rowVLim[rowT*8+ci] {
			rowV(rowT, ci, inT[:], outT[:])
		} else {
			rowW(rowT, ci, inT[:], outT[:]) // m < lim <= 2^23
		}
		for k0 := 0; k0 < n; k0 += 8 {
			r0v, r1v, r2v, r3v, r4v, r5v, r6v, r7v := transpose8(ld8(outT[:], k0*8), ld8(outT[:], k0*8+8),
				ld8(outT[:], k0*8+16), ld8(outT[:], k0*8+24), ld8(outT[:], k0*8+32), ld8(outT[:], k0*8+40),
				ld8(outT[:], k0*8+48), ld8(outT[:], k0*8+56))
			o := r0*n + k0
			r0v.StoreArray((*[8]int32)(tmp[o : o+8]))
			if nv > 1 {
				r1v.StoreArray((*[8]int32)(tmp[o+n : o+n+8]))
				r2v.StoreArray((*[8]int32)(tmp[o+2*n : o+2*n+8]))
				r3v.StoreArray((*[8]int32)(tmp[o+3*n : o+3*n+8]))
			}
			if nv > 4 {
				r4v.StoreArray((*[8]int32)(tmp[o+4*n : o+4*n+8]))
				r5v.StoreArray((*[8]int32)(tmp[o+5*n : o+5*n+8]))
				r6v.StoreArray((*[8]int32)(tmp[o+6*n : o+6*n+8]))
				r7v.StoreArray((*[8]int32)(tmp[o+7*n : o+7*n+8]))
			}
		}
	}
	return last, nr
}
