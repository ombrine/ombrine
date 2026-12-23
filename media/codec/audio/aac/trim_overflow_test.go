package aac

import (
	"math"
	"strings"
	"testing"
	"time"

	"browser/media"
)

// TestHugeTrimDurations: hostile DiscardPadding / CodecDelay values (fuzz
// crasher: DiscardPadding 2^50 ns overflowed the frame conversion and
// sliced out of range) drop the output instead of panicking.
func TestHugeTrimDurations(t *testing.T) {
	frames := splitADTS(readTestdata(t, "sine_44k_st.aac"))
	for _, dur := range []time.Duration{1 << 50, math.MaxInt64} {
		d := NewDecoder()
		d.Configure(nil, 0, 0)
		for _, f := range frames[:3] {
			b, err := d.Decode(media.Sample{Data: f, DiscardPadding: dur})
			if err != nil && strings.Contains(err.Error(), "internal error") {
				t.Fatalf("discard %d: %v", dur, err)
			}
			if b != nil {
				t.Fatalf("discard %d: %d frames survived", dur, b.Frames())
			}
		}
		d.SetCodecDelay(dur)
		for _, f := range frames[:3] {
			if b, err := d.Decode(media.Sample{Data: f}); b != nil || err != nil {
				t.Fatalf("delay %d: %v %v", dur, b, err)
			}
		}
	}
}
