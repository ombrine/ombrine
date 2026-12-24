//go:build goexperiment.simd && amd64

package mc

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// The AVX2 paths must be bit-identical to the scalar / SWAR code: each
// case runs Predict with useAVX2 off and on over the same inputs.

func withAVX2(on bool, f func()) {
	old := useAVX2
	useAVX2 = on
	defer func() { useAVX2 = old }()
	f()
}

// simdCase predicts one block both ways and reports whether the outputs
// match. vals bounds the reference samples (exclusive); for uint16 it may
// exceed the bit depth's maximum.
func simdCase[P Pixel](r *rand.Rand, w, h, mx, my, filter int, avg bool, bd int, vals int) (got, want []P) {
	stride := w + 16 + r.IntN(8)
	rows := h + 8
	ref := make([]P, stride*rows+r.IntN(4))
	dist := r.IntN(3)
	base := r.IntN(vals)
	for i := range ref {
		switch dist {
		case 0:
			ref[i] = P(r.IntN(vals))
		case 1:
			if r.IntN(2) == 0 {
				ref[i] = 0
			} else {
				ref[i] = P(vals - 1)
			}
		default:
			base = min(max(base+r.IntN(9)-4, 0), vals-1)
			ref[i] = P(base)
		}
	}
	dstStride := w + r.IntN(8)
	dst := make([]P, dstStride*h+r.IntN(4))
	maxV := 1<<bd - 1
	for i := range dst {
		dst[i] = P(r.IntN(maxV + 1))
	}
	refOff := 3*stride + 3
	want = slices.Clone(dst)
	got = slices.Clone(dst)
	withAVX2(false, func() { Predict(want, 0, dstStride, ref, refOff, stride, w, h, mx, my, filter, avg, bd) })
	withAVX2(true, func() { Predict(got, 0, dstStride, ref, refOff, stride, w, h, mx, my, filter, avg, bd) })
	return got, want
}

var simdWidths = []int{4, 8, 16, 24, 32, 40, 48, 64}
var simdHeights = []int{1, 2, 4, 8, 16, 32, 64, 3, 5}

func TestSIMDMatchesScalar8(t *testing.T) {
	if !useAVX2 {
		t.Skip("no AVX2")
	}
	r := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < 20000; i++ {
		w, h := simdWidths[r.IntN(len(simdWidths))], simdHeights[r.IntN(len(simdHeights))]
		mx, my, f, avg := r.IntN(16), r.IntN(16), r.IntN(4), r.IntN(2) == 0
		if r.IntN(4) == 0 {
			mx = 0
		}
		if r.IntN(4) == 0 {
			my = 0
		}
		got, want := simdCase[uint8](r, w, h, mx, my, f, avg, 8, 256)
		if !slices.Equal(got, want) {
			t.Fatalf("8-bit w=%d h=%d mx=%d my=%d filter=%d avg=%v: SIMD differs from scalar", w, h, mx, my, f, avg)
		}
	}
}

func TestSIMDMatchesScalar16(t *testing.T) {
	if !useAVX2 {
		t.Skip("no AVX2")
	}
	r := rand.New(rand.NewPCG(3, 4))
	for i := 0; i < 20000; i++ {
		w, h := simdWidths[r.IntN(len(simdWidths))], simdHeights[r.IntN(len(simdHeights))]
		mx, my, f, avg := r.IntN(16), r.IntN(16), r.IntN(4), r.IntN(2) == 0
		if r.IntN(4) == 0 {
			mx = 0
		}
		if r.IntN(4) == 0 {
			my = 0
		}
		bd := []int{8, 10, 12}[r.IntN(3)]
		vals := 1 << bd
		if r.IntN(8) == 0 {
			vals = 1 << 16 // out-of-range samples: must still match
		}
		got, want := simdCase[uint16](r, w, h, mx, my, f, avg, bd, vals)
		if !slices.Equal(got, want) {
			t.Fatalf("16-bit bd=%d vals=%d w=%d h=%d mx=%d my=%d filter=%d avg=%v: SIMD differs from scalar", bd, vals, w, h, mx, my, f, avg)
		}
	}
}

