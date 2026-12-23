package headless

import (
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

func TestManualAudioStream(t *testing.T) {
	s, err := NewManualAudioStream(ptypes.AudioConfig{SampleRate: 10000, Channels: 2, TargetLatency: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if w := s.Writable(); w != 100 {
		t.Fatalf("writable %d", w)
	}
	buf := make([]float32, 2*150)
	for i := range buf {
		buf[i] = float32(i)
	}
	done := make(chan int)
	go func() { n, _ := s.Write(buf); done <- n }()
	time.Sleep(20 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("write of 150 frames into a 100-frame buffer did not block")
	default:
	}
	if n := s.Advance(60); n != 60 {
		t.Fatalf("advance %d", n)
	}
	if n := <-done; n != 300 {
		t.Fatalf("wrote %d", n)
	}
	if p, _ := s.Position(); p != 60 {
		t.Fatalf("position %d", p)
	}
	if got := s.Latency(); got != 9*time.Millisecond {
		t.Fatalf("latency %v", got)
	}
	s.Pause()
	if s.Advance(10) != 0 {
		t.Fatal("advanced while paused")
	}
	s.Resume()
	s.Flush()
	if s.Advance(10) != 0 {
		t.Fatal("advanced after flush")
	}
	if r := s.Recorded(); len(r) != 300 || r[299] != 299 {
		t.Fatalf("recorded %d", len(r))
	}
	go func() { time.Sleep(10 * time.Millisecond); s.Close() }()
	s.Write(buf)
	s.Write(buf) // blocks until Close
	if s.Err() != ptypes.ErrAudioClosed {
		t.Fatal(s.Err())
	}
	<-s.Done()
}

func TestRealtimeAudioStream(t *testing.T) {
	const rate = 8000
	s, err := NewAudioStream(ptypes.AudioConfig{SampleRate: rate, Channels: 1, TargetLatency: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	buf := make([]float32, rate/100)
	start := time.Now()
	for i := 0; i < 30; i++ { // 300 ms
		s.Write(buf)
	}
	s.Drain()
	el := time.Since(start)
	if el < 280*time.Millisecond || el > time.Second {
		t.Errorf("300 ms of audio took %v", el)
	}
	if p, _ := s.Position(); p != 30*rate/100 {
		t.Errorf("position %d", p)
	}
	// Underrun: the clock stops.
	time.Sleep(30 * time.Millisecond)
	if p, _ := s.Position(); p != 30*rate/100 {
		t.Errorf("position moved during underrun: %d", p)
	}
	s.Lose()
	if _, err := s.Write(buf); err != ptypes.ErrAudioLost {
		t.Errorf("write after loss: %v", err)
	}
}
