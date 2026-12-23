package stretch

import (
	"math"
	"testing"
)

// TestTinyRateBounded: a tiny positive rate (fuzz crasher: 1e-12) used to
// make the muted path emit input/rate frames of silence, an allocation
// that overflowed; rates are clamped to [1/16, 16].
func TestTinyRateBounded(t *testing.T) {
	for _, r := range []float64{1e-12, math.SmallestNonzeroFloat64, 1e300} {
		s := New(1, 48000)
		s.SetRate(r)
		if got := s.Rate(); got < minRate || got > maxRate {
			t.Fatalf("SetRate(%g): rate %g", r, got)
		}
		out := s.Process(nil, make([]float32, 2700))
		if len(out) > 16*2700 {
			t.Fatalf("SetRate(%g): %d output frames for 2700 input frames", r, len(out))
		}
	}
}
