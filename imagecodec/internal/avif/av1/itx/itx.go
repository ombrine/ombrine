// Package itx implements AV1 dequantisation, inverse transforms and
// reconstruction: the reconstruct process of spec section 7.12.3 and the
// inverse transform process of section 7.13 (AV1 Bitstream & Decoding
// Process Specification). The arithmetic follows the specification exactly,
// so output is bit-exact with other conformant decoders; the butterfly
// networks are generated as straight-line code by gen.go.
//
// Input is untrusted: out-of-range coefficient values or parameters produce
// garbage samples, never a panic. Go integer arithmetic wraps, and every
// slice index is bounded by the transform size.
package itx

//go:generate go run gen.go

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// Inverse ADST4 constants (spec section 7.13.2.6).
const (
	sinpi19 = 1321
	sinpi29 = 2482
	sinpi39 = 3344
	sinpi49 = 3803
)

// kind is the 1D transform applied in one direction.
type kind uint8

const (
	kDCT kind = iota
	kADST
	kIdentity
)

// rowKind and colKind map PlaneTxType to the 1D transforms of spec section
// 7.13.3 (row = horizontal, uses log2W; col = vertical, uses log2H). The
// FLIPADST variants use the ADST; the flip is applied when adding to the
// frame.
var rowKind = [TX_TYPES]kind{
	DCT_DCT: kDCT, ADST_DCT: kDCT, FLIPADST_DCT: kDCT, H_DCT: kDCT,
	DCT_ADST: kADST, ADST_ADST: kADST, DCT_FLIPADST: kADST, FLIPADST_FLIPADST: kADST,
	ADST_FLIPADST: kADST, FLIPADST_ADST: kADST, H_ADST: kADST, H_FLIPADST: kADST,
	IDTX: kIdentity, V_DCT: kIdentity, V_ADST: kIdentity, V_FLIPADST: kIdentity,
}

var colKind = [TX_TYPES]kind{
	DCT_DCT: kDCT, DCT_ADST: kDCT, DCT_FLIPADST: kDCT, V_DCT: kDCT,
	ADST_DCT: kADST, ADST_ADST: kADST, FLIPADST_DCT: kADST, FLIPADST_FLIPADST: kADST,
	ADST_FLIPADST: kADST, FLIPADST_ADST: kADST, V_ADST: kADST, V_FLIPADST: kADST,
	IDTX: kIdentity, H_DCT: kIdentity, H_ADST: kIdentity, H_FLIPADST: kIdentity,
}

// flipUD and flipLR per PlaneTxType (spec section 7.12.3).
var flipUDType = [TX_TYPES]bool{FLIPADST_DCT: true, FLIPADST_ADST: true, V_FLIPADST: true, FLIPADST_FLIPADST: true}
var flipLRType = [TX_TYPES]bool{DCT_FLIPADST: true, ADST_FLIPADST: true, H_FLIPADST: true, FLIPADST_FLIPADST: true}

// Scratch holds reusable buffers; one per decoder goroutine. The zero value
// is ready to use.
type Scratch struct {
	res [64 * 64]int32 // Residual[i][j] at i*w+j
	t   [64]int32      // the array T of the 1D transforms
}

