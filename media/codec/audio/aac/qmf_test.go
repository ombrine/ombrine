package aac

import (
	"math"
	"math/rand"
	"testing"
)

// TestSynthesisMatrix checks the fast synthesis matrixing against the
// direct formulas.
func TestSynthesisMatrix(t *testing.T) {
	initTables()
	s := newSBRDecoder(22050, 1024, false, false)
	rng := rand.New(rand.NewSource(3))
	var x [64][2]float32
	for k := range x {
		x[k] = [2]float32{rng.Float32()*2 - 1, rng.Float32()*2 - 1}
	}
	v := make([]float32, 128)
	s.synMatrix(&x, v)
	for n := 0; n < 128; n++ {
		var want float64
		for k := 0; k < 64; k++ {
			a := math.Pi / 128 * (float64(k) + 0.5) * (2*float64(n) - 255)
			want += (float64(x[k][0])*math.Cos(a) - float64(x[k][1])*math.Sin(a)) / 64
		}
		if math.Abs(want-float64(v[n])) > 1e-5 {
			t.Fatalf("full n=%d: %g, want %g", n, v[n], want)
		}
	}
	var u [64]float32
	for n := range u {
		u[n] = rng.Float32()*2 - 1
	}
	var w [32][2]float32
	s.anaMatrix(&u, &w)
	for k := 0; k < 32; k++ {
		var re, im float64
		for n := 0; n < 64; n++ {
			a := math.Pi / 64 * (float64(k) + 0.5) * (2*float64(n) - 0.5)
			re += 2 * float64(u[n]) * math.Cos(a)
			im += 2 * float64(u[n]) * math.Sin(a)
		}
		if math.Abs(re-float64(w[k][0])) > 1e-4 || math.Abs(im-float64(w[k][1])) > 1e-4 {
			t.Fatalf("analysis k=%d: (%g,%g), want (%g,%g)", k, w[k][0], w[k][1], re, im)
		}
	}
	s.synMatrixDS(&x, v[:64])
	for n := 0; n < 64; n++ {
		var want float64
		for k := 0; k < 32; k++ {
			a := math.Pi / 64 * (float64(k) + 0.5) * (2*float64(n) - 127.5)
			want += (float64(x[k][0])*math.Cos(a) - float64(x[k][1])*math.Sin(a)) / 64
		}
		if math.Abs(want-float64(v[n])) > 1e-5 {
			t.Fatalf("downsampled n=%d: %g, want %g", n, v[n], want)
		}
	}
}
