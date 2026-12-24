package mse

import (
	"runtime"
	"runtime/metrics"
	"testing"
	"time"

	"browser/internal/gctune"
	"browser/media/internal/fakemedia"
)

func forcedGCCycles() uint64 {
	var s [1]metrics.Sample
	s[0].Name = "/gc/cycles/forced:gc-cycles"
	metrics.Read(s[:])
	return s[0].Value.Uint64()
}

// TestMSEBudgetForceGCRateLimited verifies that multiple page MSE
// budgets share the process-wide forced-GC limiter (at most one forced
// GC across pages within the cooldown) while rejecting over-budget
// appends with ErrQuota.
func TestMSEBudgetForceGCRateLimited(t *testing.T) {
	old := gctune.ForceGCInterval()
	gctune.SetForceGCInterval(5 * time.Second)
	gctune.ResetForceGC()
	t.Cleanup(func() {
		gctune.SetForceGCInterval(old)
		gctune.ResetForceGC()
	})

	spec := fakemedia.Spec{Video: true, FPS: 10, Duration: 4 * time.Second}
	hdr := fakemedia.Header(spec)
	seg := fakemedia.EncodeSamples(spec.Samples(0, time.Second))

	var keep []*SourceBuffer
	_, skipped0 := gctune.ForceGCStats()
	c0 := forcedGCCycles()
	for page := 0; page < 5; page++ {
		b := NewBudget()
		sb1 := newSB(t)
		keep = append(keep, sb1)
		sb1.SetBudget(b)
		if err := appendSeg(sb1, hdr); err != nil {
			t.Fatal(err)
		}
		if err := appendSeg(sb1, seg); err != nil {
			t.Fatal(err)
		}
		b.SetLimit(b.Used() + int64(len(seg))/2)
		sb2 := newSB(t)
		sb2.SetBudget(b)
		if err := appendSeg(sb2, hdr); err != nil {
			t.Fatal(err)
		}
		if err := appendSeg(sb2, seg); err != ErrQuota {
			t.Fatalf("page %d: over-budget append = %v, want ErrQuota", page, err)
		}
	}
	runtime.KeepAlive(keep)
	c1 := forcedGCCycles()
	if delta := c1 - c0; delta > 1 {
		t.Fatalf("5 MSE page budgets forced %d GCs within cooldown, want <= 1", delta)
	}
	if _, skipped1 := gctune.ForceGCStats(); skipped1-skipped0 < 4 {
		t.Fatalf("limiter skipped %d requests, want >= 4 (the budgets must ask it)", skipped1-skipped0)
	}
}
