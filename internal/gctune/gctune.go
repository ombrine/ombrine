// Package gctune sets the browser process's garbage collector policy.
//
// Go's default (GOGC=100, no memory limit) collects whenever the heap has
// grown by the live heap size since the last collection. For a browser
// that is a poor fit at both ends:
//
//   - small heaps (start-up, about:blank, light pages) have a goal of a
//     few MB, so the collector runs dozens of times while the first page
//     is set up (about 40% of start-up CPU went to marking);
//   - nothing bounds the total: a few heavy tabs can push the process
//     into swap before the collector works harder.
//
// Start installs:
//
//   - a heap-goal floor: after every collection GOGC is raised so that the
//     next goal is at least the live heap plus Floor (default 32 MB). Once
//     the live heap is larger than Floor this is plain GOGC=100, so steady
//     memory on real pages is unchanged;
//   - a soft memory limit (debug.SetMemoryLimit) at a fraction of physical
//     memory, so the collector runs more often only when the machine is
//     actually short of memory; when the live heap itself does not fit
//     under it, the runtime's limit follows the heap so that the
//     collector does not run back to back (limit.go);
//   - a transient boost (Boost): while a page loads, the heap grows fast
//     and most of what it allocates is short-lived (parser, style and
//     layout temporaries), so collections cost CPU in proportion to the
//     allocation rate while finding little garbage per byte scanned. For
//     a bounded time after a navigation starts, GOGC is BoostPercent
//     (default 400), but the heap goal never exceeds the normal goal by
//     more than BoostMax (default 1/16 of physical memory, 128-512 MB);
//     the soft memory limit still applies. A page that stays busy (or
//     idle) afterwards is back on the normal policy when the boost
//     expires. GC CPU is proportional to allocation over headroom (the
//     collector is not generational), so on a heavy page (700 MB live)
//     the old 128 MB cap made the boost nearly inert; 400% / 512 MB
//     measured -42% GC CPU on amazon-search for +21% peak RSS, with
//     main-thread CPU and latency unchanged;
//   - release: when a boost ends, and when the process has allocated
//     less than QuietAlloc for QuietAfter (the page went quiet, boosted
//     or not), if the heap holds much more memory than is live, one
//     forced collection returns the free pages to the OS, so that a
//     boost's extra heap is transient;
//   - processors: on SMT machines GOMAXPROCS is the number of physical
//     cores (scaled to the CPUs the process may use) instead of hardware
//     threads. The collector's idle-priority mark workers otherwise fill
//     every sibling thread: on a 6-core/12-thread host the same marking
//     cost 6.6 s of CPU with 12 Ps and 4.6 s with 6, with main-thread
//     CPU, load event and latency unchanged. Config.AllThreads (or the
//     GOMAXPROCS variable, or physicalCoresDefault) turns it off;
//   - idle release: when no collection has run for IdleAfter (the
//     browser is idle: nothing allocates) and the heap holds much more
//     memory than is live, one forced collection returns the free pages
//     to the OS (debug.FreeOSMemory). Otherwise an idle tab keeps the
//     resident size of its load peak (about twice its live heap) forever.
//
// GOGC or GOMEMLIMIT in the environment take precedence (the floor is not
// installed when GOGC is set; the limit is not changed when GOMEMLIMIT is).
package gctune

import (
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"time"

	"browser/internal/androidenv"
	"browser/internal/scratch"
)

