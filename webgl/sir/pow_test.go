package sir

import (
	"math"
	"os"
	"runtime"
	"strconv"
	"sync"
	"testing"
)

// ulpDist is the distance in float32 ulps (Inf is one past MaxFloat32; two
// NaNs are equal; NaN against a number is "infinite").
func ulpDist(a, b float32) int64 {
	if a != a || b != b {
		if a != a && b != b {
			return 0
		}
		return math.MaxInt64
	}
	ord := func(f float32) int64 {
		u := int64(math.Float32bits(f))
		if u&(1<<31) != 0 {
			return -(u &^ (1 << 31))
		}
		return u
	}
	d := ord(a) - ord(b)
	if d < 0 {
		d = -d
	}
	return d
}

type ulpStats struct {
	max      int64
	diff, n  int64
	worstArg [2]float32
}

func (s *ulpStats) add(d int64, x, y float32) {
	s.n++
	if d > 0 {
		s.diff++
	}
	if d > s.max {
		s.max, s.worstArg = d, [2]float32{x, y}
	}
}

func (s *ulpStats) merge(o ulpStats) {
	s.n += o.n
	s.diff += o.diff
	if o.max > s.max {
		s.max, s.worstArg = o.max, o.worstArg
	}
}

// sweep evaluates f against ref for float32 bit patterns lo..hi with the
// given stride, in parallel.
func sweep(lo, hi, stride uint32, y float32, f, ref func(x, y float32) float32) ulpStats {
	w := runtime.GOMAXPROCS(0)
	res := make([]ulpStats, w)
	var wg sync.WaitGroup
	for k := 0; k < w; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			st := &res[k]
			for b := uint64(lo) + uint64(k)*uint64(stride); b <= uint64(hi); b += uint64(w) * uint64(stride) {
				x := math.Float32frombits(uint32(b))
				st.add(ulpDist(f(x, y), ref(x, y)), x, y)
			}
		}(k)
	}
	wg.Wait()
	var all ulpStats
	for _, r := range res {
		all.merge(r)
	}
	return all
}

func refPow(x, y float32) float32  { return float32(math.Pow(float64(x), float64(y))) }
func unary(f func(float32) float32) func(x, y float32) float32 {
	return func(x, _ float32) float32 { return f(x) }
}

// TestPowAccuracy: the fast kernels stay within 1 ulp of the math package
// (rounded to float32) and agree exactly on special operands. Set
// SIR_DENSE=1 for an exhaustive sweep (minutes).
func TestPowAccuracy(t *testing.T) {
	dense := os.Getenv("SIR_DENSE") != ""
	stride := uint32(9973)
	if dense {
		stride = 1
	}
	b := math.Float32bits
	check := func(name string, st ulpStats) {
		t.Helper()
		t.Logf("%-14s n=%d max=%d ulp, differing=%d (%.2g%%), worst at %v", name, st.n, st.max, st.diff, 100*float64(st.diff)/float64(max(st.n, 1)), st.worstArg)
		if st.max > 1 {
			t.Errorf("%s: max ulp difference %d > 1", name, st.max)
		}
	}
	// pow: sRGB exponents densely over [2^-24, 256], others over the
	// whole positive range.
	for _, y := range []float32{1 / 2.4, 2.4} {
		check("pow srgb "+ftoa(y), sweep(b(0x1p-24), b(256), stride, y, fpowG, refPow))
	}
	stride = 99991
	if dense {
		stride = 13
	}
	for _, y := range []float32{0.5, 0.1, 0.7, 1.5, 3.3, 13.7, 100.5, -0.7, -10.25, 1e-4, 65, -65, 1e6} {
		check("pow "+ftoa(y), sweep(1, b(math.MaxFloat32), stride, y, fpowG, refPow))
	}
	check("exp2", sweep(0, b(-160), stride/4+1, 0, unary(fexp2G), unary(func(x float32) float32 { return float32(math.Exp2(float64(x))) })))
	check("exp2+", sweep(0, b(130), stride/4+1, 0, unary(fexp2G), unary(func(x float32) float32 { return float32(math.Exp2(float64(x))) })))
	check("exp", sweep(0, b(-111), stride/4+1, 0, unary(fexpG), unary(func(x float32) float32 { return float32(math.Exp(float64(x))) })))
	check("exp+", sweep(0, b(90), stride/4+1, 0, unary(fexpG), unary(func(x float32) float32 { return float32(math.Exp(float64(x))) })))
	check("log2", sweep(1, b(math.MaxFloat32), stride, 0, unary(flog2G), unary(func(x float32) float32 { return float32(math.Log2(float64(x))) })))
	check("log", sweep(1, b(math.MaxFloat32), stride, 0, unary(flogG), unary(func(x float32) float32 { return float32(math.Log(float64(x))) })))

	// Special operands: identical to the math package.
	inf, nan := float32(math.Inf(1)), float32(math.NaN())
	sp := []float32{0, negz, 1, -1, 2, -2, 0.5, -0.5, inf, -inf, nan, 1e-45, -1e-45, math.MaxFloat32, 1 / 2.4, 64, 65}
	for _, x := range sp {
		for _, y := range sp {
			if got, want := fpowG(x, y), refPow(x, y); ulpDist(got, want) != 0 && !(x > 0 && x <= math.MaxFloat32 && y-y == 0) {
				t.Errorf("pow(%v, %v) = %v, want %v", x, y, got, want)
			}
		}
		for _, c := range []struct {
			name      string
			got, want float32
		}{
			{"exp2", fexp2G(x), float32(math.Exp2(float64(x)))},
			{"exp", fexpG(x), float32(math.Exp(float64(x)))},
			{"log2", flog2G(x), float32(math.Log2(float64(x)))},
			{"log", flogG(x), float32(math.Log(float64(x)))},
		} {
			if ulpDist(c.got, c.want) > 1 || (c.got != c.got) != (c.want != c.want) || (math.IsInf(float64(c.want), 0) && c.got != c.want) {
				t.Errorf("%s(%v) = %v, want %v", c.name, x, c.got, c.want)
			}
		}
	}
	// Exact cases.
	for e := -149; e <= 127; e++ {
		x := float32(math.Ldexp(1, e))
		if flog2G(x) != float32(e) {
			t.Errorf("log2(2^%d) = %v", e, flog2G(x))
		}
		if fexp2G(float32(e)) != x {
			t.Errorf("exp2(%d) = %v", e, fexp2G(float32(e)))
		}
	}
	if fpowG(1, 1/2.4) != 1 || fpowG(1, 1e30) != 1 {
		t.Error("pow(1, y) != 1")
	}
}

