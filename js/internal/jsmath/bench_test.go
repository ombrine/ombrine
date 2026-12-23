package jsmath

import (
	"math"
	"testing"
)

var benchSink float64

func benchUnary(b *testing.B, f func(float64) float64, lo, hi float64) {
	xs := make([]float64, 1024)
	for i := range xs {
		xs[i] = lo + (hi-lo)*float64(i)/1024
	}
	s := 0.0
	for i := 0; i < b.N; i++ {
		s += f(xs[i&1023])
	}
	benchSink = s
}

func BenchmarkSin(b *testing.B)   { benchUnary(b, Sin, -10, 10) }
func BenchmarkGoSin(b *testing.B) { benchUnary(b, math.Sin, -10, 10) }
func BenchmarkCos(b *testing.B)   { benchUnary(b, Cos, -10, 10) }
func BenchmarkTan(b *testing.B)   { benchUnary(b, Tan, -10, 10) }
func BenchmarkAtan(b *testing.B)  { benchUnary(b, Atan, -10, 10) }
func BenchmarkAsin(b *testing.B)  { benchUnary(b, Asin, -1, 1) }
func BenchmarkCbrt(b *testing.B)  { benchUnary(b, Cbrt, 0.1, 1000) }
func BenchmarkExp(b *testing.B)   { benchUnary(b, Exp, -10, 10) }
func BenchmarkGoExp(b *testing.B) { benchUnary(b, math.Exp, -10, 10) }
func BenchmarkLog(b *testing.B)   { benchUnary(b, Log, 0.01, 100) }
func BenchmarkLog1p(b *testing.B) { benchUnary(b, Log1p, -0.5, 100) }
func BenchmarkSinh(b *testing.B)  { benchUnary(b, Sinh, -10, 10) }
func BenchmarkPow(b *testing.B) {
	benchUnary(b, func(x float64) float64 { return Pow(x, 2.4) }, 0.01, 100)
}
func BenchmarkPowInt(b *testing.B) {
	benchUnary(b, func(x float64) float64 { return Pow(x, 3) }, 0.01, 100)
}

func BenchmarkSinFastPath(b *testing.B) {
	benchUnary(b, func(x float64) float64 { h, l := trigDD(x, 0); return h + l }, -10, 10)
}

func BenchmarkSinSlowPath(b *testing.B) { benchUnary(b, bigSin, -10, 10) }
