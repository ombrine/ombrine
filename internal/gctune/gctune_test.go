package gctune

import (
	"math"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"testing"
	"time"
)

func TestGoalPercent(t *testing.T) {
	for _, c := range []struct {
		live, floor int64
		pct, want   int
	}{
		{0, 64 << 20, 100, 6400},
		{16 << 20, 64 << 20, 100, 400},
		{24 << 20, 64 << 20, 100, 270},
		{64 << 20, 64 << 20, 100, 100},
		{500 << 20, 64 << 20, 100, 100},
		{500 << 20, 64 << 20, 150, 150},
		{1 << 10, 1 << 40, 100, 10000},
	} {
		if got := goalPercent(c.live, c.floor, c.pct); got != c.want {
			t.Errorf("goalPercent(%d, %d, %d) = %d, want %d", c.live, c.floor, c.pct, got, c.want)
		}
	}
}

func TestCapPercent(t *testing.T) {
	const M = int64(1) << 20
	for _, c := range []struct {
		live    int64
		pct     int
		maxHead int64
		minPct  int
		want    int
	}{
		{100 * M, 100, 512 * M, 25, 100},  // under the cap: unchanged
		{512 * M, 100, 512 * M, 25, 100},  // at the cap
		{1024 * M, 100, 512 * M, 25, 50},  // goal = live + 512 MB
		{1800 * M, 100, 512 * M, 25, 30},  // 28.4% rounded up
		{4096 * M, 100, 512 * M, 25, 25},  // the floor
		{16384 * M, 100, 512 * M, 25, 25}, // the floor
		{1800 * M, 100, 0, 25, 100},       // no cap
		{1800 * M, 100, -1, 25, 100},      // no cap
		{1800 * M, 20, 512 * M, 25, 20},   // never above percent
		{0, 100, 512 * M, 25, 100},
	} {
		if got := capPercent(c.live, c.pct, c.maxHead, c.minPct); got != c.want {
			t.Errorf("capPercent(%d MB, %d, %d MB, %d) = %d, want %d", c.live/M, c.pct, c.maxHead/M, c.minPct, got, c.want)
		}
	}
}

func TestDefaultMaxHeadroom(t *testing.T) {
	const G = int64(1) << 30
	for _, c := range []struct{ total, want int64 }{
		{0, 512 << 20}, {2 * G, 256 << 20}, {8 * G, 256 << 20}, {12 * G, 384 << 20}, {16 * G, 512 << 20}, {64 * G, 512 << 20},
	} {
		if got := defaultMaxHeadroom(c.total); got != c.want {
			t.Errorf("defaultMaxHeadroom(%d GB) = %d MB, want %d MB", c.total/G, got>>20, c.want>>20)
		}
	}
}

// With a large live heap the goal is live + MaxHeadroom while the user
// is idle; a load boost and recent input (Active) lift the cap.
func TestHeadroomCapRetune(t *testing.T) {
	mu.Lock()
	saved, savedTuning, savedPct, savedUntil := cfg, tuning, lastPct, boostUntil
	mu.Unlock()
	savedActive, savedStarted := activeUntil.Load(), started.Load()
	t.Cleanup(func() {
		activeUntil.Store(savedActive)
		started.Store(savedStarted)
		mu.Lock()
		if activeTimer != nil {
			activeTimer.Stop()
		}
		cfg, tuning, boostUntil = saved, savedTuning, savedUntil
		mu.Unlock()
		debug.SetGCPercent(100)
		mu.Lock()
		lastPct = savedPct
		if savedTuning {
			lastPct = 0 // (the next retune sets GOGC again)
		}
		mu.Unlock()
	})
	const M = int64(1) << 20
	keep := make([][]byte, 0, 256)
	for i := 0; i < 256; i++ { // 256 MB live
		b := make([]byte, 1<<20)
		b[0] = 1
		keep = append(keep, b)
	}
	runtime.GC()
	set := func(c Config, boosted bool) int {
		activeUntil.Store(0)
		mu.Lock()
		cfg, tuning, lastPct = c, true, 0
		boostUntil = time.Time{}
		if boosted {
			boostUntil = time.Now().Add(time.Minute)
		}
		mu.Unlock()
		retune()
		mu.Lock()
		defer mu.Unlock()
		return lastPct
	}
	base := Config{Floor: 32 * M, Percent: 100, MinPercent: 25, BoostPercent: 400, BoostMax: 64 * M}
	if pct := set(base, false); pct != 100 {
		t.Errorf("no cap: GOGC %d, want 100", pct)
	}
	capped := base
	capped.MaxHeadroom = 64 * M // 64 MB over about 256 MB live: 25%
	pct := set(capped, false)
	if pct < 25 || pct > 30 {
		t.Errorf("cap 64 MB over 256 MB live: GOGC %d, want 25..30", pct)
	}
	if b := set(capped, true); b < 110 || b > 130 {
		t.Errorf("boosted: GOGC %d, want the uncapped 100 plus the boost's 64 MB (about 25%% of live)", b)
	}
	// input lifts the cap, and it comes back when the time is up
	set(capped, false)
	started.Store(true)
	Active(time.Minute)
	mu.Lock()
	act := lastPct
	mu.Unlock()
	if act != 100 {
		t.Errorf("while the user is active: GOGC %d, want 100", act)
	}
	Active(time.Minute) // (covered by the first call: nothing to do)
	activeUntil.Store(time.Now().UnixNano() - 1)
	activeEnded()
	mu.Lock()
	idle := lastPct
	mu.Unlock()
	if idle != pct {
		t.Errorf("after the activity ended: GOGC %d, want the capped %d", idle, pct)
	}
	capped.MaxHeadroom = -1
	if pct := set(capped, false); pct != 100 {
		t.Errorf("negative cap: GOGC %d, want 100", pct)
	}
	runtime.KeepAlive(keep)
}

