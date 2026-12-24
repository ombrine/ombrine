package webapi

import (
	"testing"
	"time"
)

// TestPortDeliveryRetriedWhenWorkerQueueFull: a delivery task refused
// by a full worker loop is not counted as scheduled; it is retried, and
// a later message schedules the earlier one too (no stranded message).
func TestPortDeliveryRetriedWhenWorkerQueueFull(t *testing.T) {
	loop := newWorkerLoop()
	defer loop.shutdown()
	for i := 0; i < maxWorkerTasks; i++ {
		if !loop.post(func() {}) {
			t.Fatalf("loop full early at %d", i)
		}
	}
	h := &workerHandle{loop: loop}
	wk := &workerScope{h: h, loop: loop}
	owner := &Window{host: &workerHost{wk: wk}, wk: wk, msg: &msgState{}}
	a, b := &portCore{}, &portCore{}
	entangle(a, b)
	b.setOwner(owner, &Target{})
	b.enable()

	a.post(&message{}, nil) // refused: the loop is full
	msgMu.Lock()
	sched, retry := b.scheduled, b.retry
	msgMu.Unlock()
	if sched != 0 || !retry {
		t.Fatalf("after a refused delivery: scheduled=%d retry=%v, want 0 true", sched, retry)
	}
	// drain the fillers (the retry may post its delivery meanwhile: count
	// every task beyond the fillers as a delivery)
	popped := 0
	for loop.pop() != nil {
		popped++
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		msgMu.Lock()
		sched = b.scheduled
		msgMu.Unlock()
		if sched == 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	a.post(&message{}, nil)
	for loop.pop() != nil {
		popped++
	}
	msgMu.Lock()
	qlen, sched := len(b.queue), b.scheduled
	msgMu.Unlock()
	if ran := popped - maxWorkerTasks; qlen != 2 || sched != 2 || ran != 2 {
		t.Errorf("queued %d, scheduled %d, delivery tasks %d: want 2 2 2", qlen, sched, ran)
	}
}
