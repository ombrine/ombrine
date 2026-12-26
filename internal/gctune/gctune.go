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
//   - a headroom cap while the user is idle: GOGC=100 lets a heap of
//     any size double before it is collected, so ten tabs with 1.8 GB
//     live sat at 4 GB between collections. Above MaxHeadroom (physical
//     memory / 32, 256-512 MB) the goal is live + MaxHeadroom instead
//     (never under live * 1.25), as V8 lowers its growth factor on
//     large heaps. More collections cost foreground time when they
//     overlap a page load or the user's input (measured with the cap
//     always on: +4% on a heavy page's load, +50 ms on the worst frame
//     of an interaction that a collection overlaps), so the cap is
//     lifted during a load boost and for a few seconds after input
//     (Active): the heap is then brought down when the user pauses.
//     Nothing changes while the live heap is under the cap;
//   - transparent huge pages off while the process is quiet (thp.go);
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
	"browser/internal/iosenv"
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
	// MaxHeadroom bounds the headroom of the normal heap goal over the
	// live heap: the goal is min(live*(1+Percent/100), live+MaxHeadroom),
	// but never under live*(1+MinPercent/100) (MinPercent default 25),
	// so that the collector's cost stays bounded on very large heaps.
	// Default: physical memory / 32, at least 256 MB and at most 512 MB;
	// negative: no bound. The bound is lifted during a load boost and
	// while the user is interacting (Active).
	MaxHeadroom int64
	MinPercent  int
	// KeepTHP leaves the process's transparent huge page flag alone
	// (thp.go).
	KeepTHP bool
	// AllThreads keeps GOMAXPROCS at the number of hardware threads (the
	// Go default) instead of physical cores (see the package doc).
	AllThreads bool
	// ForceGCInterval is the minimum time between two forced garbage
	// collections process-wide (ForceGC and FreeOSMemory; default 5 s;
	// negative disables).
	ForceGCInterval time.Duration
}

// physicalCoresDefault: Start limits GOMAXPROCS to the physical cores
// unless Config.AllThreads (false here reverts the policy everywhere).
const physicalCoresDefault = true

var (
	started       atomic.Bool
	shutdownDepth atomic.Int32 // >0 while process or browser run is shutting down
	tuning        bool         // GOGC is ours (not set in the environment)
	mu            sync.Mutex
	cfg           Config
	lastPct       int

	boostUntil time.Time   // guarded by mu
	boostTimer *time.Timer // ends the boost (retune)

	activeUntil atomic.Int64 // unix nanoseconds: the user is interacting until then (Active)
	activeTimer *time.Timer  // guarded by mu: applies the headroom cap when that time has passed
)

