package pulse

import (
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// TestDrainUpdatesPositionWithHighSinkLatency verifies that after Drain
// completes on a server reporting high sink latency (larger than the
// written clip, or larger than any trailing silence), Position reports
// all drained frames and does not regress on subsequent timing updates.
func TestDrainUpdatesPositionWithHighSinkLatency(t *testing.T) {
	f := newFakeServer(t)
	f.sinkUsec = 300000 // 300 ms sink latency
	f.serve()
	cfg := ptypes.AudioConfig{
		SampleRate:    16000,
		Channels:      1,
		Name:          "drain-pos-test",
		TargetLatency: 40 * time.Millisecond,
	}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const frames = 16000 / 5 // 200 ms (< 300 ms sink latency)
	if n, err := s.Write(make([]float32, frames)); err != nil || n != frames {
		t.Fatalf("Write: n=%d err=%v", n, err)
	}
	if err := s.Drain(); err != nil {
		t.Fatalf("Drain: %v", err)
	}
	pos, _ := s.Position()
	if pos < frames {
		t.Fatalf("Position immediately after Drain = %d, want >= %d", pos, frames)
	}
	// Subsequent timing poll returns readIndex - sinkLat (< frames);
	// Position must remain at least frames.
	time.Sleep(3 * timingInterval / 2)
	pos2, _ := s.Position()
	if pos2 < frames {
		t.Fatalf("Position after timing refresh = %d, want >= %d", pos2, frames)
	}
}
