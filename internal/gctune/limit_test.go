package gctune

import (
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"testing"
	"time"
)

func TestFollowLimit(t *testing.T) {
	const M, G = int64(1) << 20, int64(1) << 30
	soft, hard := 1*G, 1600*M
	for _, c := range []struct {
		name          string
		live, nonHeap int64
		min, max      int64
	}{
		{"small heap", 200 * M, 50 * M, soft, soft},
		{"fits with headroom", 700 * M, 100 * M, soft, soft},
		// 900 + 180 + 100 = 1180, +3%: about 1217, in 32 MB steps
		{"live near the limit", 900 * M, 100 * M, 1200 * M, 1248 * M},
		// a phone with 2 GB live: the hard limit
		{"live over the hard limit", 2 * G, 200 * M, hard, hard},
		{"tiny live, huge overhead", 10 * M, 1100 * M, 1100 * M, 1216 * M},
	} {
		got := followLimit(soft, hard, heapReading{live: c.live, nonHeap: c.nonHeap}, 32*M)
		if got < c.min || got > c.max {
			t.Errorf("%s: followLimit = %d MB, want %d..%d MB", c.name, got>>20, c.min>>20, c.max>>20)
		}
		if got != soft && got != hard && got%limitStep != 0 {
			t.Errorf("%s: %d is not a multiple of the step", c.name, got)
		}
		// the heap goal the runtime derives from it leaves the collector
		// room: at least a tenth of the live heap, unless at the hard limit
		if got != hard && got > soft {
			if room := got - got/32 - c.nonHeap - c.live; room < c.live/10 {
				t.Errorf("%s: only %d MB of room over a live heap of %d MB", c.name, room>>20, c.live>>20)
			}
		}
	}
	if got := followLimit(0, 0, heapReading{live: G}, 32*M); got != 0 {
		t.Errorf("no limit: %d", got)
	}
	// monotonic: a larger live heap never lowers the limit
	prev := int64(0)
	for live := int64(0); live < 3*G; live += 37 * M {
		l := followLimit(soft, hard, heapReading{live: live, nonHeap: 80 * M}, 32*M)
		if l < prev || l < soft || l > hard {
			t.Fatalf("live %d MB: limit %d MB after %d MB", live>>20, l>>20, prev>>20)
		}
		prev = l
	}
}

func TestMobileHardLimit(t *testing.T) {
	const G = int64(1) << 30
	for _, total := range []int64{3 * G, 4 * G, 6 * G, 8 * G, 12 * G} {
		soft := mobileLimit(total, 256, false)
		hard := min(int64(float64(soft)*mobileHardRatio), total/100*mobileHardPct)
		// the governor acts (0.85 x soft) well before the hard limit,
		// and the hard limit leaves the system more than half the memory
		if hard <= soft || float64(hard) > 0.46*float64(total) || float64(soft)*0.85 > 0.6*float64(hard) {
			t.Errorf("%d GB: soft %d MB, hard %d MB", total>>30, soft>>20, hard>>20)
		}
	}
}

func TestReleaseLimited(t *testing.T) {
	releaseState.mu.Lock()
	releaseState.last, releaseState.pending = time.Time{}, false
	releaseState.mu.Unlock()
	runs := 0
	var timers []func()
	var waits []time.Duration
	after := func(d time.Duration, f func()) { waits = append(waits, d); timers = append(timers, f) }
	now := time.Now()
	releaseLimited(now, func() { runs++ }, after)
	if runs != 1 || len(timers) != 0 {
		t.Fatalf("first call: %d runs, %d timers", runs, len(timers))
	}
	// a burst right after: one deferred run in all
	for i := 1; i <= 5; i++ {
		releaseLimited(now.Add(time.Duration(i)*time.Second), func() { runs++ }, after)
	}
	if runs != 1 || len(timers) != 1 {
		t.Fatalf("burst: %d runs, %d timers", runs, len(timers))
	}
	if waits[0] < 8*time.Second || waits[0] > releaseEvery {
		t.Fatalf("deferred by %v", waits[0])
	}
	timers[0]()
	if runs != 2 {
		t.Fatalf("deferred run: %d runs", runs)
	}
	// long after: at once again
	releaseState.mu.Lock()
	last := releaseState.last
	releaseState.mu.Unlock()
	releaseLimited(last.Add(releaseEvery+time.Second), func() { runs++ }, after)
	if runs != 3 || len(timers) != 1 {
		t.Fatalf("later call: %d runs, %d timers", runs, len(timers))
	}
}

// With a limit below the live heap, the runtime's limit follows the
// heap (the collector does not run back to back), SoftLimit stays the
// policy's, and the limit comes back down with the heap.
func TestLimitFollowsLiveHeap(t *testing.T) {
	mu.Lock()
	savedOurs, savedSoft, savedRatio, savedMax, savedCur := limitOurs, softLimit, hardRatio, hardMax, curLimit
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		limitOurs, softLimit, hardRatio, hardMax, curLimit = savedOurs, savedSoft, savedRatio, savedMax, savedCur
		mu.Unlock()
		if savedOurs {
			setRuntimeLimit(savedCur)
		} else {
			setRuntimeLimit(1<<63 - 1)
		}
	})
	const M = int64(1) << 20
	base := readHeap()
	soft := base.live + base.nonHeap + 256*M // (room for the floor: the small heap fits)
	installLimit(soft, 100, 0)
	keep := make([][]byte, 0, 512)
	for i := 0; i < 512; i++ { // 512 MB live: far over the soft limit
		b := make([]byte, 1<<20)
		b[0] = 1
		keep = append(keep, b)
	}
	collect := func() {
		runtimeGC()
		mu.Lock()
		retuneLimit()
		mu.Unlock()
	}
	collect()
	mu.Lock()
	cur := curLimit
	mu.Unlock()
	if cur < soft+256*M {
		t.Fatalf("limit %d MB with 512 MB live over a soft limit of %d MB", cur>>20, soft>>20)
	}
	if SoftLimit() != soft {
		t.Fatalf("SoftLimit = %d, want %d", SoftLimit(), soft)
	}
	if OverHardLimit() {
		t.Fatal("over a hard limit of 100 x soft")
	}
	// allocating a tenth of the live heap now takes few cycles
	c0 := gcCycles()
	var sink []byte
	for i := 0; i < 50*16; i++ {
		sink = make([]byte, 64<<10)
	}
	_ = sink
	if n := gcCycles() - c0; n > 4 {
		t.Errorf("%d collections while allocating 50 MB over a 512 MB live heap", n)
	}
	for i := range keep {
		keep[i] = nil
	}
	keep = nil
	collect()
	collect()
	mu.Lock()
	cur = curLimit
	mu.Unlock()
	if cur != soft {
		t.Fatalf("limit %d MB after the heap shrank, want the soft limit %d MB", cur>>20, soft>>20)
	}
	// a limit set behind our back becomes the soft limit
	setRuntimeLimit(soft + 512*M)
	if SoftLimit() != soft+512*M {
		t.Fatalf("SoftLimit after an outside change = %d MB", SoftLimit()>>20)
	}
}

func setRuntimeLimit(l int64) { debug.SetMemoryLimit(l) }

func runtimeGC() { runtime.GC() }

func gcCycles() uint64 {
	s := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}
