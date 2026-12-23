package aac

import (
	"math"
	"math/rand"
	"testing"
)

func TestFFTMatchesDFT(t *testing.T) {
	for _, n := range []int{2, 3, 4, 5, 8, 15, 16, 30, 60, 64, 120, 128, 240, 480, 512} {
		f := newFFT(n)
		rng := rand.New(rand.NewSource(int64(n)))
		re := make([]float32, n)
		im := make([]float32, n)
		for i := range re {
			re[i] = rng.Float32()*2 - 1
			im[i] = rng.Float32()*2 - 1
		}
		wr := make([]float64, n)
		wi := make([]float64, n)
		for k := 0; k < n; k++ {
			for j := 0; j < n; j++ {
				a := -2 * math.Pi * float64(j*k) / float64(n)
				wr[k] += float64(re[j])*math.Cos(a) - float64(im[j])*math.Sin(a)
				wi[k] += float64(re[j])*math.Sin(a) + float64(im[j])*math.Cos(a)
			}
		}
		f.transform(re, im)
		for k := 0; k < n; k++ {
			if math.Abs(float64(re[k])-wr[k]) > 1e-3 || math.Abs(float64(im[k])-wi[k]) > 1e-3 {
				t.Fatalf("n=%d k=%d got (%g,%g) want (%g,%g)", n, k, re[k], im[k], wr[k], wi[k])
			}
		}
	}
}

func TestIMDCTMatchesDirect(t *testing.T) {
	for _, n := range []int{256, 240, 2048, 1920} {
		m := newIMDCT(n, 1)
		rng := rand.New(rand.NewSource(int64(n)))
		in := make([]float32, n/2)
		for i := range in {
			in[i] = rng.Float32()*2 - 1
		}
		out := make([]float32, n)
		m.transform(out, in)
		n0 := float64(n)/4 + 0.5
		maxErr := 0.0
		for i := 0; i < n; i++ {
			s := 0.0
			for k := 0; k < n/2; k++ {
				s += float64(in[k]) * math.Cos(2*math.Pi/float64(n)*(float64(i)+n0)*(float64(k)+0.5))
			}
			if e := math.Abs(s - float64(out[i])); e > maxErr {
				maxErr = e
			}
			if i < 4 {
				t.Logf("n=%d i=%d direct=%g fast=%g", n, i, s, out[i])
			}
		}
		if maxErr > 1e-2 {
			t.Fatalf("n=%d max error %g", n, maxErr)
		}
	}
}
