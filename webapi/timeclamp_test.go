package webapi

import (
	"math"
	"testing"
)

// clampTimeMS: values are multiples of 100 µs, monotonic, each change is
// a step of exactly 100 µs, and within a 100 µs interval the output
// changes at most twice (at the interval's start and at its jittered,
// per-key threshold), so differences under 100 µs cannot be measured.
func TestClampTimeMS(t *testing.T) {
	for _, key := range []uint64{1, 0x9e3779b97f4a7c15, 12345678901} {
		prev := math.Inf(-1)
		changes := map[int64]int{}
		last := clampTimeMS(0, key)
		for us := int64(0); us < 200000; us += 3 {
			ms := float64(us) / 1000
			c := clampTimeMS(ms, key)
			if c < prev {
				t.Fatalf("key %d: not monotonic at %dµs: %v after %v", key, us, c, prev)
			}
			prev = c
			if r := math.Abs(c*10 - math.Round(c*10)); r > 1e-6 {
				t.Fatalf("key %d: %v is not a multiple of 100µs", key, c)
			}
			if d := c - ms; d < -0.1-1e-9 || d > 0.1+1e-9 {
				t.Fatalf("key %d: %v is more than 100µs from %v", key, c, ms)
			}
			if c != last {
				if d := c - last; math.Abs(d-0.1) > 1e-9 {
					t.Fatalf("key %d: step of %vms at %dµs", key, d, us)
				}
				changes[us/100]++
				last = c
			}
		}
		for k, n := range changes {
			if n > 2 {
				t.Fatalf("key %d: output changed %d times within [%d00µs, %d00µs)", key, n, k, k+1)
			}
		}
	}
	// the jitter: the threshold position differs between keys
	a, b := 0, 0
	for k := int64(0); k < 1000; k++ {
		if clampThreshold(k*100, 1, 100) != clampThreshold(k*100, 2, 100) {
			a++
		}
		if clampThreshold(k*100, 1, 100) < 50 {
			b++
		}
	}
	if a < 900 || b < 400 || b > 600 {
		t.Errorf("thresholds look biased: differ %d/1000, low half %d/1000", a, b)
	}
	// hostile inputs are returned unchanged
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 1e300} {
		if c := clampTimeMS(v, 7); !(c == v || (math.IsNaN(c) && math.IsNaN(v))) {
			t.Errorf("clampTimeMS(%v) = %v", v, c)
		}
	}
	if c := clampTimeMS(-0.25, 7); c > -0.2+1e-9 || c < -0.3-1e-9 {
		t.Errorf("negative time clamped to %v", c)
	}
	if c := floorResolutionMS(1735000000123.456789); math.Abs(c-1735000000123.4) > 1e-3 {
		t.Errorf("timeOrigin floor = %v", c)
	}
}
