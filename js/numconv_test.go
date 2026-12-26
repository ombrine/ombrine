package js

import (
	"math"
	"math/big"
	"math/rand"
	"strconv"
	"strings"
	"testing"
)

// TestNumberToStringRadixNoFMA pins values whose last digit changed when
// the compiler fused the digit loop's multiply and subtract into one FMA
// instruction (darwin/arm64, linux/arm64). Expected values are V8's.
func TestNumberToStringRadixNoFMA(t *testing.T) {
	for _, c := range []struct {
		x     float64
		radix int
		want  string
	}{
		{1e-7, 36, "0.000061oezo085tl"},
		{0.5, 2, "0.1"},
		{255, 16, "ff"},
		{-1.5, 2, "-1.1"},
		{0, 16, "0"},
		{math.Copysign(0, -1), 16, "0"},
		{1<<53 - 1, 36, "2gosa7pa2gv"},
		{1e20, 36, "l3r41ifs0p800"},
	} {
		if got := numberToStringRadix(c.x, c.radix); got != c.want {
			t.Errorf("(%v).toString(%d) = %q, want %q", c.x, c.radix, got, c.want)
		}
	}
}

// refExactDecimal is the reference big.Float round-half-away-from-zero
// implementation of Number.prototype.toFixed for |x| < 1e21.
func refExactDecimal(x float64, digits int) string {
	neg := x < 0
	if neg {
		x = -x
	}
	bf := new(big.Float).SetPrec(2000).SetFloat64(x)
	scale := new(big.Float).SetPrec(2000).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(digits)), nil))
	bf.Mul(bf, scale)
	bf.Add(bf, new(big.Float).SetFloat64(0.5))
	n, _ := bf.Int(nil)
	s := n.String()
	if digits > 0 {
		for len(s) <= digits {
			s = "0" + s
		}
		s = s[:len(s)-digits] + "." + s[len(s)-digits:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

func TestFormatFixedMatchesExact(t *testing.T) {
	cases := []float64{
		0, math.Copysign(0, -1),
		0.5, -0.5, 1.5, -1.5, 2.5, -2.5, 3.5, 4.5, 9.5, 99.5,
		0.25, -0.25, 0.75, 1.25, 1.75, 0.125, 0.375, 0.0625,
		0.005, 1.005, 35.855, 12.345, -0.001, -0.004, -0.005,
		math.Nextafter(0.5, 0), math.Nextafter(0.5, 1),
		math.Nextafter(2.5, 0), math.Nextafter(2.5, 3),
		math.Nextafter(0.25, 0), math.Nextafter(0.25, 1),
		math.SmallestNonzeroFloat64, -math.SmallestNonzeroFloat64,
		1e-308, 2.225073858507201e-308, 1e-100, 1e-20, 1e-7,
		9.999999999999998, 999999999999999.5, 1e20, 9.999999999999999e20,
	}
	for k := 0; k <= 50; k++ {
		v := math.Ldexp(3, -k-1)
		cases = append(cases, v, -v, math.Nextafter(v, 0), math.Nextafter(v, math.Inf(1)))
	}
	rng := rand.New(rand.NewSource(42))
	for i := 0; i < 200; i++ {
		exp := rng.Intn(70) - 40
		mant := 1 + rng.Float64()
		v := math.Ldexp(mant, exp)
		if i&1 == 1 {
			v = -v
		}
		cases = append(cases, v)
	}
	digitSet := []int{0, 1, 2, 3, 4, 5, 6, 10, 15, 20, 50, 100}
	for _, x := range cases {
		if math.Abs(x) >= 1e21 {
			continue
		}
		for _, d := range digitSet {
			got := formatFixed(x, d)
			want := refExactDecimal(x, d)
			if got != want {
				t.Fatalf("formatFixed(%g, %d) = %q, want %q", x, d, got, want)
			}
		}
	}
}

// refExactDigits is the reference big.Float round-half-away-from-zero
// significant-digits oracle.
func refExactDigits(x float64, prec int) (string, int) {
	bf := new(big.Float).SetPrec(4000).SetFloat64(x)
	e := int(math.Floor(math.Log10(x)))
	if x < 0x1p-1022 {
		_, expS, _ := strings.Cut(strconv.FormatFloat(x, 'e', 16, 64), "e")
		e, _ = strconv.Atoi(expS)
	}
	for attempt := 0; attempt < 3; attempt++ {
		p := prec - 1 - e
		scaled := new(big.Float).SetPrec(4000).Set(bf)
		ten := new(big.Float).SetPrec(4000).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(absInt(p))), nil))
		if p >= 0 {
			scaled.Mul(scaled, ten)
		} else {
			scaled.Quo(scaled, ten)
		}
		trunc, _ := scaled.Int(nil)
		ts := trunc.String()
		if trunc.Sign() == 0 {
			ts = ""
		}
		if len(ts) != prec {
			if len(ts) > prec {
				e++
			} else {
				e--
			}
			continue
		}
		scaled.Add(scaled, new(big.Float).SetFloat64(0.5))
		n, _ := scaled.Int(nil)
		s := n.String()
		if len(s) > prec {
			return s[:prec], e + 1
		}
		return s, e
	}
	s := strconv.FormatFloat(x, 'e', prec-1, 64)
	mant, expS, _ := strings.Cut(s, "e")
	ee, _ := strconv.Atoi(expS)
	return strings.Replace(mant, ".", "", 1), ee
}