// TestSIMDExhaustivePhases covers every filter x phase pair on 16x8 and
// 8x4 blocks of extreme values (largest clipping).
func TestSIMDExhaustivePhases(t *testing.T) {
	if !useAVX2 {
		t.Skip("no AVX2")
	}
	r := rand.New(rand.NewPCG(5, 6))
	for f := 0; f < 4; f++ {
		for mx := 0; mx < 16; mx++ {
			for my := 0; my < 16; my++ {
				for _, w := range []int{4, 8, 16} {
					g8, w8 := simdCase[uint8](r, w, 8, mx, my, f, my&1 == 1, 8, 256)
					g16, w16 := simdCase[uint16](r, w, 8, mx, my, f, mx&1 == 1, 12, 4096)
					if !slices.Equal(g8, w8) || !slices.Equal(g16, w16) {
						t.Fatalf("filter=%d mx=%d my=%d w=%d: SIMD differs", f, mx, my, w)
					}
				}
			}
		}
	}
}

// TestSIMDTightBuffer: without slack after the block the SIMD path must
// decline (no out-of-range load) and the scalar result stands.
func TestSIMDTightBuffer(t *testing.T) {
	if !useAVX2 {
		t.Skip("no AVX2")
	}
	for _, w := range []int{4, 8, 16, 32} {
		h := 4
		stride := w + 7
		ref := make([]uint8, stride*(h+7))
		for i := range ref {
			ref[i] = uint8(i * 7)
		}
		want := make([]uint8, w*h)
		got := make([]uint8, w*h)
		withAVX2(false, func() { Predict(want, 0, w, ref, 3*stride+3, stride, w, h, 5, 9, 0, false, 8) })
		withAVX2(true, func() { Predict(got, 0, w, ref, 3*stride+3, stride, w, h, 5, 9, 0, false, 8) })
		if !slices.Equal(got, want) {
			t.Fatalf("w=%d: tight buffer differs", w)
		}
	}
}

// TestSIMDBufferEnd trims ref right after the samples the scalar code
// needs (and a few more) for every mode and width: the SIMD path must
// decline or stay inside the slice, and match.
func TestSIMDBufferEnd(t *testing.T) {
	if !useAVX2 {
		t.Skip("no AVX2")
	}
	for _, w := range simdWidths {
		for _, h := range []int{1, 2, 3, 4, 8} {
			for mode := 0; mode < 3; mode++ {
				mx, my := 5, 9
				switch mode {
				case 1:
					my = 0
				case 2:
					mx = 0
				}
				for _, stride := range []int{w + 7, w + 16, 7} {
					r, b := 0, 0
					if mx != 0 {
						r = 4
					}
					if my != 0 {
						b = 4
					}
					refOff := 3*stride + 3
					need := refOff + (h-1+b)*stride + w + r
					for extra := 0; extra < 40; extra++ {
						for _, wide := range []bool{false, true} {
							n := need + extra
							if wide {
								ref := make([]uint16, n)
								for i := range ref {
									ref[i] = uint16(i * 13 % 1024)
								}
								want, got := make([]uint16, w*h), make([]uint16, w*h)
								withAVX2(false, func() { Predict(want, 0, w, ref, refOff, stride, w, h, mx, my, 1, false, 10) })
								withAVX2(true, func() { Predict(got, 0, w, ref, refOff, stride, w, h, mx, my, 1, false, 10) })
								if !slices.Equal(got, want) {
									t.Fatalf("16-bit w=%d h=%d mode=%d stride=%d extra=%d differs", w, h, mode, stride, extra)
								}
								continue
							}
							ref := make([]uint8, n)
							for i := range ref {
								ref[i] = uint8(i * 13)
							}
							want, got := make([]uint8, w*h), make([]uint8, w*h)
							withAVX2(false, func() { Predict(want, 0, w, ref, refOff, stride, w, h, mx, my, 0, false, 8) })
							withAVX2(true, func() { Predict(got, 0, w, ref, refOff, stride, w, h, mx, my, 0, false, 8) })
							if !slices.Equal(got, want) {
								t.Fatalf("8-bit w=%d h=%d mode=%d stride=%d extra=%d differs", w, h, mode, stride, extra)
							}
						}
					}
				}
			}
		}
	}
}

