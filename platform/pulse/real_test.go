package pulse

import (
	"os"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// TestRealServer plays silence on the user's real server. Opt-in:
// BROWSERGO_PULSE_REAL=1 (it opens a stream on the default sink).
func TestRealServer(t *testing.T) {
	if os.Getenv("BROWSERGO_PULSE_REAL") == "" {
		t.Skip("set BROWSERGO_PULSE_REAL=1 to test against the running PulseAudio/PipeWire server")
	}
	const rate = 48000
	s, err := Open(ptypes.AudioConfig{SampleRate: rate, Channels: 2, Name: "browser-go test"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t.Logf("protocol version %d, channel %d, initial writable %d frames, sink latency %v",
		s.c.version, s.channel, s.Writable(), s.sinkLatency)

	buf := make([]float32, 2*rate/50) // 20 ms
	// Wait (bounded) for playback to start: an idle sink may take a
	// couple of seconds to resume (pacat shows the same on a null sink).
	start := time.Now()
	for {
		if _, err := s.Write(buf); err != nil {
			t.Fatal(err)
		}
		if p, _ := s.Position(); p > 0 {
			break
		}
		if time.Since(start) > 8*time.Second {
			t.Fatal("playback did not start")
		}
	}
	t.Logf("playback started after %v", time.Since(start))
	for i := 0; i < 15; i++ { // settle
		s.Write(buf)
	}
	startPos, startAt := s.Position()
	for t0 := time.Now(); time.Since(t0) < 1500*time.Millisecond; {
		if _, err := s.Write(buf); err != nil {
			t.Fatal(err)
		}
	}
	p1, at1 := s.Position()
	rateMeas := float64(p1-startPos) / at1.Sub(startAt).Seconds()
	t.Logf("measured clock rate %.1f Hz (nominal %d), latency %v", rateMeas, rate, s.Latency())
	if rateMeas < rate*0.95 || rateMeas > rate*1.05 {
		t.Errorf("clock rate %.1f off nominal %d", rateMeas, rate)
	}

	if err := s.Pause(); err != nil {
		t.Fatal(err)
	}
	pa, _ := s.Position()
	time.Sleep(300 * time.Millisecond)
	pb, _ := s.Position()
	t.Logf("paused: position %d -> %d", pa, pb)
	if pb-pa > rate/20 {
		t.Errorf("position advanced %d frames while paused", pb-pa)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := s.Resume(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := s.Write(buf); err != nil {
			t.Fatal(err)
		}
	}
	d0 := time.Now()
	if err := s.Drain(); err != nil {
		t.Fatal(err)
	}
	t.Logf("drain took %v", time.Since(d0))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(buf); err != ptypes.ErrAudioClosed {
		t.Errorf("write after close: %v", err)
	}
}
