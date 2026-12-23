package itx

import (
	"math/rand"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// This file holds a direct, unoptimised transcription of spec sections
// 7.12.3 and 7.13 (array T, B(), H(), brev(), the permutation processes and
// the 2D process), used as the reference for the optimised code.

const refSinpi19, refSinpi29, refSinpi39, refSinpi49 = 1321, 2482, 3344, 3803

func refRound2(x int64, n int) int64 {
	if n == 0 {
		return x
	}
	return (x + (int64(1) << (n - 1))) >> n
}

func refClip3(lo, hi, x int64) int64 {
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}

func refCos128(angle int) int64 {
	a := angle & 255
	switch {
	case a <= 64:
		return int64(Cos128_Lookup[a])
	case a <= 128:
		return -int64(Cos128_Lookup[128-a])
	case a <= 192:
		return -int64(Cos128_Lookup[a-128])
	default:
		return int64(Cos128_Lookup[256-a])
	}
}

func refSin128(angle int) int64 { return refCos128(angle - 64) }

func refBrev(numBits, x int) int {
	t := 0
	for i := 0; i < numBits; i++ {
		bit := (x >> i) & 1
		t += bit << (numBits - 1 - i)
	}
	return t
}

type refT struct {
	T [64]int64
	r int
}

func (x *refT) B(a, b, angle, flip int) {
	u := x.T[a]*refCos128(angle) - x.T[b]*refSin128(angle)
	v := x.T[a]*refSin128(angle) + x.T[b]*refCos128(angle)
	x.T[a] = refRound2(u, 12)
	x.T[b] = refRound2(v, 12)
	if flip == 1 {
		x.T[a], x.T[b] = x.T[b], x.T[a]
	}
}

func (x *refT) H(a, b, flip int) {
	if flip == 1 {
		a, b = b, a
	}
	u, v := x.T[a], x.T[b]
	lo, hi := -(int64(1) << (x.r - 1)), (int64(1)<<(x.r-1))-1
	x.T[a] = refClip3(lo, hi, u+v)
	x.T[b] = refClip3(lo, hi, u-v)
}

func (x *refT) dctPerm(n int) {
	c := x.T
	for i := 0; i < 1<<n; i++ {
		x.T[i] = c[refBrev(n, i)]
	}
}

func (x *refT) dct(n int) {
	x.dctPerm(n)
	if n == 6 {
		for i := 0; i < 16; i++ {
			x.B(32+i, 63-i, 63-4*refBrev(4, i), 0)
		}
	}
	if n >= 5 {
		for i := 0; i < 8; i++ {
			x.B(16+i, 31-i, 6+(refBrev(3, 7-i)<<3), 0)
		}
	}
	if n == 6 {
		for i := 0; i < 16; i++ {
			x.H(32+i*2, 33+i*2, i&1)
		}
	}
	if n >= 4 {
		for i := 0; i < 4; i++ {
			x.B(8+i, 15-i, 12+(refBrev(2, 3-i)<<4), 0)
		}
	}
	if n >= 5 {
		for i := 0; i < 8; i++ {
			x.H(16+2*i, 17+2*i, i&1)
		}
	}
	if n == 6 {
		for i := 0; i < 4; i++ {
			for j := 0; j < 2; j++ {
				x.B(62-i*4-j, 33+i*4+j, 60-16*refBrev(2, i)+64*j, 1)
			}
		}
	}
	if n >= 3 {
		for i := 0; i < 2; i++ {
			x.B(4+i, 7-i, 56-32*i, 0)
		}
	}
	if n >= 4 {
		for i := 0; i < 4; i++ {
			x.H(8+2*i, 9+2*i, i&1)
		}
	}
	if n >= 5 {
		for i := 0; i < 2; i++ {
			for j := 0; j < 2; j++ {
				x.B(30-4*i-j, 17+4*i+j, 24+(j<<6)+((1-i)<<5), 1)
			}
		}
	}
	if n == 6 {
		for i := 0; i < 8; i++ {
			for j := 0; j < 2; j++ {
				x.H(32+i*4+j, 35+i*4-j, i&1)
			}
		}
	}
	for i := 0; i < 2; i++ {
		x.B(2*i, 2*i+1, 32+16*i, 1-i)
	}
	if n >= 3 {
		for i := 0; i < 2; i++ {
			x.H(4+2*i, 5+2*i, i)
		}
	}
	if n >= 4 {
		for i := 0; i < 2; i++ {
			x.B(14-i, 9+i, 48+64*i, 1)
		}
	}
	if n >= 5 {
		for i := 0; i < 4; i++ {
			for j := 0; j < 2; j++ {
				x.H(16+4*i+j, 19+4*i-j, i&1)
			}
		}
	}
	if n == 6 {
		for i := 0; i < 2; i++ {
			for j := 0; j < 4; j++ {
				x.B(61-i*8-j, 34+i*8+j, 56-i*32+(j>>1)*64, 1)
			}
		}
	}
	for i := 0; i < 2; i++ {
		x.H(i, 3-i, 0)
	}
	if n >= 3 {
		x.B(6, 5, 32, 1)
	}
	if n >= 4 {
		for i := 0; i < 2; i++ {
			for j := 0; j < 2; j++ {
				x.H(8+4*i+j, 11+4*i-j, i)
			}
		}
	}
	if n >= 5 {
		for i := 0; i < 4; i++ {
			x.B(29-i, 18+i, 48+(i>>1)*64, 1)
		}
	}
	if n == 6 {
		for i := 0; i < 4; i++ {
			for j := 0; j < 4; j++ {
				x.H(32+8*i+j, 39+8*i-j, i&1)
			}
		}
	}
	if n >= 3 {
		for i := 0; i < 4; i++ {
			x.H(i, 7-i, 0)
		}
	}
	if n >= 4 {
		for i := 0; i < 2; i++ {
			x.B(13-i, 10+i, 32, 1)
		}
	}
	if n >= 5 {
		for i := 0; i < 2; i++ {
			for j := 0; j < 4; j++ {
				x.H(16+i*8+j, 23+i*8-j, i)
			}
		}
	}
	if n == 6 {
		for i := 0; i < 8; i++ {
			angle := 112
			if i < 4 {
				angle = 48
			}
			x.B(59-i, 36+i, angle, 1)
		}
	}
	if n >= 4 {
		for i := 0; i < 8; i++ {
			x.H(i, 15-i, 0)
		}
	}
	if n >= 5 {
		for i := 0; i < 4; i++ {
			x.B(27-i, 20+i, 32, 1)
		}
	}
	if n == 6 {
		for i := 0; i < 8; i++ {
			x.H(32+i, 47-i, 0)
			x.H(48+i, 63-i, 1)
		}
	}
	if n >= 5 {
		for i := 0; i < 16; i++ {
			x.H(i, 31-i, 0)
		}
	}
	if n == 6 {
		for i := 0; i < 8; i++ {
			x.B(55-i, 40+i, 32, 1)
		}
	}
	if n == 6 {
		for i := 0; i < 32; i++ {
			x.H(i, 63-i, 0)
		}
	}
}

func (x *refT) adstInPerm(n int) {
	n0 := 1 << n
	c := x.T
	for i := 0; i < n0; i++ {
		idx := n0 - i - 1
		if i&1 != 0 {
			idx = i - 1
		}
		x.T[i] = c[idx]
	}
}

func (x *refT) adstOutPerm(n int) {
	n0 := 1 << n
	c := x.T
	for i := 0; i < n0; i++ {
		a := (i >> 3) & 1
		b := ((i >> 2) & 1) ^ ((i >> 3) & 1)
		cc := ((i >> 1) & 1) ^ ((i >> 2) & 1)
		d := (i & 1) ^ ((i >> 1) & 1)
		idx := ((d << 3) | (cc << 2) | (b << 1) | a) >> (4 - n)
		if i&1 != 0 {
			x.T[i] = -c[idx]
		} else {
			x.T[i] = c[idx]
		}
	}
}

func (x *refT) adst4() {
	T := &x.T
	var s [7]int64
	var y [4]int64
	s[0] = refSinpi19 * T[0]
	s[1] = refSinpi29 * T[0]
	s[2] = refSinpi39 * T[1]
	s[3] = refSinpi49 * T[2]
	s[4] = refSinpi19 * T[2]
	s[5] = refSinpi29 * T[3]
	s[6] = refSinpi49 * T[3]
	a7 := T[0] - T[2]
	b7 := a7 + T[3]
	s[0] = s[0] + s[3]
	s[1] = s[1] - s[4]
	s[3] = s[2]
	s[2] = refSinpi39 * b7
	s[0] = s[0] + s[5]
	s[1] = s[1] - s[6]
	y[0] = s[0] + s[3]
	y[1] = s[1] + s[3]
	y[2] = s[2]
	y[3] = s[0] + s[1]
	y[3] = y[3] - s[3]
	for i := 0; i < 4; i++ {
		T[i] = refRound2(y[i], 12)
	}
}

func (x *refT) adst8() {
	x.adstInPerm(3)
	for i := 0; i < 4; i++ {
		x.B(2*i, 2*i+1, 60-16*i, 1)
	}
	for i := 0; i < 4; i++ {
		x.H(i, 4+i, 0)
	}
	for i := 0; i < 2; i++ {
		x.B(4+3*i, 5+i, 48-32*i, 1)
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			x.H(4*j+i, 2+4*j+i, 0)
		}
	}
	for i := 0; i < 2; i++ {
		x.B(2+4*i, 3+4*i, 32, 1)
	}
	x.adstOutPerm(3)
}

