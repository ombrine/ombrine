package itx

import (
	"math/rand"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

func flatBlock(w, h int, v uint16) []uint16 {
	b := make([]uint16, w*h)
	for i := range b {
		b[i] = v
	}
	return b
}

// TestDCOnlyFlat checks that a DC-only DCT_DCT block adds the constant the
// spec formula predicts to every sample, and that the DC fast path (eob 1)
// and the general path agree.
func TestDCOnlyFlat(t *testing.T) {
	var s Scratch
	for txSz := 0; txSz < TX_SIZES_ALL; txSz++ {
		lw, lh := Tx_Width_Log2[txSz], Tx_Height_Log2[txSz]
		w, h := 1<<lw, 1<<lh
		tw, th := min(32, w), min(32, h)
		for _, bd := range []int{8, 10, 12} {
			for _, dc := range []int32{1, -1, 7, -13, 100, -250, 1000, -3000} {
				d := int64(dc) * int64(dqDenom(txSz)) // Quant so that Dequant = dc
				quant := make([]int32, tw*th)
				quant[0] = int32(d)
				// Expected residual, following 7.13.3 for a DC-only input.
				e := int64(dc)
				if lw-lh == 1 || lh-lw == 1 {
					e = refRound2(e*2896, 12)
				}
				e = refRound2(e*2896, 12)
				e = refRound2(e, Transform_Row_Shift[txSz])
				e = refRound2(e*2896, 12)
				e = refRound2(e, 4)
				base := int64(1) << (bd - 1)
				want := uint16(refClip3(0, int64(1)<<bd-1, base+e))

				fast := flatBlock(w, h, uint16(base))
				s.Reconstruct(fast, w, quant, txSz, DCT_DCT, 1, 1, nil, false, bd, 1)
				quant[0] = int32(d)
				slow := flatBlock(w, h, uint16(base))
				s.Reconstruct(slow, w, quant, txSz, DCT_DCT, 1, 1, nil, false, bd, tw*th)
				for i := range fast {
					if fast[i] != want || slow[i] != want {
						t.Fatalf("txSz %d bd %d dc %d: sample %d fast %d general %d, want %d", txSz, bd, dc, i, fast[i], slow[i], want)
					}
				}
			}
		}
	}
}

// TestIdentityImpulse checks that IDTX maps a single coefficient to a single
// residual sample at the same position, scaled as in 7.13.2.11-14.
func TestIdentityImpulse(t *testing.T) {
	var s Scratch
	scale := func(v int64, n int) int64 {
		switch n {
		case 2:
			return refRound2(v*5793, 12)
		case 3:
			return v * 2
		case 4:
			return refRound2(v*11586, 12)
		}
		return v * 4
	}
	rng := rand.New(rand.NewSource(3))
	for txSz := 0; txSz < TX_SIZES_ALL; txSz++ {
		lw, lh := Tx_Width_Log2[txSz], Tx_Height_Log2[txSz]
		if lw > 5 || lh > 5 {
			continue
		}
		w, h := 1<<lw, 1<<lh
		for it := 0; it < 50; it++ {
			i, j := rng.Intn(h), rng.Intn(w)
			v := int64(rng.Intn(2001) - 1000)
			quant := make([]int32, w*h)
			quant[i*w+j] = int32(v * int64(dqDenom(txSz)))
			e := v
			if lw-lh == 1 || lh-lw == 1 {
				e = refRound2(e*2896, 12)
			}
			e = refRound2(scale(e, lw), Transform_Row_Shift[txSz])
			e = refRound2(scale(e, lh), 4)
			dst := flatBlock(w, h, 2048)
			s.Reconstruct(dst, w, quant, txSz, IDTX, 1, 1, nil, false, 12, w*h)
			for p := range dst {
				want := uint16(2048)
				if p == i*w+j {
					want = uint16(2048 + e)
				}
				if dst[p] != want {
					t.Fatalf("txSz %d impulse at (%d,%d)=%d: sample %d is %d, want %d", txSz, i, j, v, p, dst[p], want)
				}
			}
		}
	}
}

// fwht4x4 is the forward Walsh-Hadamard transform of the AV1 reference
// encoder (lossless mode), including its unit quantisation factor of 4;
// out is in row-major coefficient order.
func fwht4x4(in *[16]int32) (out [16]int32) {
	var tmp [16]int32
	for c := 0; c < 4; c++ { // columns
		a, b, cc, d := in[0*4+c], in[1*4+c], in[2*4+c], in[3*4+c]
		a += b
		d -= cc
		e := (a - d) >> 1
		b = e - b
		cc = e - cc
		a -= cc
		d += b
		tmp[0*4+c], tmp[1*4+c], tmp[2*4+c], tmp[3*4+c] = a, cc, d, b
	}
	for r := 0; r < 4; r++ { // rows
		a, b, cc, d := tmp[r*4+0], tmp[r*4+1], tmp[r*4+2], tmp[r*4+3]
		a += b
		d -= cc
		e := (a - d) >> 1
		b = e - b
		cc = e - cc
		a -= cc
		d += b
		out[r*4+0], out[r*4+1], out[r*4+2], out[r*4+3] = a*4, cc*4, d*4, b*4
	}
	return out
}

// TestWHTRoundTrip checks lossless reconstruction: forward WHT then
// Reconstruct (quantizer 4, as for qindex 0) restores the residual exactly.
func TestWHTRoundTrip(t *testing.T) {
	var s Scratch
	rng := rand.New(rand.NewSource(4))
	for it := 0; it < 5000; it++ {
		bd := []int{8, 10, 12}[it%3]
		maxv := 1<<bd - 1
		var src, pred [16]int32
		var resid [16]int32
		for i := range resid {
			src[i] = int32(rng.Intn(maxv + 1))
			pred[i] = int32(rng.Intn(maxv + 1))
			resid[i] = src[i] - pred[i]
		}
		coef := fwht4x4(&resid)
		quant := make([]int32, 16)
		for i, c := range coef {
			if c%4 != 0 {
				t.Fatalf("coefficient %d not a multiple of 4", c)
			}
			quant[i] = c / 4
		}
		dst := make([]uint16, 16)
		for i := range dst {
			dst[i] = uint16(pred[i])
		}
		s.Reconstruct(dst, 4, quant, TX_4X4, DCT_DCT, 4, 4, nil, true, bd, 16)
		for i := range dst {
			if int32(dst[i]) != src[i] {
				t.Fatalf("iteration %d: sample %d = %d, want %d", it, i, dst[i], src[i])
			}
		}
	}
}

// residualOf reconstructs onto a mid-grey 12-bit block and returns the
// residual (no clipping occurs for the magnitudes used).
func residualOf(s *Scratch, quant []int32, txSz, txType int) []int32 {
	w, h := 1<<Tx_Width_Log2[txSz], 1<<Tx_Height_Log2[txSz]
	dst := flatBlock(w, h, 2048)
	q := append([]int32(nil), quant...)
	s.Reconstruct(dst, w, q, txSz, txType, 1, 1, nil, false, 12, len(q))
	r := make([]int32, len(dst))
	for i, v := range dst {
		r[i] = int32(v) - 2048
	}
	return r
}

// TestLinearity is a sanity check: doubling the coefficients doubles the
// residual up to rounding.
func TestLinearity(t *testing.T) {
	var s Scratch
	rng := rand.New(rand.NewSource(5))
	for txSz := 0; txSz < TX_SIZES_ALL; txSz++ {
		w, h := 1<<Tx_Width_Log2[txSz], 1<<Tx_Height_Log2[txSz]
		tw, th := min(32, w), min(32, h)
		for _, txType := range []int{DCT_DCT, ADST_ADST, IDTX, H_DCT, V_ADST} {
			if !refDefined(txSz, txType) {
				continue
			}
			quant := make([]int32, tw*th)
			for i := range quant {
				if rng.Intn(4) == 0 {
					quant[i] = int32(rng.Intn(161) - 80)
				}
			}
			r1 := residualOf(&s, quant, txSz, txType)
			for i := range quant {
				quant[i] *= 2
			}
			r2 := residualOf(&s, quant, txSz, txType)
			for i := range r1 {
				if d := r2[i] - 2*r1[i]; d < -3 || d > 3 {
					t.Fatalf("txSz %d txType %d: sample %d: R(2c) = %d, 2R(c) = %d", txSz, txType, i, r2[i], 2*r1[i])
				}
			}
		}
	}
}

// TestFlips checks that each FLIPADST type equals its ADST counterpart with
// the residual mirrored.
func TestFlips(t *testing.T) {
	var s Scratch
	rng := rand.New(rand.NewSource(6))
	pairs := []struct{ flip, base int }{
		{FLIPADST_DCT, ADST_DCT}, {DCT_FLIPADST, DCT_ADST}, {FLIPADST_FLIPADST, ADST_ADST},
		{ADST_FLIPADST, ADST_ADST}, {FLIPADST_ADST, ADST_ADST}, {V_FLIPADST, V_ADST}, {H_FLIPADST, H_ADST},
	}
	for txSz := 0; txSz < TX_SIZES_ALL; txSz++ {
		w, h := 1<<Tx_Width_Log2[txSz], 1<<Tx_Height_Log2[txSz]
		for _, p := range pairs {
			if !refDefined(txSz, p.flip) {
				continue
			}
			ud := refIn(p.flip, FLIPADST_DCT, FLIPADST_ADST, V_FLIPADST, FLIPADST_FLIPADST)
			lr := refIn(p.flip, DCT_FLIPADST, ADST_FLIPADST, H_FLIPADST, FLIPADST_FLIPADST)
			quant := make([]int32, w*h)
			for i := range quant {
				if rng.Intn(3) == 0 {
					quant[i] = int32(rng.Intn(201) - 100)
				}
			}
			rf := residualOf(&s, quant, txSz, p.flip)
			rb := residualOf(&s, quant, txSz, p.base)
			for i := 0; i < h; i++ {
				for j := 0; j < w; j++ {
					ii, jj := i, j
					if ud {
						ii = h - 1 - i
					}
					if lr {
						jj = w - 1 - j
					}
					if rf[ii*w+jj] != rb[i*w+j] {
						t.Fatalf("txSz %d type %d vs %d: (%d,%d) mismatch", txSz, p.flip, p.base, i, j)
					}
				}
			}
		}
	}
}

// TestRobustness feeds invalid parameters; Reconstruct must not panic and
// must clear the coefficients it was given whenever the size is valid.
func TestRobustness(t *testing.T) {
	var s Scratch
	rng := rand.New(rand.NewSource(7))
	for it := 0; it < 20000; it++ {
		txSz := rng.Intn(TX_SIZES_ALL+4) - 2
		txType := rng.Intn(TX_TYPES+4) - 2
		bd := rng.Intn(20) - 2
		n := rng.Intn(1100)
		quant := make([]int32, n)
		for i := range quant {
			if rng.Intn(4) == 0 {
				quant[i] = int32(rng.Uint32())
			}
		}
		stride := rng.Intn(80) - 4
		dst := make([]uint16, rng.Intn(70*70))
		for i := range dst {
			dst[i] = uint16(rng.Uint32())
		}
		var qm []uint8
		if rng.Intn(2) == 0 {
			qm = make([]uint8, rng.Intn(1100))
			rng.Read(qm)
		}
		dcQ, acQ := int(rng.Int31())-1<<30, int(rng.Int31())
		eob := rng.Intn(1100) - 2
		s.Reconstruct(dst, stride, quant, txSz, txType, dcQ, acQ, qm, rng.Intn(4) == 0, bd, eob)
		if txSz >= 0 && txSz < TX_SIZES_ALL {
			w, h := 1<<Tx_Width_Log2[txSz], 1<<Tx_Height_Log2[txSz]
			lim := min(n, min(32, w)*min(32, h))
			if eob == 1 && n >= lim {
				lim = min(n, 1) // eob 1 only promises to clear quant[0]
			}
			for i, q := range quant[:lim] {
				if q != 0 {
					t.Fatalf("txSz %d n %d eob %d: quant[%d] = %d left", txSz, n, eob, i, q)
				}
			}
		}
	}
}

// FuzzReconstruct compares Reconstruct with the spec transcription on
// arbitrary coefficients and parameters.
func FuzzReconstruct(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1, 2, 3, 4, 5, 6, 7})
	f.Add([]byte{3, 9, 2, 0xff, 0x7f, 0, 0x80, 1, 2})
	f.Add([]byte{4, 0, 1, 9, 9, 9, 9, 9, 9, 9, 9})
	var s Scratch
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 4 {
			return
		}
		txSz := int(data[0]) % TX_SIZES_ALL
		txType := int(data[1]) % TX_TYPES
		bd := []int{8, 10, 12}[int(data[2])%3]
		lossless := data[2]&0x80 != 0 && txSz == TX_4X4
		useQM := data[3]&1 != 0 && txType < IDTX
		data = data[4:]
		if !lossless && !refDefined(txSz, txType) {
			return
		}
		w, h := 1<<Tx_Width_Log2[txSz], 1<<Tx_Height_Log2[txSz]
		tw, th := min(32, w), min(32, h)
		quant := make([]int32, tw*th)
		for k := 0; k+4 <= len(data); k += 4 {
			pos := int(data[k]) | int(data[k+1])<<8
			v := int32(int8(data[k+2]))<<int(data[k+3]%24) | int32(data[k+3]>>5)
			quant[pos%len(quant)] = v
		}
		var qm []uint8
		if useQM {
			qm = Quantizer_Matrix[len(data)%15][len(data)/15%2][Qm_Offset[txSz]:]
		}
		dst := make([]uint16, w*h)
		for i := range dst {
			dst[i] = uint16((i * 37) & (1<<bd - 1))
		}
		want := append([]uint16(nil), dst...)
		refReconstruct(want, w, quant, txSz, txType, 300, 400, qm, lossless, bd)
		s.Reconstruct(dst, w, quant, txSz, txType, 300, 400, qm, lossless, bd, len(quant))
		for i := range dst {
			if dst[i] != want[i] {
				t.Fatalf("txSz %d txType %d bd %d: sample %d = %d, spec %d", txSz, txType, bd, i, dst[i], want[i])
			}
		}
		for i, q := range quant {
			if q != 0 {
				t.Fatalf("quant[%d] not cleared", i)
			}
		}
	})
}