// FuzzPredictSIMD compares the AVX2 and scalar paths on fuzzer-chosen
// parameters and samples.
func FuzzPredictSIMD(f *testing.F) {
	f.Add(uint8(16), uint8(8), uint8(5), uint8(9), uint8(0), false, false, uint8(0), []byte("seed samples"))
	f.Add(uint8(4), uint8(4), uint8(0), uint8(15), uint8(2), true, true, uint8(2), []byte{255, 0, 255, 0})
	f.Fuzz(func(t *testing.T, w8, h8, mx8, my8, f8 uint8, avg, wide bool, bdSel uint8, data []byte) {
		if !useAVX2 {
			t.Skip("no AVX2")
		}
		w := simdWidths[int(w8)%len(simdWidths)]
		h := int(h8)%64 + 1
		mx, my, filter := int(mx8)%16, int(my8)%16, int(f8)%4
		bd := []int{8, 10, 12}[int(bdSel)%3]
		stride := w + 16
		n := stride * (h + 8)
		if len(data) == 0 {
			data = []byte{0}
		}
		if wide {
			ref := make([]uint16, n)
			for i := range ref {
				ref[i] = uint16(data[i%len(data)]) | uint16(data[(i*7+3)%len(data)])<<8
				if bdSel&0x80 == 0 {
					ref[i] &= 1<<bd - 1
				}
			}
			want := make([]uint16, w*h)
			for i := range want {
				want[i] = uint16(i*37) & (1<<bd - 1)
			}
			got := slices.Clone(want)
			withAVX2(false, func() { Predict(want, 0, w, ref, 3*stride+3, stride, w, h, mx, my, filter, avg, bd) })
			withAVX2(true, func() { Predict(got, 0, w, ref, 3*stride+3, stride, w, h, mx, my, filter, avg, bd) })
			if !slices.Equal(got, want) {
				t.Fatalf("16-bit w=%d h=%d mx=%d my=%d filter=%d avg=%v bd=%d differs", w, h, mx, my, filter, avg, bd)
			}
			return
		}
		ref := make([]uint8, n)
		for i := range ref {
			ref[i] = data[i%len(data)] + byte(i/len(data))
		}
		want := make([]uint8, w*h)
		for i := range want {
			want[i] = uint8(i * 37)
		}
		got := slices.Clone(want)
		withAVX2(false, func() { Predict(want, 0, w, ref, 3*stride+3, stride, w, h, mx, my, filter, avg, 8) })
		withAVX2(true, func() { Predict(got, 0, w, ref, 3*stride+3, stride, w, h, mx, my, filter, avg, 8) })
		if !slices.Equal(got, want) {
			t.Fatalf("8-bit w=%d h=%d mx=%d my=%d filter=%d avg=%v differs", w, h, mx, my, filter, avg)
		}
	})
}

func benchSIMD[P Pixel](b *testing.B, on bool, bd int) {
	withAVX2(on, func() { benchPredict[P](b, bd) })
}

func BenchmarkPredict8AVX2(b *testing.B)    { benchSIMD[uint8](b, true, 8) }
func BenchmarkPredict8NoAVX2(b *testing.B)  { benchSIMD[uint8](b, false, 8) }
func BenchmarkPredict10AVX2(b *testing.B)   { benchSIMD[uint16](b, true, 10) }
func BenchmarkPredict10NoAVX2(b *testing.B) { benchSIMD[uint16](b, false, 10) }
