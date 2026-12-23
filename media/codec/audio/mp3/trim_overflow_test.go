package mp3_test

import (
	"math"
	"testing"
	"time"

	"browser/media/codec/audio/mp3"
	mp3c "browser/media/container/mp3"
)

// TestHugeTrimDurations: hostile DiscardPadding / CodecDelay values (fuzz
// crasher: DiscardPadding 2^50 ns overflowed the frame conversion and
// sliced out of range) drop the output instead of panicking.
func TestHugeTrimDurations(t *testing.T) {
	dmx, err := mp3c.Open(memSource(testdata(t, "sine_44k_st.mp3")))
	if err != nil {
		t.Fatal(err)
	}
	tr := dmx.Tracks()[0]
	s, err := dmx.ReadSample()
	if err != nil {
		t.Fatal(err)
	}
	for _, dur := range []time.Duration{1 << 50, math.MaxInt64} {
		dec := mp3.NewDecoder()
		if err := dec.Configure(tr.Config, tr.SampleRate, tr.Channels); err != nil {
			t.Fatal(err)
		}
		s.DiscardPadding = dur
		if b, err := dec.Decode(s); b != nil || err != nil {
			t.Fatalf("discard %d: %v %v", dur, b, err)
		}
		s.DiscardPadding = 0
		dec.SetCodecDelay(dur)
		if b, err := dec.Decode(s); b != nil || err != nil {
			t.Fatalf("delay %d: %v %v", dur, b, err)
		}
	}
}
