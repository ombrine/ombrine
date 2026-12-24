package dom

import (
	"runtime"
	"testing"
	"time"
)

// TestBudgetStaleExceededClearedByPoll: a page put over the process
// total by another page stays usable once that page closes, even if it
// charges nothing meanwhile (its innerHTML parses are refused before
// their first node: the parser only polls BudgetExceeded); while it is
// still over, a poll runs the exceed hooks as a charge does, so script
// is terminated rather than handed an error it would retry.
func TestBudgetStaleExceededClearedByPoll(t *testing.T) {
	old := ProcessBudgetLimit()
	defer SetProcessBudgetLimit(old)
	runtime.GC()
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	base := ProcessBudgetUsage()
	SetProcessBudgetLimit(base + 2000*BudgetNodeCost)
	d1, b1 := newBudgetDoc(t, 1<<40, 1<<40)
	d2, b2 := newBudgetDoc(t, 1<<40, 1<<40)
	r1 := d1.CreateElement("html")
	d1.AppendChild(r1)
	for i := 0; i < 1500; i++ {
		r1.AppendChild(d1.CreateElement("div"))
	}
	b1.Recount(false)
	r2 := d2.CreateElement("html")
	d2.AppendChild(r2)
	for i := 0; i < 600; i++ {
		r2.AppendChild(d2.CreateElement("div"))
	}
	if !b2.Exceeded() || !d2.BudgetExceeded() {
		t.Fatalf("page over the process total not exceeded (process %d)", ProcessBudgetUsage())
	}
	hooks := 0
	rm := b2.AddExceedHook(func() { hooks++ })
	defer rm()
	if !d2.BudgetExceeded() || hooks == 0 {
		t.Errorf("poll while over: exceeded %v, hooks %d (want the hooks run)", d2.BudgetExceeded(), hooks)
	}
	// the other page closes; d2 charges nothing, a poll sees it under
	b1.Close()
	if d2.BudgetExceeded() || b2.Exceeded() {
		t.Errorf("stale exceeded state after the other page closed (process %d, limit %d)", ProcessBudgetUsage(), ProcessBudgetLimit())
	}
	if d2.BudgetAbandoned() {
		t.Errorf("BudgetAbandoned without Abandon")
	}
	b2.Abandon()
	if !d2.BudgetExceeded() || !d2.BudgetAbandoned() {
		t.Errorf("abandoned page: exceeded %v abandoned %v", d2.BudgetExceeded(), d2.BudgetAbandoned())
	}
	b2.Restart()
	if d2.BudgetExceeded() {
		t.Errorf("exceeded after Restart")
	}
}
