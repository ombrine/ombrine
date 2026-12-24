package dom

import (
	"runtime/metrics"
	"testing"
	"time"

	"browser/internal/gctune"
)

func forcedGCCycles() uint64 {
	var s [1]metrics.Sample
	s[0].Name = "/gc/cycles/forced:gc-cycles"
	metrics.Read(s[:])
	return s[0].Value.Uint64()
}

// TestDOMBudgetForceGCRateLimited verifies that repeated over-budget DOM
// recounts across multiple pages (and explicit Recount(true) calls) force
// at most one GC per process-wide interval while still failing closed.
func TestDOMBudgetForceGCRateLimited(t *testing.T) {
	old := gctune.ForceGCInterval()
	gctune.SetForceGCInterval(5 * time.Second)
	gctune.ResetForceGC()
	t.Cleanup(func() {
		gctune.SetForceGCInterval(old)
		gctune.ResetForceGC()
	})

	ran0, skipped0 := gctune.ForceGCStats()
	c0 := forcedGCCycles()
	for page := 0; page < 4; page++ {
		d, b := newBudgetDoc(t, 1<<40, 200)
		hooks := 0
		b.AddExceedHook(func() { hooks++ })
		body := d.CreateElement("body")
		d.AppendChild(body)
		for i := 0; i < 300; i++ {
			body.AppendChild(d.CreateElement("div"))
		}
		if !b.Exceeded() || !d.BudgetExceeded() || hooks == 0 {
			t.Fatalf("page %d: over limit did not fail closed (exceeded=%v hooks=%d)", page, b.Exceeded(), hooks)
		}
		b.Recount(true)
	}
	c1 := forcedGCCycles()
	if delta := c1 - c0; delta > 1 {
		t.Fatalf("DOM budgets forced %d GCs within cooldown, want <= 1", delta)
	}
	// each Recount(true) asks the limiter (one runs, the others skip)
	if ran1, skipped1 := gctune.ForceGCStats(); ran1-ran0+skipped1-skipped0 < 4 {
		t.Fatalf("limiter asked %d times, want >= 4 (Recount(true) must ask it)", ran1-ran0+skipped1-skipped0)
	}
}