func (x *refT) adst16() {
	x.adstInPerm(4)
	for i := 0; i < 8; i++ {
		x.B(2*i, 2*i+1, 62-8*i, 1)
	}
	for i := 0; i < 8; i++ {
		x.H(i, 8+i, 0)
	}
	for i := 0; i < 2; i++ {
		x.B(8+2*i, 9+2*i, 56-32*i, 1)
		x.B(13+2*i, 12+2*i, 8+32*i, 1)
	}
	for i := 0; i < 4; i++ {
		for j := 0; j < 2; j++ {
			x.H(8*j+i, 4+8*j+i, 0)
		}
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; j++ {
			x.B(4+8*j+3*i, 5+8*j+i, 48-32*i, 1)
		}
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 4; j++ {
			x.H(4*j+i, 2+4*j+i, 0)
		}
	}
	for i := 0; i < 4; i++ {
		x.B(2+4*i, 3+4*i, 32, 1)
	}
	x.adstOutPerm(4)
}

func (x *refT) adst(n int) {
	switch n {
	case 2:
		x.adst4()
	case 3:
		x.adst8()
	default:
		x.adst16()
	}
}

func (x *refT) wht(shift int) {
	T := &x.T
	a := T[0] >> shift
	c := T[1] >> shift
	d := T[2] >> shift
	b := T[3] >> shift
	a += c
	d -= b
	e := (a - d) >> 1
	b = e - b
	c = e - c
	a -= b
	d += c
	T[0], T[1], T[2], T[3] = a, b, c, d
}

