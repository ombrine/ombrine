package opus

import (
	"math"
	"testing"
	"time"

	"browser/media"
)

// TestConcealHugeDuration: Conceal multiplied the duration before
// clamping it, so durations from 2^48 ns up wrapped int64 (a wrong amount
// or nothing). It now conceals the 1 s maximum.
func TestConcealHugeDuration(t *testing.T) {
	h, pk := loadTestPackets(t, "celt_stereo.opus")
	for _, dur := range []time.Duration{1 << 50, 1<<63 - 1<<40, math.MaxInt64} {
		d := NewDecoder()
		if err := d.Configure(h, 0, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Decode(media.Sample{Data: pk[0]}); err != nil {
			t.Fatal(err)
		}
		b, err := d.Conceal(dur)
		if err != nil || b == nil || b.Frames() != maxConceal {
			t.Fatalf("Conceal(%d): %v, %v", dur, b, err)
		}
	}
}