// Reconstruct implements spec 7.12.3 for one transform block.
//
//   - dst/stride: the plane (CurrFrame[plane]); the block's top-left sample
//     is dst[0], sample (row i, col j) is dst[i*stride+j]. If the w x h block
//     does not fit in dst nothing is written.
//   - quant: Quant[] as produced by the coeffs() syntax: Quant[i*tw+j],
//     tw=Min(32,w), th=Min(32,h). Only the first tw*th entries are used, and
//     they are all zero on return.
//   - txSz, txType: spec TxSize / PlaneTxType values.
//   - dcQ, acQ: get_dc_quant(plane), get_ac_quant(plane).
//   - qm: nil when no quantizer matrix applies; otherwise
//     Quantizer_Matrix[SegQMLevel][plane>0][Qm_Offset[txSz]:], indexed
//     qm[i*tw+j].
//   - lossless: Lossless for the block's segment (the WHT is used for
//     TX_4X4).
//   - bitDepth: 8, 10 or 12.
//   - eob: number of coefficients read in scan order. When eob is 1 only
//     quant[0] is examined (every scan starts at position 0).
func (s *Scratch) Reconstruct(dst []uint16, stride int, quant []int32, txSz, txType, dcQ, acQ int, qm []uint8,
	lossless bool, bitDepth int, eob int) {
	s.ReconstructNZ(dst, stride, quant, txSz, txType, dcQ, acQ, qm, lossless, bitDepth, eob, 32, 32)
}

// ReconstructNZ is Reconstruct for a block whose non-zero coefficients all
// lie in the first nzRows rows and nzCols columns of quant (row i < nzRows,
// column j < nzCols of Quant[i*tw+j]); the rest of quant is not examined
// and must be zero.
func (s *Scratch) ReconstructNZ(dst []uint16, stride int, quant []int32, txSz, txType, dcQ, acQ int, qm []uint8,
	lossless bool, bitDepth int, eob, nzRows, nzCols int) {
	if uint(txSz) >= TX_SIZES_ALL {
		return
	}
	log2W, log2H := Tx_Width_Log2[txSz], Tx_Height_Log2[txSz]
	w, h := 1<<log2W, 1<<log2H
	tw, th := min(32, w), min(32, h)
	n := tw * th
	if len(quant) < n {
		clear(quant)
		return
	}
	quant = quant[:n]
	if eob == 1 {
		// Only Quant[0] can be non-zero; clearing the whole array is
		// unnecessary.
		quant = quant[:1]
	}
	if stride < w || stride > len(dst) || len(dst) < (h-1)*stride+w {
		clear(quant)
		return
	}
	if uint(txType) >= TX_TYPES {
		txType = DCT_DCT
	}
	if bitDepth != 10 && bitDepth != 12 {
		bitDepth = 8
	}
	if len(qm) < n {
		qm = nil
	}
	if lossless && txSz == TX_4X4 {
		s.reconstructLossless(dst, stride, quant, txType, dcQ, acQ, qm, bitDepth)
		return
	}

	dqShift := uint(0)
	switch txSz {
	case TX_32X32, TX_16X32, TX_32X16, TX_16X64, TX_64X16:
		dqShift = 1
	case TX_64X64, TX_32X64, TX_64X32:
		dqShift = 2
	}
	dqLim := int64(1) << (7 + bitDepth)
	rowLo, rowHi := -dqLim, dqLim-1 // rowClampRange = BitDepth + 8
	colR := max(bitDepth+6, 16)
	colLo, colHi := -(int64(1) << (colR - 1)), (int64(1)<<(colR-1))-1
	rowShift := uint(Transform_Row_Shift[txSz])
	rowRnd := (int64(1) << rowShift) >> 1
	rect := log2W-log2H == 1 || log2H-log2W == 1

	rk, ck := rowKind[txType], colKind[txType]
	rk = validKind(rk, log2W)
	ck = validKind(ck, log2H)

	// DC-only DCT_DCT: every row transform input is zero except row 0, whose
	// only non-zero input is T[0]. The inverse DCT of [d, 0, ...] is the
	// constant Clip(Round2(d*2896, 12)) (steps 12, 17 and the following H()
	// with zero partners), so the residual block is flat.
	if len(quant) == 1 && rk == kDCT && ck == kDCT {
		v := quant[0]
		quant[0] = 0
		if v == 0 {
			return
		}
		d := dequant(v, dcQ, qm, dqShift, dqLim)
		if rect {
			d = (d*2896 + 2048) >> 12
		}
		d = min(max((d*2896+2048)>>12, rowLo), rowHi)
		d = min(max((d+rowRnd)>>(rowShift&63), colLo), colHi)
		d = min(max((d*2896+2048)>>12, colLo), colHi)
		d = (d + 8) >> 4
		addFlat(dst, stride, w, h, d, bitDepth)
		return
	}

	t := &s.t
	res := s.res[:w*h]
	lastNZ := -1 // last row with a non-zero row transform input
	rowsNZ, colsNZ := min(th, max(nzRows, 0)), min(tw, max(nzCols, 0))
	for i := 0; i < rowsNZ; i++ {
		if i*tw >= len(quant) {
			break
		}
		row := quant[i*tw : min(i*tw+colsNZ, len(quant))]
		last := -1
		for j, v := range row {
			if v == 0 {
				t[j&63] = 0
				continue
			}
			row[j] = 0
			q := acQ
			if i == 0 && j == 0 {
				q = dcQ
			}
			var m []uint8
			if qm != nil {
				m = qm[i*tw+j:]
			}
			t[j&63] = int32(dequant(v, q, m, dqShift, dqLim))
			last = j
		}
		if last < 0 {
			continue
		}
		// Rows between the previous non-zero row and this one are zero.
		clear(res[(lastNZ+1)*w : i*w])
		lastNZ = i
		k := last + 1
		if rect {
			for j := range t[:k] {
				t[j] = int32((int64(t[j])*2896 + 2048) >> 12)
			}
		}
		tx1d(rk, log2W, t, k, rowLo, rowHi)
		out := res[i*w : i*w+w]
		for j := range out {
			out[j] = int32(min(max((int64(t[j&63])+rowRnd)>>(rowShift&63), colLo), colHi))
		}
	}
	if lastNZ < 0 {
		return // all-zero residual: CurrFrame is unchanged
	}

	// Column transforms, each added to its frame column directly (step 3
	// of 7.12.3 with the final Round2(T[i], colShift = 4) of 7.13.3).
	kc := lastNZ + 1
	maxv := int32(1)<<bitDepth - 1
	flipUD, flipLR := flipUDType[txType], flipLRType[txType]
	dst = dst[:(h-1)*stride+w]
	for j := 0; j < w; j++ {
		for i := 0; i < kc; i++ {
			t[i&63] = res[i*w+j]
		}
		tx1d(ck, log2H, t, kc, colLo, colHi)
		o, step := j, stride
		if flipLR {
			o = w - 1 - j
		}
		if flipUD {
			o += (h - 1) * stride
			step = -stride
		}
		for i := 0; i < h; i++ {
			p := &dst[o]
			*p = uint16(min(max(int32(*p)+(t[i&63]+8)>>4, 0), maxv))
			o += step
		}
	}
}

