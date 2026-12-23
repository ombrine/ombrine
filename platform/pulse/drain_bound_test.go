package pulse

import (
	"testing"
	"time"
)

// A server that reports an absurd sink latency (clamped to an hour by
// usecDuration) and never answers DRAIN must not block Drain for that
// hour: the wait is capped by maxDrainWait.
func TestDrainBoundedOnAbsurdLatency(t *testing.T) {
	shortTimeouts(t)
	old := maxDrainWait
	maxDrainWait = 200 * time.Millisecond
	t.Cleanup(func() { maxDrainWait = old })
	f := newFakeServer(t)
	f.neverDrain = true
	f.absurdLatency = true
	f.serve()
	s, err := Open(testCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Write(make([]float32, 2*480))
	// let a timing update store the absurd latency
	deadline := time.Now().Add(3 * time.Second)
	for s.sinkLatencyNow() < time.Minute && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if s.sinkLatencyNow() < time.Minute {
		t.Fatalf("sink latency %v: absurd latency reply not applied", s.sinkLatencyNow())
	}
	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- s.Drain() }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("never-completing drain returned nil")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Drain blocked past the cap")
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("drain took %v", el)
	}
}
