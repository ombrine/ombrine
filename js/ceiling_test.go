package js

import (
	"runtime/metrics"
	"testing"
	"time"

	"browser/internal/gctune"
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
	oldHeap, oldGCs, oldForceGC := ceilingReadHeap, ceilingReadGCs, ceilingForceGC
	oldKill := lastCeilingKill.Load()
	activeMu.Lock()
	oldActive := activeRTs
	activeRTs = map[*Runtime]struct{}{}
	activeMu.Unlock()
	t.Cleanup(func() {
		processLimit.Store(oldLimit)
		ceilingReadHeap, ceilingReadGCs, ceilingForceGC = oldHeap, oldGCs, oldForceGC
		lastCeilingKill.Store(oldKill)
		activeMu.Lock()
		activeRTs = oldActive
		activeMu.Unlock()
	})
	processLimit.Store(limit)
	lastCeilingKill.Store(0)
	lim := gctune.NewLimiter(gctune.LimiterConfig{
		Interval: gctune.DefaultForceGCInterval,
		Now:      func() time.Time { return f.now },
		GC:       func() { f.forced++; f.gcs++ },
		LiveHeap: func() int64 { return f.live },
	})
	ceilingReadHeap = func() int64 { return f.heap }
	ceilingReadGCs = func() uint64 { return f.gcs }
	ceilingForceGC = lim.ForceGC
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
// under it) forces a collection at most every DefaultForceGCInterval and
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
		t.Errorf("%d collections forced in 10 s, want 1 or 2 (one per %v)", f.forced, gctune.DefaultForceGCInterval)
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
	f.now = f.now.Add(gctune.DefaultForceGCInterval)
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

// TestCeilingSharesProcessLimiter verifies that ceilingCheck uses the
// process-wide gctune limiter by default: a forced GC triggered elsewhere
// suppresses another forced GC in ceilingCheck while still reusing the
// last completed GC's live-heap figure.
func TestCeilingSharesProcessLimiter(t *testing.T) {
	oldInt := gctune.ForceGCInterval()
	gctune.SetForceGCInterval(5 * time.Second)
	gctune.ResetForceGC()
	t.Cleanup(func() {
		gctune.SetForceGCInterval(oldInt)
		gctune.ResetForceGC()
	})

	oldLimit := processLimit.Load()
	oldHeap, oldGCs := ceilingReadHeap, ceilingReadGCs
	oldKill := lastCeilingKill.Load()
	activeMu.Lock()
	oldActive := activeRTs
	activeRTs = map[*Runtime]struct{}{}
	activeMu.Unlock()
	t.Cleanup(func() {
		processLimit.Store(oldLimit)
		ceilingReadHeap, ceilingReadGCs = oldHeap, oldGCs
		lastCeilingKill.Store(oldKill)
		activeMu.Lock()
		activeRTs = oldActive
		activeMu.Unlock()
	})

	// Simulate another subsystem forcing a GC first.
	ran0, live := gctune.ForceGC()
	if !ran0 || live <= 0 {
		t.Fatalf("initial gctune.ForceGC = (%v, %d)", ran0, live)
	}
	forcedCount := func() uint64 {
		var s [1]metrics.Sample
		s[0].Name = "/gc/cycles/forced:gc-cycles"
		metrics.Read(s[:])
		return s[0].Value.Uint64()
	}
	cBefore := forcedCount()
	ranBefore, skippedBefore := gctune.ForceGCStats()

	// Set ceiling below live heap so ceilingCheck must still interrupt a
	// Runtime using the last completed GC's live-heap figure, without
	// forcing a second GC.
	processLimit.Store(max(1, live/2))
	lastCeilingKill.Store(0)
	ceilingReadHeap = func() int64 { return live * 2 }
	ceilingReadGCs = func() uint64 { return 1 }
	rt := ceilingRuntime(1<<20, true)

	ceilingCheck()

	cAfter := forcedCount()
	ranAfter, skippedAfter := gctune.ForceGCStats()
	if cAfter != cBefore {
		t.Errorf("ceilingCheck forced %d extra runtime GCs after gctune.ForceGC", cAfter-cBefore)
	}
	if ranAfter != ranBefore {
		t.Errorf("ceilingCheck forced %d extra limiter GCs after gctune.ForceGC", ranAfter-ranBefore)
	}
	if skippedAfter <= skippedBefore {
		t.Errorf("ceilingCheck did not hit the shared limiter (skipped %d -> %d)", skippedBefore, skippedAfter)
	}
	if !interrupted(rt) {
		t.Errorf("Runtime was not interrupted when live heap (%d) exceeded limit (%d)", live, processLimit.Load())
	}
}
