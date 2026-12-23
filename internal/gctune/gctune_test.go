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