// TestReconstructNZMatchesFull checks that bounding the coefficient scan by
// the non-zero region (ReconstructNZ) changes nothing.
func TestReconstructNZMatchesFull(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	for iter := 0; iter < 3000; iter++ {
		txSz := rng.Intn(TX_SIZES_ALL)
		txType := rng.Intn(TX_TYPES)
		w, h := 1<<Tx_Width_Log2[txSz], 1<<Tx_Height_Log2[txSz]
		tw, th := min(32, w), min(32, h)
		rows, cols := 1+rng.Intn(th), 1+rng.Intn(tw)
		q := make([]int32, tw*th)
		for n := rng.Intn(rows*cols + 1); n > 0; n-- {
			q[rng.Intn(rows)*tw+rng.Intn(cols)] = int32(rng.Intn(2001) - 1000)
		}
		bd := []int{8, 10, 12}[rng.Intn(3)]
		dst := make([]uint16, 64*64)
		for i := range dst {
			dst[i] = uint16(rng.Intn(1 << bd))
		}
		dst2 := append([]uint16(nil), dst...)
		q2 := append([]int32(nil), q...)
		var s1, s2 Scratch
		s1.Reconstruct(dst, 64, q, txSz, txType, 40, 52, nil, false, bd, tw*th)
		s2.ReconstructNZ(dst2, 64, q2, txSz, txType, 40, 52, nil, false, bd, tw*th, rows, cols)
		for i := range dst {
			if dst[i] != dst2[i] {
				t.Fatalf("iter %d (txSz %d type %d, %dx%d nz): sample %d: %d vs %d", iter, txSz, txType, rows, cols, i, dst[i], dst2[i])
			}
		}
		for i := range q2 {
			if q2[i] != 0 {
				t.Fatalf("iter %d: quant[%d] not cleared", iter, i)
			}
		}
	}
}
