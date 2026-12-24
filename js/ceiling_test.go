package js

import (
	"testing"
	"time"
)

// ceilingFake replaces the process-ceiling readings with fakes for one
// test and isolates the active Runtimes.
type ceilingFake struct {
	heap, live int64
	gcs        uint64
	forced     int
	now        time.Time
}

func newCeilingFake(t *testing.T, limit int64) *ceilingFake {
	f := &ceilingFake{now: time.Unix(1e9, 0)}
	oldLimit := processLimit.Load()
	oldHeap, oldLive, oldGCs, oldGC, oldNow := ceilingReadHeap, ceilingReadLive, ceilingReadGCs, ceilingGC, ceilingNow
	oldLast, oldKill := lastCeilingGC.Load(), lastCeilingKill.Load()
	activeMu.Lock()
	oldActive := activeRTs
	activeRTs = map[*Runtime]struct{}{}
	activeMu.Unlock()
	t.Cleanup(func() {
		processLimit.Store(oldLimit)
		ceilingReadHeap, ceilingReadLive, ceilingReadGCs, ceilingGC, ceilingNow = oldHeap, oldLive, oldGCs, oldGC, oldNow
		lastCeilingGC.Store(oldLast)
		lastCeilingKill.Store(oldKill)
		activeMu.Lock()
		activeRTs = oldActive
		activeMu.Unlock()
	})
	processLimit.Store(limit)
	lastCeilingGC.Store(0)
	lastCeilingKill.Store(0)
	ceilingReadHeap = func() int64 { return f.heap }
	ceilingReadLive = func() int64 { return f.live }
	ceilingReadGCs = func() uint64 { return f.gcs }
	ceilingGC = func() { f.forced++; f.gcs++ }
	ceilingNow = func() time.Time { return f.now }
	return f
}

func ceilingRuntime(usage int64, background bool) *Runtime {
	rt := New()
	rt.mem.usage.Store(usage)
	rt.SetBackground(background)
	activeMu.Lock()
	activeRTs[rt] = struct{}{}
	activeMu.Unlock()
	return rt
}

func interrupted(rt *Runtime) bool { return rt.interruptFlag.Load() == flagInterrupt }

// Garbage over the ceiling (a heap of objects over it, a live heap
// under it) forces a collection at most every ceilingGCInterval and
// never interrupts a script. The browser used to force one every
// 200 ms: a collection that never stopped on a heap of several GB.
func TestCeilingGarbageCadence(t *testing.T) {
	f := newCeilingFake(t, 4<<30)
	rt := ceilingRuntime(1<<30, true)
	f.heap, f.live = 6<<30, 3<<30
	for i := 0; i < 100; i++ { // 10 s of watcher ticks, 100 ms apart
		ceilingCheck()
		f.now = f.now.Add(100 * time.Millisecond)
	}
	if f.forced < 1 || f.forced > 2 {
		t.Errorf("%d collections forced in 10 s, want 1 or 2 (one per %v)", f.forced, ceilingGCInterval)
	}
	if interrupted(rt) {
		t.Error("a Runtime was interrupted while the live heap was under the ceiling")
	}
}

// Under the ceiling nothing happens.
func TestCeilingUnder(t *testing.T) {
	f := newCeilingFake(t, 4<<30)
	rt := ceilingRuntime(1<<30, true)
	f.heap, f.live = 3<<30, 3<<30
	ceilingCheck()
	if f.forced != 0 || interrupted(rt) {
		t.Errorf("forced %d, interrupted %v under the ceiling", f.forced, interrupted(rt))
	}
}

// A live heap over the ceiling interrupts the largest background
// Runtime first, one per completed collection.
func TestCeilingInterruptsBackgroundFirst(t *testing.T) {
	f := newCeilingFake(t, 4<<30)
	fg := ceilingRuntime(3<<30, false)
	bgSmall := ceilingRuntime(100<<20, true)
	bgBig := ceilingRuntime(1<<30, true)
	f.heap, f.live = 6<<30, 5<<30
	ceilingCheck()
	if !interrupted(bgBig) || interrupted(bgSmall) || interrupted(fg) {
		t.Fatalf("interrupted: big background %v, small background %v, foreground %v; want only the big background one",
			interrupted(bgBig), interrupted(bgSmall), interrupted(fg))
	}
	if got := bgBig.interruptReason; got != "out of memory: process heap limit exceeded" {
		t.Errorf("reason %v", got)
	}
	// no collection since: the victim's memory is not measured yet
	activeMu.Lock()
	delete(activeRTs, bgBig)
	activeMu.Unlock()
	f.now = f.now.Add(100 * time.Millisecond)
	ceilingCheck()
	if interrupted(bgSmall) {
		t.Error("a second Runtime was interrupted before a collection measured the first one's memory")
	}
	// after a collection (here: the next forced one), the next victim
	f.now = f.now.Add(ceilingGCInterval)
	ceilingCheck()
	if !interrupted(bgSmall) {
		t.Error("no Runtime interrupted after a collection with the live heap still over the ceiling")
	}
}

// A ceiling of 0 disables the check.
func TestCeilingDisabled(t *testing.T) {
	f := newCeilingFake(t, 0)
	rt := ceilingRuntime(1<<30, true)
	f.heap, f.live = 6<<30, 6<<30
	ceilingCheck()
	if f.forced != 0 || interrupted(rt) {
		t.Error("the check ran with the ceiling disabled")
	}
}
