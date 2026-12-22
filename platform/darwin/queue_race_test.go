package darwin

import (
	"os"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// Reproducer for the hang filed in TODO.md ("Race/flake findings (lab)"):
// TestEventQueueBounded uses newEventQueue (forwarder running), so the
// forwarder may already have taken a batch out of q.items when the test
// truncates q.items[:softQueueLimit] while holding q.mu. If fewer than
// softQueueLimit items are left, the slice expression panics with q.mu
// held, and the deferred q.close() then blocks forever in q.mu.Lock: the
// test binary hangs until -timeout instead of failing (seen under -race
// with -cpu 1,2,8 in the lab). This reproduces the interleaving
// deterministically. Run with BROWSER_RACE_REPRO=1.
func TestRaceEventQueueBoundedAssumption(t *testing.T) {
	if os.Getenv("BROWSER_RACE_REPRO") == "" {
		t.Skip("set BROWSER_RACE_REPRO=1 (lab reproducer)")
	}
	q := newIdleQueue(0)
	q.push(ptypes.KeyEvent{Key: "a", Down: true})
	go q.run()
	// the forwarder takes the batch and blocks sending on the unbuffered out
	deadline := time.Now().Add(5 * time.Second)
	for {
		q.mu.Lock()
		n := len(q.items)
		q.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("forwarder did not take the batch")
		}
		time.Sleep(time.Millisecond)
	}
	for i := 0; i < 100; i++ {
		q.push(ptypes.KeyEvent{Key: "b", Down: i%2 == 0})
	}
	q.mu.Lock()
	n := len(q.items)
	q.mu.Unlock()
	if n < softQueueLimit {
		t.Errorf("q.items has %d < softQueueLimit=%d items once the forwarder drained a batch: "+
			"TestEventQueueBounded's q.items[:softQueueLimit] panics with q.mu held and its deferred close() deadlocks", n, softQueueLimit)
	}
	done := make(chan struct{})
	go func() { q.close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("close hung")
	}
}
