package jsmath

import (
	"math"
	"math/big"
	"math/rand"
	"os"
	"strconv"
	"testing"
)

// relErr is |(hi+lo) - want| / |want| for a math/big reference value.
func relErr(hi, lo float64, want *big.Float) float64 {
	if want.Sign() == 0 {
		if hi == 0 && lo == 0 {
			return 0
		}
		return 1
	}
	got := newF(bigPrec).SetFloat64(hi)
	got.Add(got, newF(bigPrec).SetFloat64(lo))
	got.Sub(got, want)
	got.Quo(got, want)
	f, _ := got.Float64()
	return math.Abs(f)
}

// TestCRFastPathError measures the error of the double-double fast paths
// against math/big on random arguments: it must stay well below crEps, or
// crRound could accept a wrongly rounded result. JSMATH_CR_N raises the
// sample count (default 3000 per range).
func TestCRFastPathError(t *testing.T) {
	n := 3000
	if s := os.Getenv("JSMATH_CR_N"); s != "" {
		n, _ = strconv.Atoi(s)
	}
	r := rand.New(rand.NewSource(1))
	er := func(lo, hi int) float64 { return math.Ldexp(1+r.Float64(), lo+r.Intn(hi-lo+1)) }
	uni := func(a, b float64) float64 { return a + r.Float64()*(b-a) }
	sgn := func(x float64) float64 {
		if r.Intn(2) == 0 {
			return -x
		}
		return x
	}
	type tc struct {
		name string
		gen  func() float64
		fast func(x float64) (float64, float64, bool)
		ref  func(x float64) *big.Float
	}
	trig := func(op int) func(x float64) (float64, float64, bool) {
		return func(x float64) (float64, float64, bool) { h, l := trigDD(x, op); return h, l, true }
	}
	sinRef := func(x float64) *big.Float { s, _ := sinCosBig(x); return s }
	cosRef := func(x float64) *big.Float { _, c := sinCosBig(x); return c }
	tanRef := func(x float64) *big.Float { s, c := sinCosBig(x); return s.Quo(s, c) }
	cases := []tc{}
	for _, g := range []func() float64{
		func() float64 { return uni(-math.Pi/4, math.Pi/4) },
		func() float64 { return uni(-10, 10) },
		func() float64 { return sgn(er(-27, 0)) },
		func() float64 { return sgn(er(0, 19)) },
		func() float64 { return sgn(er(20, 1023)) },
		func() float64 { return float64(r.Intn(720)) * math.Pi / 180 },
		func() float64 { return float64(r.Intn(1<<20)) * (math.Pi / 2) }, // near multiples of pi/2
	} {
		cases = append(cases, tc{"sin", g, trig(0), sinRef}, tc{"cos", g, trig(1), cosRef}, tc{"tan", g, trig(2), tanRef})
	}
	atanF := func(x float64) (float64, float64, bool) { h, l := atanDD(math.Abs(x), 0); return h, l, true }
	atanR := func(x float64) *big.Float { return atanBig(bf(math.Abs(x))) }
	for _, g := range []func() float64{
		func() float64 { return uni(0, 1) },
		func() float64 { return uni(0, 10) },
		func() float64 { return er(-27, 60) },
	} {
		cases = append(cases, tc{"atan", g, atanF, atanR})
	}
	asinF := func(x float64) (float64, float64, bool) { h, l := asinDD(math.Abs(x)); return h, l, true }
	asinR := func(x float64) *big.Float {
		X := bf(math.Abs(x))
		w := newF(bigPrec).Mul(X, X)
		w.Sub(newF(bigPrec).SetInt64(1), w)
		w.Sqrt(w)
		return atanBig(w.Quo(X, w))
	}
	acosF := func(x float64) (float64, float64, bool) { h, l := acosDD(x); return h, l, true }
	acosR := func(x float64) *big.Float {
		one := newF(bigPrec).SetInt64(1)
		a := newF(bigPrec).Sub(one, bf(x))
		a.Quo(a, newF(bigPrec).Add(one, bf(x)))
		a.Sqrt(a)
		a = atanBig(a)
		return a.SetMantExp(a, 1)
	}
	for _, g := range []func() float64{
		func() float64 { return uni(-1, 1) },
		func() float64 { return sgn(er(-27, -1)) },
		func() float64 { return sgn(1 - er(-52, -2)) },
	} {
		cases = append(cases, tc{"asin", g, asinF, asinR}, tc{"acos", g, acosF, acosR})
	}
	var ys []float64
	atan2F := func(x float64) (float64, float64, bool) {
		y := ys[len(ys)-1]
		return atan2Scaled(y, x)
	}
	atan2R := func(x float64) *big.Float {
		y := ys[len(ys)-1]
		v := atanBig(newF(bigPrec).Quo(bf(math.Abs(y)), bf(math.Abs(x))))
		if x < 0 {
			v = newF(bigPrec).Sub(pi(), v)
		}
		return v
	}
	for _, g := range []func() float64{
		func() float64 { ys = append(ys, uni(-10, 10)); return uni(-10, 10) },
		func() float64 { ys = append(ys, sgn(er(-60, 60))); return sgn(er(-60, 60)) },
	} {
		cases = append(cases, tc{"atan2", g, atan2F, atan2R})
	}
	cases = append(cases, tc{"cbrt", func() float64 { return uni(1, 8) },
		func(x float64) (float64, float64, bool) { h, l := cbrtDD(x); return h, l, true },
		func(x float64) *big.Float {
			v := bf(bigCbrt(x)) // start, then Newton at full precision
			for i := 0; i < 3; i++ {
				v2 := newF(bigPrec).Mul(v, v)
				num := newF(bigPrec).Mul(v2, v)
				num.Sub(num, bf(x))
				v.Sub(v, num.Quo(num, v2.Mul(v2, newF(bigPrec).SetInt64(3))))
			}
			return v
		}})
	worst := map[string]float64{}
	slow := map[string]int{}
	total := map[string]int{}
	for _, c := range cases {
		for i := 0; i < n; i++ {
			x := c.gen()
			hi, lo, ok := c.fast(x)
			if !ok {
				continue
			}
			want := c.ref(x)
			e := relErr(hi, lo, want)
			if e > worst[c.name] {
				worst[c.name] = e
			}
			total[c.name]++
			if _, ok := crRound(hi, lo); !ok {
				slow[c.name]++
			}
			if e > crEps/4 {
				t.Errorf("%s(%v): fast path error 2^%.1f exceeds crEps/4", c.name, x, math.Log2(e))
			}
		}
	}
	for k, w := range worst {
		t.Logf("%-5s worst fast-path error 2^%.1f, slow path %d/%d", k, math.Log2(w), slow[k], total[k])
	}
}
