package engine

import (
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// bfSaveState restores the cache's bounds, pressure state and
// profile-less setting when the test ends, and starts the test without
// memory pressure, on a desktop.
func bfSaveState(t *testing.T) {
	t.Helper()
	budget, entries, timeout, wait := bfProcBudget, bfMaxEntries, bfTimeout, bfMeasureWait
	floor, hold, now, lowers, base := bfBudgetFloor, bfPressureHold, bfNow, bfPressureLowers, bfMobileBase
	at := bfPressureAt.Load()
	bfMem.mu.Lock()
	mode := bfMem.mode
	bfMem.mu.Unlock()
	t.Cleanup(func() {
		bfProcBudget, bfMaxEntries, bfTimeout, bfMeasureWait = budget, entries, timeout, wait
		bfBudgetFloor, bfPressureHold, bfNow, bfPressureLowers, bfMobileBase = floor, hold, now, lowers, base
		bfPressureAt.Store(at)
		bfMem.mu.Lock()
		bfMem.mode = mode
		bfMem.mu.Unlock()
	})
	bfPressureAt.Store(nil)
	bfPressureLowers = true
}

// bfFakeClock makes the pressure period's clock a test clock and returns
// the function that advances it (goroutine-safe).
func bfFakeClock(t *testing.T) (advance func(time.Duration)) {
	t.Helper()
	start := time.Unix(1_800_000_000, 0)
	var off atomic.Int64
	bfNow = func() time.Time { return start.Add(time.Duration(off.Load())) }
	return func(d time.Duration) { off.Add(int64(d)) }
}

const (
	mib = int64(1) << 20
	gib = int64(1) << 30
)

// The automatic budget is a sixteenth of physical memory within its
// bounds, and never above what the earlier rule (a tenth, at least
// 640 MiB) gave.
func TestBFBudgetFor(t *testing.T) {
	if strconv.IntSize == 32 {
		if got := bfBudgetFor(8<<30, 192<<20); got != 192<<20 {
			t.Errorf("32-bit budget %d", got)
		}
		return
	}
	for _, c := range []struct{ total, want int64 }{
		{0, 1024 * mib},      // unknown: the default
		{-1, 1024 * mib},     // (an error value)
		{1 * gib, 256 * mib}, // the minimum
		{2 * gib, 256 * mib},
		{4 * gib, 256 * mib}, // 4 GB / 16
		{6 * gib, 384 * mib},
		{8 * gib, 512 * mib},
		{12 * gib, 768 * mib},
		{16 * gib, 1024 * mib},
		{24 * gib, 1536 * mib}, // the maximum from here
		{32 * gib, 1536 * mib},
		{64 * gib, 1536 * mib},
		{1024 * gib, 1536 * mib},
	} {
		got := bfBudgetFor(c.total, 1<<30)
		if got != c.want {
			t.Errorf("budget for %d MB = %d MB, want %d MB", c.total>>20, got>>20, c.want>>20)
		}
		if old := bfBudgetRule(c.total, 1<<30, 10, 640<<20); got > old {
			t.Errorf("budget for %d MB = %d MB, above the earlier %d MB", c.total>>20, got>>20, old>>20)
		}
	}
	if bfBudgetMin != 256<<20 || bfBudgetMax != 1536<<20 || bfBudgetDiv != 16 {
		t.Errorf("bounds %d..%d MB, 1/%d of memory", bfBudgetMin>>20, bfBudgetMax>>20, bfBudgetDiv)
	}
}

// Phones start from the rule their policy was tuned with: a tenth of
// memory, 640 MiB to 1536 MiB (scaleBudgets then scales it).
func TestBFMobileBase(t *testing.T) {
	if strconv.IntSize == 32 {
		t.Skip("64-bit budgets")
	}
	for _, c := range []struct{ total, want int64 }{
		{0, 1024 * mib},
		{3 * gib, 640 * mib},
		{8 * gib, 8 * gib / 10},
		{12 * gib, 12 * gib / 10},
		{16 * gib, 1536 * mib},
	} {
		if got := bfBudgetRule(c.total, 1<<30, 10, 640<<20); got != c.want {
			t.Errorf("phone base for %d MB = %d MB, want %d MB", c.total>>20, got>>20, c.want>>20)
		}
	}
}

// The setting and memory pressure lower the bounds: Smaller is a quarter
// of the automatic budget and two entries, pressure halves the budget,
// neither goes below the floor or above the automatic budget, and Off
// caches nothing.
func TestBFLimitsFor(t *testing.T) {
	bfSaveState(t)
	bfBudgetFloor = 128 << 20
	for _, c := range []struct {
		auto                             int64 // MiB, as the others
		smaller, pressed, smallerPressed int64
	}{
		{auto: 256, smaller: 128, pressed: 128, smallerPressed: 128},  // 4 GB
		{auto: 384, smaller: 128, pressed: 192, smallerPressed: 128},  // 6 GB
		{auto: 512, smaller: 128, pressed: 256, smallerPressed: 128},  // 8 GB
		{auto: 768, smaller: 192, pressed: 384, smallerPressed: 128},  // 12 GB
		{auto: 1024, smaller: 256, pressed: 512, smallerPressed: 128}, // 16 GB, and unknown memory
		{auto: 1536, smaller: 384, pressed: 768, smallerPressed: 192}, // 24 GB and more
		{auto: 192, smaller: 128, pressed: 128, smallerPressed: 128},  // 32-bit builds
		{auto: 96, smaller: 96, pressed: 96, smallerPressed: 96},      // below the floor: never raised
		{auto: 0, smaller: 0, pressed: 0, smallerPressed: 0},
		{auto: 1 << 20, smaller: 1 << 18, pressed: 1 << 19, smallerPressed: 1 << 17}, // (a test's 1 TiB)
	} {
		auto := c.auto * mib
		for _, k := range []struct {
			mode     BFCacheMode
			pressure bool
			want     bfLimits
		}{
			{BFCacheAuto, false, bfLimits{true, 6, auto}},
			{BFCacheAuto, true, bfLimits{true, 6, c.pressed * mib}},
			{BFCacheSmaller, false, bfLimits{true, 2, c.smaller * mib}},
			{BFCacheSmaller, true, bfLimits{true, 2, c.smallerPressed * mib}},
			{BFCacheOff, false, bfLimits{}},
			{BFCacheOff, true, bfLimits{}},
		} {
			got := bfLimitsFor(k.mode, auto, 6, k.pressure)
			if got != k.want {
				t.Errorf("auto %d MB, %s, pressure %v: %+v, want %+v", c.auto, k.mode, k.pressure, got, k.want)
			}
			if got.bytes > auto || got.entries > 6 {
				t.Errorf("auto %d MB, %s, pressure %v: %+v is above the automatic bounds", c.auto, k.mode, k.pressure, got)
			}
		}
	}
	// the entry bound of phones (3) is not raised, and one entry stays one
	if l := bfLimitsFor(BFCacheAuto, 96<<20, 3, false); l.entries != 3 {
		t.Errorf("automatic: %d entries, want the page bound 3", l.entries)
	}
	if l := bfLimitsFor(BFCacheSmaller, 96<<20, 3, false); l.entries != 2 {
		t.Errorf("smaller: %d entries, want 2", l.entries)
	}
	if l := bfLimitsFor(BFCacheSmaller, 96<<20, 1, false); l.entries != 1 {
		t.Errorf("smaller with a bound of 1: %d entries", l.entries)
	}
}

// The budget is halved for bfPressureHold after the last memory pressure
// report, then returns to normal by itself; never on phones.
func TestBFPressurePeriod(t *testing.T) {
	bfSaveState(t)
	advance := bfFakeClock(t)
	bfPressureHold = 10 * time.Minute
	if bfPressured() {
		t.Fatal("pressure before any report")
	}
	bfNotePressure()
	for _, step := range []time.Duration{0, time.Minute, 8*time.Minute + 59*time.Second} { // up to 9:59
		advance(step)
		if !bfPressured() {
			t.Fatalf("no pressure %v after the report", step)
		}
	}
	advance(time.Second) // 10:00
	if bfPressured() {
		t.Fatal("still lowered ten minutes after the report")
	}
	// a later report starts the period again from that report
	bfNotePressure()
	advance(6 * time.Minute)
	bfNotePressure()
	advance(6 * time.Minute)
	if !bfPressured() {
		t.Fatal("the second report did not extend the period")
	}
	advance(4 * time.Minute)
	if bfPressured() {
		t.Fatal("still lowered ten minutes after the last report")
	}
	// a clock that went back does not lower the budget for longer
	bfNotePressure()
	advance(-time.Hour)
	if bfPressured() {
		t.Fatal("lowered before the report's time")
	}
	advance(time.Hour)
	// phones keep their own policy
	bfPressureLowers = false
	if bfPressured() {
		t.Fatal("pressure lowers the budget on a phone")
	}
}
