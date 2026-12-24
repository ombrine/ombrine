package webapi

import "testing"

// RES-01/RES-02: the browser-wide network buffer ceiling binds across
// page budgets.
func TestNetProcessCeiling(t *testing.T) {
	old := netProcLimit.Load()
	base := netProcUsed.Load()
	netProcLimit.Store(base + 3<<20)
	defer netProcLimit.Store(old)

	a, b := newNetBudget(), newNetBudget()
	if !a.tryCharge(2 << 20) {
		t.Fatal("first page refused under the ceiling")
	}
	if b.tryCharge(2 << 20) {
		t.Fatal("second page admitted past the browser-wide ceiling")
	}
	if !b.tryCharge(512 << 10) {
		t.Fatal("second page refused within the remaining room")
	}
	if got := netProcUsed.Load() - base; got != 2<<20+512<<10 {
		t.Errorf("process total %d", got)
	}
	// a request whose reservation does not fit waits or fails like one
	// over its page budget
	b.mu.Lock()
	free := b.freeLocked()
	b.mu.Unlock()
	if free > 512<<10 {
		t.Errorf("page free room %d ignores the ceiling", free)
	}
	a.uncharge(2 << 20)
	b.uncharge(512 << 10)
	if got := netProcUsed.Load(); got != base {
		t.Errorf("process total %d after releases, want %d", got, base)
	}
	if !b.tryCharge(2 << 20) {
		t.Error("room freed by the other page not usable")
	}
	b.uncharge(2 << 20)
}
