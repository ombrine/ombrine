package audioproc

import (
	"math"
	"math/cmplx"
	"math/rand"
	"testing"
)

func naiveDFT(x []complex128) []complex128 {
	n := len(x)
	out := make([]complex128, n)
	for k := 0; k < n; k++ {
		var s complex128
		for j := 0; j < n; j++ {
			a := -2 * math.Pi * float64(j*k%n) / float64(n)
			s += x[j] * complex(math.Cos(a), math.Sin(a))
		}
		out[k] = s
	}
	return out
}

func TestFFTMatchesDFT(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	for _, n := range []int{1, 2, 3, 4, 5, 6, 8, 10, 12, 15, 16, 20, 30, 40, 60, 64, 80, 120, 160, 240, 320, 480, 960} {
		x := make([]complex128, n)
		for i := range x {
			x[i] = complex(rnd.NormFloat64(), rnd.NormFloat64())
		}
		want := naiveDFT(x)
		got := append([]complex128(nil), x...)
		newFFT(n).forward(got)
		for k := range got {
			if cmplx.Abs(got[k]-want[k]) > 1e-9*float64(n) {
				t.Fatalf("n=%d bin %d: got %v want %v", n, k, got[k], want[k])
			}
		}
	}
}

func TestRFFTRoundTrip(t *testing.T) {
	rnd := rand.New(rand.NewSource(2))
	for _, n := range []int{2, 4, 8, 20, 160, 320, 480, 640, 960, 4096} {
		r := newRFFT(n)
		x := make([]float64, n)
		cx := make([]complex128, n)
		for i := range x {
			x[i] = rnd.NormFloat64()
			cx[i] = complex(x[i], 0)
		}
		X := make([]complex128, n/2+1)
		r.forward(x, X)
		if n <= 960 {
			want := naiveDFT(cx)
			for k := range X {
				if cmplx.Abs(X[k]-want[k]) > 1e-9*float64(n) {
					t.Fatalf("n=%d bin %d: got %v want %v", n, k, X[k], want[k])
				}
			}
		}
		y := make([]float64, n)
		r.inverse(X, y)
		for i := range y {
			if math.Abs(y[i]-x[i]) > 1e-9 {
				t.Fatalf("n=%d sample %d: got %v want %v", n, i, y[i], x[i])
			}
		}
	}
}

func BenchmarkRFFT960(b *testing.B) {
	r := newRFFT(960)
	x := make([]float64, 960)
	X := make([]complex128, 481)
	for i := range x {
		x[i] = math.Sin(float64(i))
	}
	for b.Loop() {
		r.forward(x, X)
	}
}
