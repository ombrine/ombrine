package pcm

import (
	"math"
	"testing"
	"time"

	"browser/media"
)

// TestHugeTrimDurations: hostile DiscardPadding / CodecDelay values (fuzz
// crasher: DiscardPadding 2^50 ns at 48 kHz overflowed the frame
// conversion and sliced out of range) drop the output instead of
// panicking.
func TestHugeTrimDurations(t *testing.T) {
	data := make([]byte, 4*480)
	for _, dur := range []time.Duration{1 << 50, math.MaxInt64} {
		d := NewDecoder()
		if err := d.Configure(nil, 48000, 2); err != nil {
			t.Fatal(err)
		}
		if b, err := d.Decode(media.Sample{Data: data, DiscardPadding: dur}); b != nil || err != nil {
			t.Fatalf("discard %d: %v %v", dur, b, err)
		}
		d.SetCodecDelay(dur)
		if b, err := d.Decode(media.Sample{Data: data}); b != nil || err != nil {
			t.Fatalf("delay %d: %v %v", dur, b, err)
		}
	}
}