// Config is the policy. Zero fields take defaults.
type Config struct {
	// Floor is the minimum headroom of the heap goal over the live heap
	// (default 32 MB).
	Floor int64
	// Percent is the GOGC value used once the live heap exceeds Floor
	// (default 100).
	Percent int
	// MemoryFraction is the soft memory limit as a fraction of physical
	// memory (default 0.7). The limit is never set below MinLimit.
	MemoryFraction float64
	// MinLimit is the smallest soft memory limit (default 1 GB).
	MinLimit int64
	// IdleAfter is the quiet time (no GC cycle) after which free heap
	// memory is returned to the OS (default 10 s; negative disables).
	IdleAfter time.Duration
	// IdleSlack is the free heap memory that idle release leaves alone
	// (default 64 MB).
	IdleSlack int64
	// BoostPercent is the GOGC value while boosted (Boost; default 200;
	// negative disables boosting).
	BoostPercent int
	// BoostMax bounds the extra heap goal of a boost over the normal
	// goal (default: physical memory / 16, at least 128 MB and at most
	// 512 MB; 256 MB when unknown).
	BoostMax int64
	// QuietAfter is how long the process must allocate less than
	// QuietAlloc for the quiet release to run (default 4 s; negative
	// disables). QuietAlloc defaults to 16 MB.
	QuietAfter time.Duration
	QuietAlloc int64
	// AllThreads keeps GOMAXPROCS at the number of hardware threads (the
	// Go default) instead of physical cores (see the package doc).
	AllThreads bool
}

// physicalCoresDefault: Start limits GOMAXPROCS to the physical cores
// unless Config.AllThreads (false here reverts the policy everywhere).
const physicalCoresDefault = true

var (
	started atomic.Bool
	tuning  bool // GOGC is ours (not set in the environment)
	mu      sync.Mutex
	cfg     Config
	lastPct int

	boostUntil time.Time   // guarded by mu
	boostTimer *time.Timer // ends the boost (retune)
)

// Start applies the policy to the process. Only the first call has an
// effect.
func Start(c Config) {
	if !started.CompareAndSwap(false, true) {
		return
	}
	mobile := mobileMemory() // Android (android.go); 0 elsewhere
	if mobile > 0 {
		c = mobileConfig(c, mobile)
	}
	if c.Floor <= 0 {
		c.Floor = 32 << 20
	}
	if c.Percent <= 0 {
		c.Percent = 100
	}
	if !(c.MemoryFraction > 0 && c.MemoryFraction <= 1) {
		c.MemoryFraction = 0.7
	}
	if c.MinLimit <= 0 {
		c.MinLimit = 1 << 30
	}
	if c.IdleAfter == 0 {
		c.IdleAfter = 10 * time.Second
	}
	if c.IdleSlack <= 0 {
		c.IdleSlack = 64 << 20
	}
	if c.BoostPercent == 0 {
		c.BoostPercent = 400
	}
	if c.BoostMax <= 0 {
		c.BoostMax = defaultBoostMax(physicalMemory())
	}
	if c.QuietAfter == 0 {
		c.QuietAfter = 4 * time.Second
	}
	if c.QuietAlloc <= 0 {
		c.QuietAlloc = 16 << 20
	}
	mu.Lock()
	cfg = c
	tuning = os.Getenv("GOGC") == ""
	mu.Unlock()
	if physicalCoresDefault && !c.AllThreads && os.Getenv("GOMAXPROCS") == "" {
		logical, cores := cpuCounts()
		if n := physicalProcs(runtime.GOMAXPROCS(0), logical, cores); n != runtime.GOMAXPROCS(0) {
			runtime.GOMAXPROCS(n)
		}
	}
	// the soft limit, which the runtime's limit follows when the live
	// heap does not fit (limit.go)
	follow := false
	if os.Getenv("GOMEMLIMIT") == "" {
		if mobile > 0 {
			installLimit(mobileLimit(mobile, androidenv.MemoryClassMB(), androidenv.LowRAM()), mobileHardRatio, mobile/100*mobileHardPct)
			follow = true
		} else if total := physicalMemory(); total > 0 {
			limit := int64(float64(total) * c.MemoryFraction)
			if limit < c.MinLimit {
				limit = c.MinLimit
			}
			installLimit(limit, desktopHardFraction/c.MemoryFraction, int64(float64(total)*desktopHardFraction))
			follow = true
		}
	}
	if tuning || follow {
		retune()
		armCleanup()
	}
	if c.QuietAfter > 0 {
		go quietRelease(c.QuietAfter, c.QuietAlloc, c.IdleSlack)
	}
	if c.IdleAfter > 0 {
		go idleRelease(c.IdleAfter, c.IdleSlack)
	}
}

