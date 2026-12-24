package webapi

import (
	"fmt"
	"runtime"
	"testing"
	"time"
)

// QueuedWorkersForTest returns the number of workers of w's page waiting
// for a slot and the bytes they account (worker.go queueCost).
func (w *Window) QueuedWorkersForTest() (int, int64) { return w.workerBudget().queued() }

// SetMSEBudgetLimitForTest gives the MSE budget of w's page its own
// limit (0: the default).
func (w *Window) SetMSEBudgetLimitForTest(n int64) { w.mseBudget().SetLimit(n) }

// MSEBudgetUsedForTest returns the bytes charged to the MSE budget of
// w's page.
func (w *Window) MSEBudgetUsedForTest() int64 { return w.mseBudget().Used() }

// Worker queue limits, for tests.
const (
	WorkerMaxNameForTest       = workerMaxName
	WorkerQueueMaxBytesForTest = workerQueueMaxBytes
)

// TestSyncDispatchAdmission (security re-audit W2): Background Sync
// registrations for a worker that is still starting are queued per
// registration (one dispatcher goroutine, tags coalesced, at most
// swMaxSyncTags) instead of holding two goroutines per register() call
// until the worker is ready; runEvent admits waiters before it waits.
func TestSyncDispatchAdmission(t *testing.T) {
	r := &SWRegistry{}
	reg := &swRegistration{r: r, key: SWKey{TopSite: "https://example.test", Origin: "https://example.test"}}
	v := &swVersion{reg: reg, state: "activated"}
	sw := &swWorker{r: r, v: v, ready: make(chan struct{}), h: &workerHandle{done: make(chan struct{})}}
	v.worker = sw
	reg.active = v
	runtime.GC()
	base := runtime.NumGoroutine()

	const calls = 64
	for i := 0; i < calls; i++ {
		if err := r.queueSync(reg, fmt.Sprint("tag", i%(calls/2))); err != nil {
			t.Fatalf("register %d: %v", i, err)
		}
	}
	peak := 0
	for end := time.Now().Add(100 * time.Millisecond); time.Now().Before(end); time.Sleep(time.Millisecond) {
		peak = max(peak, runtime.NumGoroutine()-base)
	}
	// one dispatcher, waiting for the worker on its own goroutine (the
	// margin covers runtime goroutines; the fanout was 2 per call)
	if peak > 4 {
		t.Fatalf("%d sync registrations for a starting worker added %d goroutines", calls, peak)
	}
	r.mu.Lock()
	queued := len(reg.syncTags)
	r.mu.Unlock()
	// a pending tag is not queued twice (the dispatcher holds the first)
	if queued > calls/2 {
		t.Fatalf("%d tags queued for %d distinct tags", queued, calls/2)
	}
	// the queue is bounded
	var err error
	for i := 0; i < swMaxSyncTags+1 && err == nil; i++ {
		err = r.queueSync(reg, fmt.Sprint("more", i))
	}
	if err != errSyncQueueFull {
		t.Fatalf("past %d pending tags: %v", swMaxSyncTags, err)
	}
	// runEvent admission: past swMaxQueued waiters it fails at once
	r.mu.Lock()
	sw.waiting += swMaxQueued
	r.mu.Unlock()
	if _, err := r.runEvent(t.Context(), v, time.Minute, func(*Window, func()) {}); err != errSWBusy {
		t.Fatalf("runEvent past the waiter cap: %v", err)
	}
	r.mu.Lock()
	sw.waiting -= swMaxQueued
	r.mu.Unlock()

	// the worker fails to start: the dispatcher drains the queue and exits
	sw.err = errSWStopped
	close(sw.ready)
	deadline := time.Now().Add(5 * time.Second)
	for {
		r.mu.Lock()
		running := reg.syncRunning
		r.mu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sync dispatcher did not exit")
		}
		time.Sleep(time.Millisecond)
	}
}