func (x *refT) identity(n int) {
	for i := 0; i < 1<<n; i++ {
		switch n {
		case 2:
			x.T[i] = refRound2(x.T[i]*5793, 12)
		case 3:
			x.T[i] = x.T[i] * 2
		case 4:
			x.T[i] = refRound2(x.T[i]*11586, 12)
		default:
			x.T[i] = x.T[i] * 4
		}
	}
}

func refIn(t int, list ...int) bool {
	for _, v := range list {
		if t == v {
			return true
		}
	}
	return false
}

// refDefined reports whether the spec defines the 2D transform (ADST only up
// to 16, identity up to 32).
func refDefined(txSz, txType int) bool {
	lw, lh := Tx_Width_Log2[txSz], Tx_Height_Log2[txSz]
	rowADST := refIn(txType, DCT_ADST, ADST_ADST, DCT_FLIPADST, FLIPADST_FLIPADST, ADST_FLIPADST, FLIPADST_ADST, H_ADST, H_FLIPADST)
	rowID := refIn(txType, IDTX, V_DCT, V_ADST, V_FLIPADST)
	colADST := refIn(txType, ADST_DCT, ADST_ADST, FLIPADST_DCT, FLIPADST_FLIPADST, ADST_FLIPADST, FLIPADST_ADST, V_ADST, V_FLIPADST)
	colID := refIn(txType, IDTX, H_DCT, H_ADST, H_FLIPADST)
	if (rowADST && lw > 4) || (rowID && lw > 5) || (colADST && lh > 4) || (colID && lh > 5) {
		return false
	}
	return true
}

