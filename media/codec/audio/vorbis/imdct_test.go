package vorbis

import (
	"math"
	"math/rand"
	"testing"
)

func TestIMDCTMatchesDefinition(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for _, n := range []int{64, 128, 256, 2048} {
		x := make([]float32, n/2)
		for i := range x {
			x[i] = float32(rng.Float64()*2 - 1)
		}
		y := make([]float32, n)
		newIMDCT(n).inverse(x, y)
		maxErr := 0.0
		for i := 0; i < n; i++ {
			var s float64
			for k := 0; k < n/2; k++ {
				s += float64(x[k]) * math.Cos(2*math.Pi/float64(n)*(float64(i)+0.5+float64(n)/4)*(float64(k)+0.5))
			}
			if e := math.Abs(s - float64(y[i])); e > maxErr {
				maxErr = e
			}
		}
		if maxErr > 1e-4*math.Sqrt(float64(n)) {
			t.Errorf("n=%d: max error %g", n, maxErr)
		}
	}
}