func TestExactDigitsMatchesBig(t *testing.T) {
	cases := []float64{
		0.5, 1.5, 2.5, 9.5, 9.95, 0.95, 99.5, 0.25, 0.75, 0.125,
		25, 35, 45, 55, 65, 75, 85, 95, 125, 250, 2500, 2501, 1250, 62500,
		2.5e10, 4.5e12, 2.5e15, 6.5e16, 2.5e20,
		0.005, 1.005, 12.345, 35.855, 9.999999999999998,
		math.Nextafter(0.5, 0), math.Nextafter(0.5, 1),
		math.Nextafter(2.5, 0), math.Nextafter(2.5, 3),
		math.Nextafter(9.5, 0), math.Nextafter(9.5, 10),
		math.Nextafter(25, 0), math.Nextafter(25, 30),
		math.SmallestNonzeroFloat64, 1e-320, 1e-308, 2.225073858507201e-308,
		1e-20, 1e-7, 1e20, 1e100, math.MaxFloat64,
	}
	for k := 0; k <= 40; k++ {
		v := math.Ldexp(5, -k-1)
		cases = append(cases, v, math.Nextafter(v, 0), math.Nextafter(v, math.Inf(1)))
	}
	precs := []int{1, 2, 3, 4, 5, 10, 17, 21, 50, 100}
	for _, x := range cases {
		for _, p := range precs {
			gotD, gotE := exactDigits(x, p)
			wantD, wantE := refExactDigits(x, p)
			if gotD != wantD || gotE != wantE {
				t.Fatalf("exactDigits(%g, %d) = (%q, %d), want (%q, %d)", x, p, gotD, gotE, wantD, wantE)
			}
		}
	}
}

func TestNumConvAllocs(t *testing.T) {
	if n := testing.AllocsPerRun(50, func() { _ = formatFixed(123.456, 2) }); n > 2 {
		t.Errorf("formatFixed(123.456, 2) allocs = %.1f, want <= 2", n)
	}
	if n := testing.AllocsPerRun(50, func() { _ = formatFixed(0, 4) }); n > 1 {
		t.Errorf("formatFixed(0, 4) allocs = %.1f, want <= 1", n)
	}
	if n := testing.AllocsPerRun(50, func() { _, _ = exactDigits(123.456, 4) }); n > 2 {
		t.Errorf("exactDigits(123.456, 4) allocs = %.1f, want <= 2", n)
	}
	if n := testing.AllocsPerRun(50, func() { _ = numberToStringRadix(123456789, 36) }); n > 1 {
		t.Errorf("numberToStringRadix(123456789, 36) allocs = %.1f, want <= 1", n)
	}
	if n := testing.AllocsPerRun(50, func() { _ = numberToString(123.456) }); n > 1 {
		t.Errorf("numberToString(123.456) allocs = %.1f, want <= 1", n)
	}
}

func BenchmarkNumConv(b *testing.B) {
	b.Run("toFixed", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = formatFixed(123.456, 2)
		}
	})
	b.Run("toPrecision", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = formatPrecision(123.456, 4)
		}
	})
	b.Run("toString36", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = numberToStringRadix(123456789, 36)
		}
	})
	b.Run("numberToString", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = numberToString(123.456)
		}
	})
}
