package flac_test

import (
	"math"
	"testing"
	"time"

	"browser/media/codec/audio/flac"
)

// TestHugeTrimDurations: hostile DiscardPadding / CodecDelay values (fuzz
// crasher: DiscardPadding 2^50 ns overflowed the frame conversion and
// sliced out of range) drop the output instead of panicking.
func TestHugeTrimDurations(t *testing.T) {
	tr, smp := frames(t, readTestdata(t, "flac16_ms.flac"))
	for _, dur := range []time.Duration{1 << 50, math.MaxInt64} {
		dec := flac.NewDecoder()
		dec.Configure(tr.Config, tr.SampleRate, tr.Channels)
		s := smp[0]
		s.DiscardPadding = dur
		if b, err := dec.Decode(s); b != nil || err != nil {
			t.Fatalf("discard %d: %v %v", dur, b, err)
		}
		dec.SetCodecDelay(dur)
		if b, err := dec.Decode(smp[0]); b != nil || err != nil {
			t.Fatalf("delay %d: %v %v", dur, b, err)
		}
	}
}
