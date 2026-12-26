package engine

import (
	"testing"
	"time"

	"browser/internal/gctune"
)

// TestShowOutOfMemoryRecountAfterForceGC verifies that showOutOfMemory
// schedules its last Recount(true) retry strictly after gctune.ForceGCDelay()
// so it is not skipped by the process-wide forced-GC rate limiter when a
// collection just ran.
func TestShowOutOfMemoryRecountAfterForceGC(t *testing.T) {
	oldInt := gctune.ForceGCInterval()
	gctune.SetForceGCInterval(5500 * time.Millisecond)
	t.Cleanup(func() {
		gctune.SetForceGCInterval(oldInt)
		gctune.ResetForceGC()
	})
	gctune.ResetForceGC()
	gctune.ForceGC()
	ran0, _ := gctune.ForceGCStats()

	tp := newWebPage(t)
	tp.load("data:text/html,<p>oom-recount</p>")
	tp.do(func(d *Doc) {
		d.ds.p.showOutOfMemory()
	})
	deadline := time.Now().Add(6500 * time.Millisecond)
	for time.Now().Before(deadline) {
		ran, _ := gctune.ForceGCStats()
		if ran > ran0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	ran, skipped := gctune.ForceGCStats()
	t.Fatalf("Recount(true) GC did not run after ForceGCDelay(): ran=%d (was %d), skipped=%d", ran, ran0, skipped)
}

// TestAbandonInterruptsLayout verifies that Page.Abandon causes the
// document's InterruptHook (polled by layout) to report true while the
// abandoned task is still running.
func TestAbandonInterruptsLayout(t *testing.T) {
	tp := loadPage(t, `<div id=a>hello</div>`)
	var before, after bool
	tp.do(func(d *Doc) {
		ds := d.ds
		before = ds.doc.Interrupted()
		ds.p.Abandon()
		after = ds.doc.Interrupted()
	})
	if before {
		t.Fatal("document reported Interrupted before Abandon")
	}
	if !after {
		t.Fatal("document did not report Interrupted after Abandon (layout would not abort)")
	}
}