var idleSamples = []metrics.Sample{
	{Name: "/gc/cycles/total:gc-cycles"},
	{Name: "/memory/classes/heap/objects:bytes"},
	{Name: "/memory/classes/heap/unused:bytes"},
	{Name: "/memory/classes/heap/free:bytes"},
}

// idleRelease returns free heap pages to the OS once per quiet period.
func idleRelease(after time.Duration, slack int64) {
	tick := after / 4
	liveS := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	var lastCycles uint64
	quietSince := time.Now()
	released := false
	for range time.Tick(tick) {
		metrics.Read(idleSamples)
		cycles := idleSamples[0].Value.Uint64()
		if cycles != lastCycles {
			lastCycles, quietSince, released = cycles, time.Now(), false
			continue
		}
		if released || time.Since(quietSince) < after {
			continue
		}
		// retained but not live: dead objects not yet collected, unused
		// span space and free (not yet scavenged) pages
		retained := idleSamples[1].Value.Uint64() + idleSamples[2].Value.Uint64() + idleSamples[3].Value.Uint64()
		var live uint64
		metrics.Read(liveS)
		if liveS[0].Value.Kind() == metrics.KindUint64 {
			live = liveS[0].Value.Uint64()
		}
		released = true
		if retained > live && int64(retained-live) > slack {
			release()
			metrics.Read(idleSamples[:1])
			lastCycles = idleSamples[0].Value.Uint64() // our own cycle does not end the quiet period
		}
	}
}

// physicalProcs is GOMAXPROCS for a process allowed cur Ps on a machine
// with logical hardware threads over cores physical cores: cur scaled by
// cores/logical (rounded up, at least 2 unless cur is smaller), cur when
// the topology is unknown or has no SMT.
func physicalProcs(cur, logical, cores int) int {
	if logical <= 0 || cores <= 0 || cores >= logical || cur <= 0 {
		return cur
	}
	n := (cur*cores + logical - 1) / logical
	return max(n, min(cur, 2))
}

// defaultBoostMax is the boost's extra heap goal for a machine with total
// bytes of memory (0: unknown).
func defaultBoostMax(total int64) int64 {
	if total <= 0 {
		return 256 << 20
	}
	return min(max(total/16, 128<<20), 512<<20)
}

var quietSamples = []metrics.Sample{
	{Name: "/gc/heap/allocs:bytes"},
	{Name: "/memory/classes/heap/objects:bytes"},
	{Name: "/memory/classes/heap/unused:bytes"},
	{Name: "/memory/classes/heap/free:bytes"},
	{Name: "/gc/heap/live:bytes"},
}

// quietRelease returns free heap memory to the OS once per quiet period:
// after the process allocated less than quietAlloc bytes for quiet.
func quietRelease(quiet time.Duration, quietAlloc, slack int64) {
	u := func(i int) uint64 {
		if quietSamples[i].Value.Kind() == metrics.KindUint64 {
			return quietSamples[i].Value.Uint64()
		}
		return 0
	}
	metrics.Read(quietSamples)
	start, startAlloc, released := time.Now(), u(0), false
	for range time.Tick(quiet / 8) {
		metrics.Read(quietSamples)
		if a := u(0); a-startAlloc > uint64(quietAlloc) {
			start, startAlloc, released = time.Now(), a, false
			continue
		}
		if released || time.Since(start) < quiet {
			continue
		}
		released = true
		releaseRetained(slack)
	}
}

// boostEnded runs when a boost's time is up: back to the normal goal and,
// when the heap holds more than slack beyond the live heap (the boost's
// extra headroom), one collection that returns it to the OS, so that the
// boost's memory is transient even on a page that keeps working (once per
// navigation: a running boost is extended, not restarted).
func boostEnded() {
	retune()
	mu.Lock()
	over := !time.Now().Before(boostUntil)
	slack := cfg.IdleSlack
	mu.Unlock()
	if over {
		releaseRetained(slack)
	}
}