// Start applies the policy to the process. Only the first call has an
// effect.
func Start(c Config) {
	if !started.CompareAndSwap(false, true) {
		return
	}
	iosMode := iosenv.Active()
	var iosSoft, iosHard int64
	var mobile int64
	if iosMode {
		iosSoft, iosHard = iosLimitPair(iosenv.MemLimitBytes())
		c = iosConfig(c, iosHard)
	} else {
		mobile = mobileMemory() // Android (android.go); 0 elsewhere
		if mobile > 0 {
			c = mobileConfig(c, mobile)
		}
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
	if c.MaxHeadroom == 0 {
		c.MaxHeadroom = defaultMaxHeadroom(physicalMemory())
	}
	if c.MinPercent <= 0 {
		c.MinPercent = 25
	}
	if c.QuietAfter == 0 {
		c.QuietAfter = 4 * time.Second
	}
	if c.QuietAlloc <= 0 {
		c.QuietAlloc = 16 << 20
	}
	if c.ForceGCInterval > 0 {
		SetForceGCInterval(c.ForceGCInterval)
	} else if c.ForceGCInterval < 0 {
		SetForceGCInterval(0)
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
		if iosMode {
			installLimit(iosSoft, float64(iosHard)/float64(iosSoft), iosHard)
			follow = true
		} else if mobile > 0 {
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
		thpInit(!c.KeepTHP)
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

// defaultMaxHeadroom is the cap of the heap goal's headroom for a
// machine with total bytes of memory (0: unknown).
func defaultMaxHeadroom(total int64) int64 {
	if total <= 0 {
		return 512 << 20
	}
	return min(max(total/32, 256<<20), 512<<20)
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
	{Name: "/memory/classes/heap/released:bytes"},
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
		thpHeap(u(1)+u(2), u(5)) // thp.go
		if a := u(0); a-startAlloc > uint64(quietAlloc) {
			start, startAlloc, released = time.Now(), a, false
			thpBusy()
			continue
		}
		thpIdle(time.Now())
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

// BeginShutdown suppresses background GC/FreeOSMemory release passes while the
// process is exiting. The returned func ends the suppression (for tests or
// embedded runs that stay alive).
func BeginShutdown() func() {
	shutdownDepth.Add(1)
	var once sync.Once
	return func() {
		once.Do(func() { shutdownDepth.Add(-1) })
	}
}

func isShuttingDown() bool { return shutdownDepth.Load() > 0 }

// release drops the recycled work buffers (internal/scratch: garbage too
// once the process is quiet) and runs a collection that returns the free
// pages to the OS. That collection shares the process-wide limit on
// forced collections (rate.go): when another one ran just before (a
// budget's, which does not return pages), the release is deferred until
// the limit allows it rather than dropped.
func release() {
	if isShuttingDown() {
		return
	}
	scratch.Drop()
	if ran, _ := FreeOSMemory(); !ran && releaseDeferred.CompareAndSwap(false, true) {
		time.AfterFunc(ForceGCDelay(), func() { deferredRelease(3) })
	}
}

// releaseDeferred is set while a deferred release is scheduled.
var releaseDeferred atomic.Bool

// deferredRelease retries a release skipped by the limiter, at most
// tries times (another caller may take each slot first).
func deferredRelease(tries int) {
	if isShuttingDown() {
		releaseDeferred.Store(false)
		return
	}
	if ran, _ := FreeOSMemory(); ran || tries <= 1 {
		releaseDeferred.Store(false)
		return
	}
	time.AfterFunc(max(ForceGCDelay(), inFlightDelay), func() { deferredRelease(tries - 1) })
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
	if !started.Load() || d <= 0 || isShuttingDown() {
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
	thpBusyFor(d) // thp.go: a page is loading
	if boostTimer == nil {
		boostTimer = time.AfterFunc(d, boostEnded)
	} else {
		boostTimer.Reset(d)
	}
	mu.Unlock()
	retune()
}

// Active tells the policy that the user is interacting with a page
// (input was just dispatched): until d from now the heap goal is not
// capped (Config.MaxHeadroom), so that collections do not land on the
// frames the user is waiting for more often than without the cap. The
// engine calls it for every input event; calls are cheap (one atomic
// load while a recent call still covers most of d).
func Active(d time.Duration) {
	if !started.Load() || d <= 0 {
		return
	}
	now := time.Now().UnixNano()
	until := now + int64(d)
	old := activeUntil.Load()
	if until-old < int64(d/4) {
		return // a recent call covers it
	}
	activeUntil.Store(until)
	thpBusyFor(d) // thp.go
	if old > now {
		return // already active: activeEnded re-arms itself
	}
	mu.Lock()
	if activeTimer == nil {
		activeTimer = time.AfterFunc(d, activeEnded)
	} else {
		activeTimer.Reset(d)
	}
	mu.Unlock()
	retune()
}

// activeEnded runs when the time of an Active call is up.
func activeEnded() {
	if left := time.Duration(activeUntil.Load() - time.Now().UnixNano()); left > 0 {
		mu.Lock()
		activeTimer.Reset(left)
		mu.Unlock()
		return
	}
	retune() // the capped goal: a collection follows if the heap is over it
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
	now := time.Now()
	boosted := !boostUntil.IsZero() && now.Before(boostUntil)
	base := cfg.Percent
	if !boosted && activeUntil.Load() <= now.UnixNano() {
		base = capPercent(live, cfg.Percent, cfg.MaxHeadroom, cfg.MinPercent)
	}
	pct := goalPercent(live, cfg.Floor, base)
	if boosted {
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

// capPercent is percent, lowered so that the headroom live*percent/100
// is at most maxHead bytes (<= 0: no bound), but not under minPct;
// rounded up to a multiple of 5.
func capPercent(live int64, percent int, maxHead int64, minPct int) int {
	if maxHead <= 0 || live < 1<<20 {
		return percent
	}
	p := float64(maxHead) * 100 / float64(live)
	if p >= float64(percent) {
		return percent
	}
	return min(percent, max(minPct, int(math.Ceil(p/5))*5))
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