// validKind replaces 1D transforms the specification does not define for a
// size (only reachable with a non-conformant stream) by the DCT.
func validKind(k kind, log2n int) kind {
	switch {
	case k == kADST && log2n > 4:
		return kDCT
	case k == kIdentity && log2n > 5:
		return kDCT
	}
	return k
}

// dequant implements steps 1b-1f of spec section 7.12.3 for one non-zero
// coefficient; m is the quantizer matrix from the coefficient's position
// (nil when none applies).
func dequant(v int32, q int, m []uint8, dqShift uint, lim int64) int64 {
	q2 := int64(q)
	if len(m) > 0 {
		q2 = (q2*int64(m[0]) + 16) >> 5
	}
	dq := int64(v) * q2
	var d int64
	if dq < 0 {
		d = -(((-dq) & 0xFFFFFF) >> (dqShift & 3))
	} else {
		d = (dq & 0xFFFFFF) >> (dqShift & 3)
	}
	return min(max(d, -lim), lim-1)
}

// tx1d applies the 1D transform of kind kd and size 1<<log2n to t, whose
// inputs t[k:] are known to be zero (they need not be stored as zero).
func tx1d(kd kind, log2n int, t *[64]int32, k int, lo, hi int64) {
	k = max(min(k, 1<<log2n, 32), 1)
	switch kd {
	case kADST:
		clear(t[k : 1<<log2n])
		switch log2n {
		case 2:
			iadst4(t)
		case 3:
			iadst8(t, lo, hi)
		default:
			iadst16(t, lo, hi)
		}
	case kIdentity:
		iidentity(log2n, t, k)
	default:
		idct(log2n, t, k, lo, hi)
	}
}

