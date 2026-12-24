package webapi

import (
	"image"
	"runtime"
	"runtime/metrics"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"browser/internal/gctune"
)

func forcedGCCyclesForTest() uint64 {
	var s [1]metrics.Sample
	s[0].Name = "/gc/cycles/forced:gc-cycles"
	metrics.Read(s[:])
	return s[0].Value.Uint64()
}

// TestBudgetForceGCRateLimited verifies that canvas, Web Audio,
// WebCodecs and network budgets all share the process-wide forced-GC
// limiter (at most one forced GC per cooldown window across all
// subsystems and tabs) and still fail closed on over-budget requests.
func TestBudgetForceGCRateLimited(t *testing.T) {
	oldInt := gctune.ForceGCInterval()
	gctune.SetForceGCInterval(5 * time.Second)
	gctune.ResetForceGC()
	t.Cleanup(func() {
		gctune.SetForceGCInterval(oldInt)
		gctune.ResetForceGC()
	})

	t.Cleanup(SetCanvasBudgetForTest(100 * 100))

	w := &Window{cv: &canvasState{bitmaps: map[weak.Pointer[image.RGBA]]struct{}{}}}
	t.Cleanup(func() {
		waBudgetMu.Lock()
		delete(waAccts, w)
		waBudgetMu.Unlock()
	})

	_, skipped0 := gctune.ForceGCStats()
	c0 := forcedGCCyclesForTest()

	// 1. Canvas reservePixels: fill budget, then fail closed 10 times.
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	w.trackBitmap(img)
	for i := 0; i < 10; i++ {
		if w.reservePixels(100*100, nil) {
			t.Fatalf("canvas attempt %d succeeded over budget", i)
		}
	}
	runtime.KeepAlive(img)

	// 2. Web Audio waFits: fill window budget with a live entry, then fail closed 10 times.
	alive := true
	w.waCharge(waWindowBudget, func() bool { return alive })
	t.Cleanup(func() {
		alive = false
		waBudgetMu.Lock()
		waPruneLocked()
		waBudgetMu.Unlock()
	})
	for i := 0; i < 10; i++ {
		if w.waFits(64 << 10) {
			t.Fatalf("webaudio attempt %d succeeded over budget", i)
		}
	}

	// 3. WebCodecs wcBudget.charge: fill budget, then fail closed 10 times.
	wcb := &wcBudget{used: wcFrameBudget}
	for i := 0; i < 10; i++ {
		if wcb.charge(4096) {
			t.Fatalf("webcodecs attempt %d succeeded over budget", i)
		}
	}

	// 4. NetBudget chargeSync across 5 distinct page budgets (tabs).
	for tab := 0; tab < 5; tab++ {
		nb := newNetBudget()
		nb.limit = 1 << 20
		if !nb.tryCharge(1 << 20) {
			t.Fatalf("tab %d: initial charge failed", tab)
		}
		t.Cleanup(func() { nb.uncharge(1 << 20) })
		for i := 0; i < 4; i++ {
			if nb.chargeSync(512 << 10) {
				t.Fatalf("tab %d chargeSync %d succeeded over budget", tab, i)
			}
		}
	}

	c1 := forcedGCCyclesForTest()
	if delta := c1 - c0; delta > 1 {
		t.Fatalf("forced %d GCs across canvas/webaudio/webcodecs/netbudget within cooldown, want <= 1", delta)
	}
	if _, skipped1 := gctune.ForceGCStats(); skipped1-skipped0 < 29 {
		t.Fatalf("limiter skipped %d requests, want >= 29 (every budget must ask it)", skipped1-skipped0)
	}
}

// TestNetCollectWaitsForLimiter: a blocked request does not force a
// collection during the limiter's cooldown; it waits for the next one
// the limit allows, then fails closed if it still does not fit.
func TestNetCollectWaitsForLimiter(t *testing.T) {
	oldInt := gctune.ForceGCInterval()
	gctune.SetForceGCInterval(400 * time.Millisecond)
	gctune.ResetForceGC()
	t.Cleanup(func() {
		gctune.SetForceGCInterval(oldInt)
		gctune.ResetForceGC()
	})
	nb := newNetBudget()
	nb.limit = 1 << 20
	if !nb.tryCharge(1 << 20) {
		t.Fatal("initial charge failed")
	}
	t.Cleanup(func() { nb.uncharge(1 << 20) })
	ran := false
	for try := 0; try < 3 && !ran; try++ { // (a collect goroutine of an earlier test may take the slot)
		gctune.ResetForceGC()
		ran, _ = gctune.ForceGC()
	}
	if !ran {
		t.Fatal("first ForceGC was rate-limited")
	}
	var rejected atomic.Int64
	done := make(chan error, 1)
	tk := &netTicket{
		b:      nb,
		need:   netMinReserve,
		state:  ticketQueued,
		reject: func(err error) { rejected.Add(1); done <- err },
	}
	nb.mu.Lock()
	nb.queue = append(nb.queue, tk)
	nb.mu.Unlock()
	time.Sleep(gctune.DefaultFresh + 20*time.Millisecond) // past the window in which that collection counts as fresh
	c0 := forcedGCCyclesForTest()
	nb.collect()
	select {
	case err := <-done:
		t.Fatalf("ticket failed during the cooldown (%v), want it to wait", err)
	case <-time.After(150 * time.Millisecond):
	}
	if d := forcedGCCyclesForTest() - c0; d != 0 {
		t.Fatalf("collect forced %d GCs during the cooldown", d)
	}
	select {
	case err := <-done:
		if err != errNetBudget {
			t.Fatalf("reject = %v, want errNetBudget", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked ticket was not failed after the cooldown")
	}
	if d := forcedGCCyclesForTest() - c0; d < 1 {
		t.Fatal("collect did not force a collection once the cooldown ended")
	}
	if rejected.Load() != 1 {
		t.Fatalf("rejected = %d, want 1", rejected.Load())
	}
}