func TestPhysicalMemory(t *testing.T) {
	if m := physicalMemory(); m < 0 {
		t.Fatalf("physicalMemory = %d", m)
	}
}

func TestStartRetunes(t *testing.T) {
	t.Setenv("GOGC", "")
	t.Setenv("GOMEMLIMIT", "")
	Start(Config{Floor: 64 << 20, IdleAfter: 40 * time.Millisecond})
	var keep [][]byte
	for i := 0; i < 200; i++ {
		keep = append(keep, make([]byte, 64<<10))
		if i%50 == 0 {
			runtime.GC()
		}
	}
	runtime.GC()
	time.Sleep(50 * time.Millisecond) // cleanup goroutine
	mu.Lock()
	pct := lastPct
	mu.Unlock()
	if pct <= 100 {
		t.Errorf("GOGC after retune = %d, want > 100 for a small live heap", pct)
	}
	if physicalMemory() > 0 && debug.SetMemoryLimit(-1) == math.MaxInt64 {
		t.Errorf("no memory limit set")
	}
	time.Sleep(150 * time.Millisecond) // idle release runs
	runtime.KeepAlive(keep)
}

func TestBoostPercent(t *testing.T) {
	for _, c := range []struct {
		live       int64
		pct, boost int
		max        int64
		want       int
	}{
		{100 << 20, 100, 200, 384 << 20, 200},  // small heap: the full boost
		{400 << 20, 100, 200, 384 << 20, 190},  // goal +384 MB at most
		{4000 << 20, 100, 200, 384 << 20, 100}, // big heap: little extra
		{0, 100, 200, 384 << 20, 200},
		{400 << 20, 100, 50, 384 << 20, 100}, // never below the normal percent
	} {
		if got := boostPercent(c.live, c.pct, c.boost, c.max); got != c.want {
			t.Errorf("boostPercent(%d, %d, %d, %d) = %d, want %d", c.live, c.pct, c.boost, c.max, got, c.want)
		}
	}
}

// A boost raises GOGC to at least the boost value for a small heap and
// expires on its own (a long-lived page returns to the normal policy).
func TestBoostExpires(t *testing.T) {
	t.Setenv("GOGC", "")
	t.Setenv("GOMEMLIMIT", "")
	Start(Config{Floor: 64 << 20, IdleAfter: 40 * time.Millisecond})
	current := func() (pct int, boosted bool) {
		mu.Lock()
		defer mu.Unlock()
		return lastPct, time.Now().Before(boostUntil)
	}
	normal := func() int {
		metrics.Read(liveSample)
		mu.Lock()
		defer mu.Unlock()
		return goalPercent(int64(liveSample[0].Value.Uint64()), cfg.Floor, cfg.Percent)
	}
	Boost(80 * time.Millisecond)
	if pct, boosted := current(); !boosted || pct < 200 {
		t.Fatalf("while boosted: GOGC %d (boosted %v), want >= 200", pct, boosted)
	}
	Boost(10 * time.Millisecond) // shorter: does not cut the running boost
	time.Sleep(30 * time.Millisecond)
	if _, boosted := current(); !boosted {
		t.Fatalf("a shorter Boost ended the running one")
	}
	time.Sleep(150 * time.Millisecond)
	runtime.GC()
	time.Sleep(20 * time.Millisecond) // cleanup goroutine
	if pct, boosted := current(); boosted || pct != normal() {
		t.Errorf("after the boost: GOGC %d (boosted %v), want the normal %d", pct, boosted, normal())
	}
}

func TestDefaultBoostMax(t *testing.T) {
	for _, c := range []struct{ total, want int64 }{
		{0, 256 << 20},
		{1 << 30, 128 << 20},
		{4 << 30, 256 << 20},
		{8 << 30, 512 << 20},
		{64 << 30, 512 << 20},
	} {
		if got := defaultBoostMax(c.total); got != c.want {
			t.Errorf("defaultBoostMax(%d) = %d, want %d", c.total, got, c.want)
		}
	}
}

func TestPhysicalProcs(t *testing.T) {
	for _, c := range []struct{ cur, logical, cores, want int }{
		{12, 12, 6, 6},
		{16, 16, 8, 8},
		{8, 8, 8, 8},   // no SMT
		{4, 12, 6, 2},  // cgroup / affinity limited
		{3, 12, 6, 2},  // rounded up
		{1, 12, 6, 1},  // never more than allowed
		{12, 0, 0, 12}, // unknown topology
		{40, 40, 20, 20},
	} {
		if got := physicalProcs(c.cur, c.logical, c.cores); got != c.want {
			t.Errorf("physicalProcs(%d, %d, %d) = %d, want %d", c.cur, c.logical, c.cores, got, c.want)
		}
	}
	if l, c := cpuCounts(); l < 0 || c < 0 || c > l {
		t.Errorf("cpuCounts = %d, %d", l, c)
	}
}