// idct dispatches to the generated DCT variant that reads the fewest inputs
// while covering t[0:k].
func idct(log2n int, t *[64]int32, k int, lo, hi int64) {
	switch log2n {
	case 2:
		clear(t[k:4])
		idct4(t, lo, hi)
	case 3:
		switch {
		case k == 1:
			idct8k1(t, lo, hi)
		case k == 2:
			idct8k2(t, lo, hi)
		case k <= 4:
			clear(t[k:4])
			idct8k4(t, lo, hi)
		default:
			clear(t[k:8])
			idct8(t, lo, hi)
		}
	case 4:
		switch {
		case k == 1:
			idct16k1(t, lo, hi)
		case k <= 4:
			clear(t[k:4])
			idct16k4(t, lo, hi)
		case k <= 8:
			clear(t[k:8])
			idct16k8(t, lo, hi)
		default:
			clear(t[k:16])
			idct16(t, lo, hi)
		}
	case 5:
		switch {
		case k == 1:
			idct32k1(t, lo, hi)
		case k <= 4:
			clear(t[k:4])
			idct32k4(t, lo, hi)
		case k <= 8:
			clear(t[k:8])
			idct32k8(t, lo, hi)
		case k <= 16:
			clear(t[k:16])
			idct32k16(t, lo, hi)
		default:
			clear(t[k:32])
			idct32(t, lo, hi)
		}
	default:
		switch {
		case k == 1:
			idct64k1(t, lo, hi)
		case k <= 4:
			clear(t[k:4])
			idct64k4(t, lo, hi)
		case k <= 8:
			clear(t[k:8])
			idct64k8(t, lo, hi)
		case k <= 16:
			clear(t[k:16])
			idct64k16(t, lo, hi)
		default:
			clear(t[k:32])
			idct64k32(t, lo, hi)
		}
	}
}

// iadst4 is the inverse ADST4 process of spec section 7.13.2.6.
func iadst4(t *[64]int32) {
	t0, t1, t2, t3 := int64(t[0]), int64(t[1]), int64(t[2]), int64(t[3])
	s0 := sinpi19 * t0
	s1 := sinpi29 * t0
	s2 := sinpi39 * t1
	s3 := sinpi49 * t2
	s4 := sinpi19 * t2
	s5 := sinpi29 * t3
	s6 := sinpi49 * t3
	a7 := t0 - t2
	b7 := a7 + t3

	s0 = s0 + s3
	s1 = s1 - s4
	s3 = s2
	s2 = sinpi39 * b7

	s0 = s0 + s5
	s1 = s1 - s6

	x0 := s0 + s3
	x1 := s1 + s3
	x2 := s2
	x3 := s0 + s1

	x3 = x3 - s3

	t[0] = int32((x0 + 2048) >> 12)
	t[1] = int32((x1 + 2048) >> 12)
	t[2] = int32((x2 + 2048) >> 12)
	t[3] = int32((x3 + 2048) >> 12)
}

// iidentity is the inverse identity transform process of spec section
// 7.13.2.15 (log2n 2..5); t[k:] are known zero and are set to zero.
func iidentity(log2n int, t *[64]int32, k int) {
	n := 1 << log2n
	in := t[:k]
	switch log2n {
	case 2:
		for i, v := range in {
			in[i] = int32((int64(v)*5793 + 2048) >> 12)
		}
	case 3:
		for i, v := range in {
			in[i] = v * 2
		}
	case 4:
		for i, v := range in {
			in[i] = int32((int64(v)*11586 + 2048) >> 12)
		}
	default:
		for i, v := range in {
			in[i] = v * 4
		}
	}
	clear(t[k:n])
}

