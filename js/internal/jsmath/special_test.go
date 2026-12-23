package jsmath

import (
	"math"
	"testing"
)

func same(a, b float64) bool {
	return a == b && math.Signbit(a) == math.Signbit(b) || a != a && b != b
}

// TestSpecialValues covers the ECMAScript special cases (signed zeros,
// infinities, NaN, domain edges) and runs every function over extreme
// arguments without panicking.
func TestSpecialValues(t *testing.T) {
	inf, nan, nz := math.Inf(1), math.NaN(), math.Copysign(0, -1)
	odd := []func(float64) float64{Sin, Tan, Asin, Atan, Sinh, Tanh, Asinh, Atanh, Expm1, Log1p, Cbrt}
	for i, f := range odd {
		if r := f(nz); !same(r, nz) {
			t.Errorf("odd function %d(-0) = %v", i, r)
		}
		if r := f(0); !same(r, 0) {
			t.Errorf("odd function %d(+0) = %v", i, r)
		}
		if r := f(nan); r == r {
			t.Errorf("odd function %d(NaN) = %v", i, r)
		}
	}
	cases := []struct {
		name string
		f    func(float64) float64
		x, y float64
	}{
		{"cos", Cos, nz, 1}, {"cos", Cos, inf, nan}, {"sin", Sin, -inf, nan}, {"tan", Tan, inf, nan},
		{"acos", Acos, 1, 0}, {"acos", Acos, -1, math.Pi}, {"acos", Acos, 1.0000000000000002, nan}, {"acos", Acos, 0, math.Pi / 2},
		{"asin", Asin, 1, math.Pi / 2}, {"asin", Asin, -1.5, nan}, {"atan", Atan, inf, math.Pi / 2}, {"atan", Atan, -inf, -math.Pi / 2},
		{"exp", Exp, -inf, 0}, {"exp", Exp, inf, inf}, {"exp", Exp, nz, 1}, {"exp", Exp, 710, inf}, {"exp", Exp, -746, 0},
		{"expm1", Expm1, -inf, -1}, {"expm1", Expm1, inf, inf}, {"expm1", Expm1, 710, inf},
		{"log", Log, 0, -inf}, {"log", Log, nz, -inf}, {"log", Log, -1, nan}, {"log", Log, inf, inf}, {"log", Log, 1, 0},
		{"log2", Log2, 0, -inf}, {"log2", Log2, 8, 3}, {"log2", Log2, -inf, nan}, {"log2", Log2, 0x1p-1074, -1074},
		{"log10", Log10, 0, -inf}, {"log10", Log10, 1000, 3}, {"log10", Log10, -2, nan}, {"log10", Log10, inf, inf},
		{"log1p", Log1p, -1, -inf}, {"log1p", Log1p, -2, nan}, {"log1p", Log1p, inf, inf},
		{"sinh", Sinh, inf, inf}, {"sinh", Sinh, -inf, -inf}, {"sinh", Sinh, 711, inf},
		{"cosh", Cosh, nz, 1}, {"cosh", Cosh, -inf, inf}, {"cosh", Cosh, 711, inf},
		{"tanh", Tanh, inf, 1}, {"tanh", Tanh, -inf, -1}, {"tanh", Tanh, 30, 1},
		{"asinh", Asinh, -inf, -inf}, {"acosh", Acosh, 1, 0}, {"acosh", Acosh, 0.5, nan}, {"acosh", Acosh, inf, inf},
		{"atanh", Atanh, 1, inf}, {"atanh", Atanh, -1, -inf}, {"atanh", Atanh, 2, nan},
		{"cbrt", Cbrt, -27, -3}, {"cbrt", Cbrt, inf, inf}, {"cbrt", Cbrt, -inf, -inf}, {"cbrt", Cbrt, 0x1p-1074, 0x1p-358}, {"cbrt", Cbrt, 0x1p-1073, 0x1p-358 * 1.2599210498948732},
	}
	for _, c := range cases {
		if r := c.f(c.x); !same(r, c.y) {
			t.Errorf("%s(%v) = %v, want %v", c.name, c.x, r, c.y)
		}
	}
	pows := [][3]float64{
		{nan, 0, 1}, {1, nan, nan}, {1, inf, nan}, {-1, -inf, nan}, {nz, 0.5, 0}, {-inf, 0.5, inf},
		{-8, 1.0 / 3, nan}, {nz, -1, -inf}, {nz, -2, inf}, {0, -3, inf}, {-inf, 3, -inf}, {-inf, -3, nz},
		{2, 1024, inf}, {2, -1075, 0}, {2, -1074, 0x1p-1074}, {-2, 3, -8}, {0.5, inf, 0}, {0.5, -inf, inf},
		{10, -2, 0.01}, {-3, 2, 9},
	}
	for _, p := range pows {
		if r := Pow(p[0], p[1]); !same(r, p[2]) {
			t.Errorf("pow(%v, %v) = %v, want %v", p[0], p[1], r, p[2])
		}
	}
	a2 := [][3]float64{
		{0, 0, 0}, {nz, 0, nz}, {0, nz, math.Pi}, {nz, nz, -math.Pi}, {0, -1, math.Pi}, {nz, -1, -math.Pi},
		{1, 0, math.Pi / 2}, {-1, nz, -math.Pi / 2}, {inf, inf, math.Pi / 4}, {-inf, -inf, -threePio4},
		{inf, 1, math.Pi / 2}, {1, inf, 0}, {-1, inf, nz}, {1, -inf, math.Pi}, {-1, -inf, -math.Pi}, {nan, 1, nan},
		{1, 1, math.Pi / 4}, {0x1p-1074, 1e300, 0}, {1e300, 0x1p-1074, math.Pi / 2}, {-0x1p-1074, -1, -math.Pi},
	}
	for _, p := range a2 {
		if r := Atan2(p[0], p[1]); !same(r, p[2]) {
			t.Errorf("atan2(%v, %v) = %v, want %v", p[0], p[1], r, p[2])
		}
	}
	if r := Hypot(nil); !same(r, 0) {
		t.Errorf("hypot() = %v", r)
	}
	if r := Hypot([]float64{nan, -inf}); r != inf {
		t.Errorf("hypot(NaN, -Infinity) = %v", r)
	}
	if r := Hypot([]float64{3, 4}); r != 5 {
		t.Errorf("hypot(3, 4) = %v", r)
	}
	if r := Hypot([]float64{nz}); !same(r, 0) {
		t.Errorf("hypot(-0) = %v", r)
	}
	extremes := []float64{0x1p-1074, -0x1p-1074, 0x1p-1022, 0x1.fffffffffffffp1023, -0x1.fffffffffffffp1023, 1e-300, 1e300, 0x1p20, 0x1p20 - 1, 1 - 0x1p-53, 1 + 0x1p-52, 6381956970095103 * 0x1p797}
	unary := []func(float64) float64{Sin, Cos, Tan, Asin, Acos, Atan, Sinh, Cosh, Tanh, Asinh, Acosh, Atanh, Exp, Expm1, Log, Log2, Log10, Log1p, Cbrt}
	for _, x := range extremes {
		for _, f := range unary {
			f(x)
		}
		for _, y := range extremes {
			Atan2(x, y)
			Pow(x, y)
		}
	}
}