// refReconstruct is spec section 7.12.3 followed by 7.13.3, verbatim.
func refReconstruct(dst []uint16, stride int, quant []int32, txSz, txType, dcQ, acQ int, qm []uint8,
	lossless bool, bitDepth int) {
	dqDenom := int64(1)
	if refIn(txSz, TX_32X32, TX_16X32, TX_32X16, TX_16X64, TX_64X16) {
		dqDenom = 2
	} else if refIn(txSz, TX_64X64, TX_32X64, TX_64X32) {
		dqDenom = 4
	}
	log2W, log2H := Tx_Width_Log2[txSz], Tx_Height_Log2[txSz]
	w, h := 1<<log2W, 1<<log2H
	tw, th := min(32, w), min(32, h)
	flipUD := refIn(txType, FLIPADST_DCT, FLIPADST_ADST, V_FLIPADST, FLIPADST_FLIPADST)
	flipLR := refIn(txType, DCT_FLIPADST, ADST_FLIPADST, H_FLIPADST, FLIPADST_FLIPADST)
	var Dequant [64][64]int64
	for i := 0; i < th; i++ {
		for j := 0; j < tw; j++ {
			q := int64(acQ)
			if i == 0 && j == 0 {
				q = int64(dcQ)
			}
			q2 := q
			if qm != nil {
				q2 = refRound2(q*int64(qm[i*tw+j]), 5)
			}
			dq := int64(quant[i*tw+j]) * q2
			sign := int64(1)
			abs := dq
			if dq < 0 {
				sign, abs = -1, -dq
			}
			dq2 := sign * (abs & 0xFFFFFF) / dqDenom
			Dequant[i][j] = refClip3(-(int64(1) << (7 + bitDepth)), (int64(1)<<(7+bitDepth))-1, dq2)
		}
	}

	rowShift := Transform_Row_Shift[txSz]
	colShift := 4
	if lossless {
		rowShift, colShift = 0, 0
	}
	rowClampRange := bitDepth + 8
	colClampRange := max(bitDepth+6, 16)
	var Residual [64][64]int64
	var x refT
	for i := 0; i < h; i++ {
		for j := 0; j < w; j++ {
			if i < 32 && j < 32 {
				x.T[j] = Dequant[i][j]
			} else {
				x.T[j] = 0
			}
		}
		if log2W-log2H == 1 || log2H-log2W == 1 {
			for j := 0; j < w; j++ {
				x.T[j] = refRound2(x.T[j]*2896, 12)
			}
		}
		x.r = rowClampRange
		switch {
		case lossless:
			x.wht(2)
		case refIn(txType, DCT_DCT, ADST_DCT, FLIPADST_DCT, H_DCT):
			x.dct(log2W)
		case refIn(txType, DCT_ADST, ADST_ADST, DCT_FLIPADST, FLIPADST_FLIPADST, ADST_FLIPADST, FLIPADST_ADST, H_ADST, H_FLIPADST):
			x.adst(log2W)
		default:
			x.identity(log2W)
		}
		for j := 0; j < w; j++ {
			Residual[i][j] = refRound2(x.T[j], rowShift)
		}
	}
	cLo, cHi := -(int64(1) << (colClampRange - 1)), (int64(1)<<(colClampRange-1))-1
	for i := 0; i < h; i++ {
		for j := 0; j < w; j++ {
			Residual[i][j] = refClip3(cLo, cHi, Residual[i][j])
		}
	}
	for j := 0; j < w; j++ {
		for i := 0; i < h; i++ {
			x.T[i] = Residual[i][j]
		}
		x.r = colClampRange
		switch {
		case lossless:
			x.wht(0)
		case refIn(txType, DCT_DCT, DCT_ADST, DCT_FLIPADST, V_DCT):
			x.dct(log2H)
		case refIn(txType, ADST_DCT, ADST_ADST, FLIPADST_DCT, FLIPADST_FLIPADST, ADST_FLIPADST, FLIPADST_ADST, V_ADST, V_FLIPADST):
			x.adst(log2H)
		default:
			x.identity(log2H)
		}
		for i := 0; i < h; i++ {
			Residual[i][j] = refRound2(x.T[i], colShift)
		}
	}
	maxv := int64(1)<<bitDepth - 1
	for i := 0; i < h; i++ {
		for j := 0; j < w; j++ {
			xx, yy := j, i
			if flipLR {
				xx = w - j - 1
			}
			if flipUD {
				yy = h - i - 1
			}
			p := &dst[yy*stride+xx]
			*p = uint16(refClip3(0, maxv, int64(*p)+Residual[i][j]))
		}
	}
}

