package vorbis

import (
	"math"
	"testing"
	"time"

	"browser/media"
)

// TestHugeTrimDurations: a hostile DiscardPadding (fuzz crasher: 2^51 ns
// overflowed the frame conversion to a negative drop and sliced out of
// range) drops the output instead of panicking.
func TestHugeTrimDurations(t *testing.T) {
	pkts, _ := oggPackets(readTestdata(t, "st44q5.ogg"))
	cfg := XiphLace(pkts[0], pkts[1], pkts[2])
	for _, dur := range []time.Duration{1 << 51, math.MaxInt64} {
		d := NewDecoder()
		if err := d.Configure(cfg, 44100, 2); err != nil {
			t.Fatal(err)
		}
		d.Decode(media.Sample{Data: pkts[3]})
		if b, err := d.Decode(media.Sample{Data: pkts[4], DiscardPadding: dur}); b != nil || err != nil {
			t.Fatalf("discard %d: %v %v", dur, b, err)
		}
	}
}
