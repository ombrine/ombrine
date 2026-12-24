package js

import "testing"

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
	} {
		if got := numberToStringRadix(c.x, c.radix); got != c.want {
			t.Errorf("(%v).toString(%d) = %q, want %q", c.x, c.radix, got, c.want)
		}
	}
}