// randomQuant fills a Quant array in one of several patterns, including
// values far outside the conformant range.
func randomQuant(rng *rand.Rand, n, tw int, pattern int) []int32 {
	q := make([]int32, n)
	switch pattern {
	case 0: // DC only
		q[0] = int32(rng.Intn(4001) - 2000)
	case 1: // a few low-frequency coefficients
		for k := 0; k < 1+rng.Intn(6); k++ {
			i, j := rng.Intn(min(4, n/tw)), rng.Intn(min(4, tw))
			q[i*tw+j] = int32(rng.Intn(801) - 400)
		}
	case 2: // dense, moderate
		for i := range q {
			if rng.Intn(3) == 0 {
				q[i] = int32(rng.Intn(201) - 100)
			}
		}
	case 3: // sparse, anywhere, large
		for k := 0; k < 1+rng.Intn(8); k++ {
			q[rng.Intn(n)] = int32(rng.Intn(1<<17) - 1<<16)
		}
	default: // arbitrary int32 values (non-conformant)
		for i := range q {
			if rng.Intn(2) == 0 {
				q[i] = int32(rng.Uint32())
			}
		}
	}
	return q
}

// TestMatchesSpecTranscription compares Reconstruct with refReconstruct on
// random inputs for every transform size, type, bit depth, with and without
// a quantizer matrix, including non-conformant coefficient values.
func TestMatchesSpecTranscription(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	var s Scratch
	iters := 6
	if testing.Short() {
		iters = 2
	}
	for txSz := 0; txSz < TX_SIZES_ALL; txSz++ {
		w, h := 1<<Tx_Width_Log2[txSz], 1<<Tx_Height_Log2[txSz]
		tw, th := min(32, w), min(32, h)
		for txType := 0; txType < TX_TYPES; txType++ {
			if !refDefined(txSz, txType) {
				continue
			}
			for _, bd := range []int{8, 10, 12} {
				for it := 0; it < iters; it++ {
					for pattern := 0; pattern < 5; pattern++ {
						quant := randomQuant(rng, tw*th, tw, pattern)
						dcQ, acQ := 4+rng.Intn(1300), 4+rng.Intn(1800)
						if bd == 12 {
							dcQ, acQ = 4+rng.Intn(21000), 4+rng.Intn(29000)
						}
						var qm []uint8
						if rng.Intn(3) == 0 && txType < IDTX {
							lvl := rng.Intn(15)
							qm = Quantizer_Matrix[lvl][rng.Intn(2)][Qm_Offset[txSz]:]
						}
						stride := w + rng.Intn(5)
						dst := make([]uint16, (h-1)*stride+w)
						maxv := 1<<bd - 1
						for i := range dst {
							dst[i] = uint16(rng.Intn(maxv + 1))
						}
						want := append([]uint16(nil), dst...)
						refReconstruct(want, stride, quant, txSz, txType, dcQ, acQ, qm, false, bd)
						eob := tw * th
						if pattern == 0 {
							eob = 1
						}
						s.Reconstruct(dst, stride, quant, txSz, txType, dcQ, acQ, qm, false, bd, eob)
						for i := range dst {
							if dst[i] != want[i] {
								t.Fatalf("txSz %d txType %d bd %d pattern %d: sample %d (row %d col %d) = %d, spec %d",
									txSz, txType, bd, pattern, i, i/stride, i%stride, dst[i], want[i])
							}
						}
						for i, q := range quant {
							if q != 0 {
								t.Fatalf("txSz %d txType %d: quant[%d] = %d after Reconstruct", txSz, txType, i, q)
							}
						}
					}
				}
			}
		}
	}
}

// TestLosslessMatchesSpec checks the WHT path against the transcription.
func TestLosslessMatchesSpec(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	var s Scratch
	for it := 0; it < 2000; it++ {
		bd := []int{8, 10, 12}[it%3]
		quant := randomQuant(rng, 16, 4, it%5)
		txType := rng.Intn(TX_TYPES)
		dst := make([]uint16, 16)
		for i := range dst {
			dst[i] = uint16(rng.Intn(1 << bd))
		}
		want := append([]uint16(nil), dst...)
		refReconstruct(want, 4, quant, TX_4X4, txType, 4, 4, nil, true, bd)
		eob := 16
		if it%5 == 0 {
			eob = 1
		}
		s.Reconstruct(dst, 4, quant, TX_4X4, txType, 4, 4, nil, true, bd, eob)
		for i := range dst {
			if dst[i] != want[i] {
				t.Fatalf("iteration %d: sample %d = %d, spec %d", it, i, dst[i], want[i])
			}
		}
	}
}