// releaseRetained calls release when the heap retains more than slack
// bytes beyond the live heap (dead objects not yet collected, unused span
// space and free pages not yet returned).
func releaseRetained(slack int64) {
	ss := append([]metrics.Sample(nil), quietSamples...) // (callers run on different goroutines)
	metrics.Read(ss)
	u := func(i int) uint64 {
		if ss[i].Value.Kind() == metrics.KindUint64 {
			return ss[i].Value.Uint64()
		}
		return 0
	}
	retained, live := u(1)+u(2)+u(3), u(4)
	if retained > live && int64(retained-live) > slack {
		release()
	}
}

// release drops the recycled work buffers (internal/scratch: garbage too
// once the process is quiet) and runs a collection that returns the free
// pages to the OS.
func release() {
	scratch.Drop()
	debug.FreeOSMemory()
}

// sentinel is allocated per GC cycle; its cleanup runs after the cycle
// that found it unreachable and re-arms the next one.
type sentinel struct{ _ [16]byte }

func armCleanup() {
	s := &sentinel{}
	runtime.AddCleanup(s, func(struct{}) {
		retune()
		armCleanup()
	}, struct{}{})
}

var liveSample = []metrics.Sample{{Name: "/gc/heap/live:bytes"}}

// Boost raises the heap goal until d from now (see the package doc): the
// engine calls it when a navigation starts and when its load event fires.
// A boost already running longer is not shortened. It does nothing
// unless Start was called without GOGC in the environment.
func Boost(d time.Duration) {
	if !started.Load() || d <= 0 {
		return
	}
	mu.Lock()
	if !tuning || cfg.BoostPercent < 0 {
		mu.Unlock()
		return
	}
	until := time.Now().Add(d)
	if !until.After(boostUntil) {
		mu.Unlock()
		return
	}
	boostUntil = until
	if boostTimer == nil {
		boostTimer = time.AfterFunc(d, boostEnded)
	} else {
		boostTimer.Reset(d)
	}
	mu.Unlock()
	retune()
}

// retune sets GOGC so that the next heap goal is at least live + Floor
// (and, while boosted, the boost's goal).
func retune() {
	mu.Lock()
	defer mu.Unlock()
	retuneLimit() // limit.go
	if !tuning {
		return
	}
	metrics.Read(liveSample)
	var live int64
	if liveSample[0].Value.Kind() == metrics.KindUint64 {
		live = int64(liveSample[0].Value.Uint64())
	}
	pct := goalPercent(live, cfg.Floor, cfg.Percent)
	if !boostUntil.IsZero() && time.Now().Before(boostUntil) {
		pct = max(pct, boostPercent(live, cfg.Percent, cfg.BoostPercent, cfg.BoostMax))
	}
	if pct != lastPct {
		lastPct = pct
		debug.SetGCPercent(pct)
	}
}

// boostPercent is the GOGC value of a boost: boost, limited so that the
// goal exceeds the normal goal (percent) by at most max bytes, rounded
// down to a multiple of 10.
func boostPercent(live int64, percent, boost int, max int64) int {
	if live < 1<<20 {
		live = 1 << 20
	}
	limit := float64(percent) + float64(max)*100/float64(live)
	p := math.Min(float64(boost), limit)
	if p > 10000 {
		p = 10000
	}
	if p <= float64(percent) {
		return percent
	}
	return int(p/10) * 10
}

// goalPercent is the GOGC value giving a goal of max(live*(1+percent/100),
// live+floor), rounded up to a multiple of 10 (fewer SetGCPercent calls).
func goalPercent(live, floor int64, percent int) int {
	if live < 1<<20 {
		live = 1 << 20
	}
	p := float64(floor) * 100 / float64(live)
	if p <= float64(percent) {
		return percent
	}
	if p > 10000 {
		p = 10000
	}
	return int(math.Ceil(p/10)) * 10
}