// iwht is the inverse Walsh-Hadamard transform process of spec section
// 7.13.2.10 on t[0:4].
func iwht(t *[64]int32, shift uint) {
	a := t[0] >> shift
	c := t[1] >> shift
	d := t[2] >> shift
	b := t[3] >> shift
	a += c
	d -= b
	e := (a - d) >> 1
	b = e - b
	c = e - c
	a -= b
	d += c
	t[0] = a
	t[1] = b
	t[2] = c
	t[3] = d
}

// reconstructLossless is spec section 7.12.3 for a lossless 4x4 block: the
// WHT with rowShift = colShift = 0 and no rectangular scaling.
func (s *Scratch) reconstructLossless(dst []uint16, stride int, quant []int32, txType, dcQ, acQ int, qm []uint8,
	bitDepth int) {
	lim := int64(1) << (7 + bitDepth)
	colR := max(bitDepth+6, 16)
	colLo, colHi := -(int32(1) << (colR - 1)), (int32(1)<<(colR-1))-1
	var res [16]int32
	t := &s.t
	for i := 0; i < 4; i++ {
		for j := 0; j < 4; j++ {
			p := i*4 + j
			if p >= len(quant) || quant[p] == 0 {
				t[j] = 0
				continue
			}
			q := acQ
			if p == 0 {
				q = dcQ
			}
			var m []uint8
			if qm != nil {
				m = qm[p:]
			}
			t[j] = int32(dequant(quant[p], q, m, 0, lim))
			quant[p] = 0
		}
		iwht(t, 2)
		for j := 0; j < 4; j++ {
			res[i*4+j] = min(max(t[j], colLo), colHi)
		}
	}
	for j := 0; j < 4; j++ {
		for i := 0; i < 4; i++ {
			t[i] = res[i*4+j]
		}
		iwht(t, 0)
		for i := 0; i < 4; i++ {
			res[i*4+j] = t[i]
		}
	}
	addResidual(dst, stride, res[:], 4, 4, 0, flipUDType[txType], flipLRType[txType], bitDepth)
}

// addFlat adds the constant residual d to the w x h block with Clip1.
func addFlat(dst []uint16, stride, w, h int, d int64, bitDepth int) {
	if d == 0 {
		return
	}
	maxv := int64(1)<<bitDepth - 1
	for i := 0; i < h; i++ {
		row := dst[i*stride : i*stride+w]
		for j, p := range row {
			row[j] = uint16(min(max(int64(p)+d, 0), maxv))
		}
	}
}

// addResidual is step 3 of spec section 7.12.3: add Residual to the frame
// with the flips and Clip1. res holds the column transform outputs before
// the final Round2( T[ i ], colShift ) of 7.13.3, which is applied here.
func addResidual(dst []uint16, stride int, res []int32, w, h int, colShift uint, flipUD, flipLR bool, bitDepth int) {
	maxv := int32(1)<<bitDepth - 1
	rnd := int32(1) << colShift >> 1
	for i := 0; i < h; i++ {
		yy := i
		if flipUD {
			yy = h - 1 - i
		}
		row := dst[yy*stride : yy*stride+w]
		r := res[i*w : i*w+w]
		if flipLR {
			for j, v := range r {
				p := &row[w-1-j]
				*p = uint16(min(max(int32(*p)+(v+rnd)>>(colShift&31), 0), maxv))
			}
		} else {
			r = r[:len(row)]
			for j, v := range r {
				row[j] = uint16(min(max(int32(row[j])+(v+rnd)>>(colShift&31), 0), maxv))
			}
		}
	}
}
