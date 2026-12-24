package gctune

import (
	"runtime"
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func forcedGCCycles() uint64 {
	var s [1]metrics.Sample
	s[0].Name = "/gc/cycles/forced:gc-cycles"
	metrics.Read(s[:])
	return s[0].Value.Uint64()
}

func TestLimiterTiming(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var gcs, frees int
	live := int64(128 << 20)
	lim := NewLimiter(LimiterConfig{
		Interval: 5 * time.Second,
		Now:      func() time.Time { return now },
		GC:       func() { gcs++; live -= 16 << 20 },
		FreeOS:   func() { frees++; live -= 8 << 20 },
		LiveHeap: func() int64 { return live },
	})

	// First call runs immediately and returns post-GC live heap.
	ran, got := lim.ForceGC()
	if !ran || gcs != 1 || got != 112<<20 {
		t.Fatalf("first ForceGC = (%v, %d), gcs=%d; want (true, %d), 1", ran, got, gcs, 112<<20)
	}

	// Calls before the interval elapses skip GC and return the latest live-heap figure.
	now = now.Add(4*time.Second + 999*time.Millisecond)
	live = 96 << 20 // e.g. an automatic GC updated /gc/heap/live:bytes
	ran, got = lim.ForceGC()
	if ran || gcs != 1 || got != 96<<20 {
		t.Fatalf("within interval ForceGC = (%v, %d), gcs=%d; want (false, %d), 1", ran, got, gcs, 96<<20)
	}

	// FreeOSMemory shares the same cooldown window as ForceGC.
	ran, got = lim.FreeOSMemory()
	if ran || frees != 0 || got != 96<<20 {
		t.Fatalf("within interval FreeOSMemory = (%v, %d), frees=%d; want (false, %d), 0", ran, got, frees, 96<<20)
	}

	// At exactly the interval boundary, FreeOSMemory runs and resets the window.
	now = now.Add(time.Millisecond)
	ran, got = lim.FreeOSMemory()
	if !ran || frees != 1 || got != 88<<20 {
		t.Fatalf("at boundary FreeOSMemory = (%v, %d), frees=%d; want (true, %d), 1", ran, got, frees, 88<<20)
	}

	// ForceGC immediately after FreeOSMemory is rate-limited.
	now = now.Add(2 * time.Second)
	ran, got = lim.ForceGC()
	if ran || gcs != 1 || got != 88<<20 {
		t.Fatalf("after FreeOSMemory ForceGC = (%v, %d), gcs=%d; want (false, %d), 1", ran, got, gcs, 88<<20)
	}

	// After the full interval elapses, ForceGC runs again.
	now = now.Add(3 * time.Second)
	ran, got = lim.ForceGC()
	if !ran || gcs != 2 || got != 72<<20 {
		t.Fatalf("next window ForceGC = (%v, %d), gcs=%d; want (true, %d), 2", ran, got, gcs, 72<<20)
	}

	r, s := lim.Stats()
	if r != 3 || s != 3 {
		t.Fatalf("Stats() = (%d, %d), want (3, 3)", r, s)
	}
}

func TestLimiterZeroClock(t *testing.T) {
	// A clock starting at the zero time.Time{} must still rate-limit the second call.
	var now time.Time
	var gcs int
	lim := NewLimiter(LimiterConfig{
		Interval: 5 * time.Second,
		Now:      func() time.Time { return now },
		GC:       func() { gcs++ },
		LiveHeap: func() int64 { return 42 },
	})
	if ran, _ := lim.ForceGC(); !ran || gcs != 1 {
		t.Fatalf("first call at zero time: ran=%v gcs=%d", ran, gcs)
	}
	if ran, _ := lim.ForceGC(); ran || gcs != 1 {
		t.Fatalf("second call at zero time was not rate-limited: ran=%v gcs=%d", ran, gcs)
	}
	now = now.Add(5 * time.Second)
	if ran, _ := lim.ForceGC(); !ran || gcs != 2 {
		t.Fatalf("call after interval from zero time: ran=%v gcs=%d", ran, gcs)
	}
}

func TestLimiterConfigurableAndReset(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var gcs int
	lim := NewLimiter(LimiterConfig{
		// Zero Interval uses DefaultForceGCInterval.
		Now:      func() time.Time { return now },
		GC:       func() { gcs++ },
		LiveHeap: func() int64 { return 1 },
	})
	if got := lim.Interval(); got != DefaultForceGCInterval {
		t.Fatalf("default Interval = %v, want %v", got, DefaultForceGCInterval)
	}
	lim.ForceGC()
	now = now.Add(2 * time.Second)
	if ran, _ := lim.ForceGC(); ran {
		t.Fatal("ran before default 5s interval")
	}

	// Shortening the interval takes effect immediately.
	lim.SetInterval(2 * time.Second)
	if ran, _ := lim.ForceGC(); !ran || gcs != 2 {
		t.Fatalf("after SetInterval(2s): ran=%v gcs=%d", ran, gcs)
	}

	// Reset allows immediate collection even within the interval.
	lim.Reset()
	if ran, _ := lim.ForceGC(); !ran || gcs != 3 {
		t.Fatalf("after Reset: ran=%v gcs=%d", ran, gcs)
	}

	// Non-positive interval disables rate limiting.
	lim.SetInterval(0)
	if got := lim.Interval(); got != 0 {
		t.Fatalf("Interval after SetInterval(0) = %v, want 0", got)
	}
	for i := 0; i < 3; i++ {
		if ran, _ := lim.ForceGC(); !ran {
			t.Fatalf("call %d did not run with interval disabled", i)
		}
	}
	if gcs != 6 {
		t.Fatalf("gcs = %d, want 6", gcs)
	}

	// Negative interval in LimiterConfig also disables rate limiting.
	limOff := NewLimiter(LimiterConfig{
		Interval: -1,
		Now:      func() time.Time { return now },
		GC:       func() { gcs++ },
		LiveHeap: func() int64 { return 1 },
	})
	if limOff.Interval() != 0 {
		t.Fatalf("negative config interval = %v, want 0", limOff.Interval())
	}
}

func TestLimiterConcurrency(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var mu sync.Mutex
	var gcs atomic.Int64
	inGC := make(chan struct{})
	releaseGC := make(chan struct{})

	lim := NewLimiter(LimiterConfig{
		Interval: 5 * time.Second,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
		GC: func() {
			gcs.Add(1)
			close(inGC)
			<-releaseGC
		},
		FreeOS: func() {
			gcs.Add(1)
		},
		LiveHeap: func() int64 { return 64 << 20 },
	})

	// Start one ForceGC that blocks inside GC.
	firstDone := make(chan bool, 1)
	go func() {
		ran, _ := lim.ForceGC()
		firstDone <- ran
	}()
	<-inGC

	// 31 concurrent callers arriving while GC is in flight must return
	// immediately with (false, live) without waiting for releaseGC.
	const peers = 31
	var wg sync.WaitGroup
	wg.Add(peers)
	for i := 0; i < peers; i++ {
		free := i%2 == 0
		go func() {
			defer wg.Done()
			var ran bool
			var live int64
			if free {
				ran, live = lim.FreeOSMemory()
			} else {
				ran, live = lim.ForceGC()
			}
			if ran {
				t.Errorf("concurrent caller ran GC while another was in flight")
			}
			if live != 64<<20 {
				t.Errorf("concurrent caller live = %d, want %d", live, 64<<20)
			}
		}()
	}
	donePeers := make(chan struct{})
	go func() {
		wg.Wait()
		close(donePeers)
	}()
	select {
	case <-donePeers:
	case <-time.After(2 * time.Second):
		close(releaseGC)
		t.Fatal("concurrent callers blocked waiting for in-flight GC")
	}

	// Finish the in-flight GC after simulating a 400 ms pause.
	mu.Lock()
	now = now.Add(400 * time.Millisecond)
	mu.Unlock()
	close(releaseGC)
	if ran := <-firstDone; !ran {
		t.Fatal("first caller did not run GC")
	}
	if gcs.Load() != 1 {
		t.Fatalf("gcs = %d, want 1", gcs.Load())
	}

	// Cooldown is measured from completion (t0 + 400ms), so t0 + 5s is still within 5s.
	mu.Lock()
	now = now.Add(4*time.Second + 999*time.Millisecond)
	mu.Unlock()
	if ran, _ := lim.FreeOSMemory(); ran {
		t.Fatal("ran before 5s elapsed after completion")
	}
	mu.Lock()
	now = now.Add(time.Millisecond)
	mu.Unlock()
	if ran, _ := lim.FreeOSMemory(); !ran || gcs.Load() != 2 {
		t.Fatalf("did not run after cooldown from completion: ran=%v gcs=%d", ran, gcs.Load())
	}
}

func TestLimiterPanicRecovery(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	shouldPanic := true
	lim := NewLimiter(LimiterConfig{
		Interval: time.Second,
		Now:      func() time.Time { return now },
		GC: func() {
			if shouldPanic {
				panic("boom")
			}
		},
		LiveHeap: func() int64 { return 0 },
	})
	func() {
		defer func() { _ = recover() }()
		lim.ForceGC()
	}()
	shouldPanic = false
	// Within cooldown: skipped, not wedged inFlight.
	if ran, _ := lim.ForceGC(); ran {
		t.Fatal("expected cooldown after panic")
	}
	now = now.Add(time.Second)
	if ran, _ := lim.ForceGC(); !ran {
		t.Fatal("limiter remained wedged after panic")
	}
}

func TestProcessForceGCAndLiveHeap(t *testing.T) {
	old := ForceGCInterval()
	SetForceGCInterval(5 * time.Second)
	ResetForceGC()
	t.Cleanup(func() {
		SetForceGCInterval(old)
		ResetForceGC()
	})

	// (a release timer of an earlier test may take the slot first)
	var c0 uint64
	var ran bool
	var live int64
	for try := 0; try < 3 && !ran; try++ {
		ResetForceGC()
		c0 = forcedGCCycles()
		ran, live = ForceGC()
	}
	if !ran {
		t.Fatal("first process ForceGC did not run")
	}
	if live <= 0 {
		t.Errorf("LiveHeap = %d, want > 0", live)
	}
	// within DefaultFresh of it, callers recheck on its result
	if r, _ := ForceGC(); !r {
		t.Error("ForceGC right after a collection did not report it")
	}
	time.Sleep(DefaultFresh + 50*time.Millisecond)
	for i := 0; i < 10; i++ {
		if r, l := ForceGC(); r || l <= 0 {
			t.Fatalf("call %d within interval: ran=%v live=%d", i, r, l)
		}
		if r, l := FreeOSMemory(); r || l <= 0 {
			t.Fatalf("FreeOSMemory %d within interval: ran=%v live=%d", i, r, l)
		}
	}
	c1 := forcedGCCycles()
	if c1-c0 != 1 {
		t.Errorf("forced GC cycles delta = %d, want 1", c1-c0)
	}
	// Ensure LiveHeap works directly without forcing a GC.
	if got := LiveHeap(); got <= 0 {
		t.Errorf("LiveHeap() = %d, want > 0", got)
	}
	runtime.KeepAlive(live)
}

func TestLimiterDelay(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	lim := NewLimiter(LimiterConfig{
		Interval: 5 * time.Second,
		Now:      func() time.Time { return now },
		GC:       func() {},
		LiveHeap: func() int64 { return 0 },
	})
	if d := lim.Delay(); d != 0 {
		t.Fatalf("fresh limiter Delay = %v, want 0", d)
	}
	lim.ForceGC()
	now = now.Add(2 * time.Second)
	if d := lim.Delay(); d != 3*time.Second {
		t.Fatalf("Delay 2 s after a collection = %v, want 3s", d)
	}
	now = now.Add(4 * time.Second)
	if d := lim.Delay(); d != 0 {
		t.Fatalf("Delay after the interval = %v, want 0", d)
	}
	lim.SetInterval(0)
	lim.ForceGC()
	if d := lim.Delay(); d != 0 {
		t.Fatalf("Delay with limiting disabled = %v, want 0", d)
	}
}

func TestLimiterFreshAndInFlight(t *testing.T) {
	var mu sync.Mutex
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	release := make(chan struct{})
	var gcs atomic.Int32
	lim := NewLimiter(LimiterConfig{
		Interval: 5 * time.Second,
		Fresh:    100 * time.Millisecond,
		Now:      clock,
		GC:       func() { gcs.Add(1); <-release },
		FreeOS:   func() {},
		LiveHeap: func() int64 { return 1 },
	})
	first := make(chan bool)
	go func() { r, _ := lim.ForceGC(); first <- r }()
	for lim.Delay() != inFlightDelay {
		time.Sleep(time.Millisecond)
	}
	// a caller arriving during the collection waits for it
	second := make(chan bool)
	go func() { r, _ := lim.ForceGC(); second <- r }()
	// FreeOSMemory does not wait (a plain collection returns no pages)
	if r, _ := lim.FreeOSMemory(); r {
		t.Error("FreeOSMemory during a collection reported one")
	}
	select {
	case <-second:
		t.Fatal("caller did not wait for the running collection")
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if !<-first || !<-second {
		t.Fatal("the collection was not reported to both callers")
	}
	if r, _ := lim.ForceGC(); !r {
		t.Error("caller right after the collection: not reported")
	}
	advance(150 * time.Millisecond)
	if r, _ := lim.ForceGC(); r {
		t.Error("caller after the fresh window: reported a collection")
	}
	if n := gcs.Load(); n != 1 {
		t.Errorf("%d collections ran, want 1", n)
	}
}