func ftoa(f float32) string { return strconv.FormatFloat(float64(f), 'g', 5, 32) }

// kFPowVS must equal fpowG lane by lane for every exponent class.
func TestPowVSMatchesScalar(t *testing.T) {
	a := make([]float32, 64)
	d := make([]float32, 64)
	s := newSrc([]byte{1, 2, 3})
	for _, y := range []float32{1 / 2.4, 2, -3, 0, 0.5, 64, 65, -0.5, float32(math.Inf(1)), float32(math.NaN()), 1e-30, -1e30, 300} {
		for rep := 0; rep < 40; rep++ {
			for i := range a {
				a[i] = s.fval()
				if rep%2 == 0 && s.intn(4) != 0 {
					a[i] = float32(s.intn(1<<16)) / (1 << 16) // colours, some 0
				}
			}
			kFPowVS(d, a, y)
			if rep%3 == 0 { // in place
				c := append([]float32(nil), a...)
				kFPowVS(c, c, y)
				for i := range c {
					if math.Float32bits(c[i]) != math.Float32bits(d[i]) && !(c[i] != c[i] && d[i] != d[i]) {
						t.Fatalf("in-place pow(%v, %v) = %v, want %v", a[i], y, c[i], d[i])
					}
				}
			}
			for i := range a {
				if w := fpowG(a[i], y); math.Float32bits(w) != math.Float32bits(d[i]) && !(w != w && d[i] != d[i]) {
					t.Fatalf("pow(%v, %v): row %v, scalar %v", a[i], y, d[i], w)
				}
			}
		}
	}
}

// The interleaved 4-lane core equals the scalar core lane by lane.
func TestPow4MatchesScalar(t *testing.T) {
	s := newSrc([]byte{4, 5, 6})
	var a, d [4]float32
	n := 0
	for rep := 0; rep < 20000; rep++ {
		y := float32(s.intn(4001)-2000) / 97
		for i := range a {
			a[i] = math.Float32frombits(uint32(1 + s.intn(0x7F7FFFFF)))
			if rep%2 == 0 {
				a[i] = float32(s.intn(1<<20)+1) / (1 << 20) // [0, 1]: colours
			}
		}
		if !pow4(&d, &a, float64(y)) {
			continue
		}
		n++
		for i := range a {
			if w := powFast(float64(a[i]), float64(y)); math.Float32bits(w) != math.Float32bits(d[i]) {
				t.Fatalf("pow4 lane %d: pow(%v, %v) = %v, scalar %v", i, a[i], y, d[i], w)
			}
		}
	}
	if n < 5000 {
		t.Fatalf("only %d groups took the 4-lane path", n)
	}
}

// Row kernels against the math package (float64 math, rounded).
func BenchmarkTranscendentals(b *testing.B) {
	a := make([]float32, 64)
	d := make([]float32, 64)
	for i := range a {
		a[i] = 0.05 + float32(i)*0.37
	}
	mathRow := func(f func(float64) float64) func(d, a []float32) {
		return func(d, a []float32) {
			for i := range d {
				d[i] = float32(f(float64(a[i])))
			}
		}
	}
	for _, c := range []struct {
		name string
		f    func(d, a []float32)
	}{
		{"exp2", kFExp2}, {"exp2-math", mathRow(math.Exp2)},
		{"exp", kFExp}, {"exp-math", mathRow(math.Exp)},
		{"log2", kFLog2}, {"log2-math", mathRow(math.Log2)},
		{"log", kFLog}, {"log-math", mathRow(math.Log)},
		{"pow-srgb", func(d, a []float32) { kFPowVS(d, a, 1/2.4) }},
		{"pow-srgb-math", func(d, a []float32) {
			for i := range d {
				d[i] = float32(math.Pow(float64(a[i]), 1/2.4))
			}
		}},
	} {
		b.Run(c.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				c.f(d, a)
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/64, "ns/lane")
		})
	}
}
