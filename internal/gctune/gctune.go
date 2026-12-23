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
//     actually short of memory;
//   - a transient boost (Boost): while a page loads, the heap grows fast
//     and most of what it allocates is short-lived (parser, style and
//     layout temporaries), so collections cost CPU in proportion to the
//     allocation rate while finding little garbage per byte scanned. For
//     a bounded time after a navigation starts, GOGC is BoostPercent
//     (default 200), but the heap goal never exceeds the normal goal by
//     more than BoostMax (default 128 MB); the soft memory limit still
//     applies. A page that stays busy (or idle) afterwards is back on the
//     normal policy when the boost expires;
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
	// goal (default 128 MB: on the amazon-search scenario a 384 MB cap
	// saved twice the CPU but raised the peak RSS by 225 MB, 128 MB by
	// about 70 MB).
	BoostMax int64
}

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
		c.BoostPercent = 200
	}
	if c.BoostMax <= 0 {
		c.BoostMax = 128 << 20
	}
	mu.Lock()
	cfg = c
	tuning = os.Getenv("GOGC") == ""
	mu.Unlock()
	if os.Getenv("GOMEMLIMIT") == "" {
		if total := physicalMemory(); total > 0 {
			limit := int64(float64(total) * c.MemoryFraction)
			if limit < c.MinLimit {
				limit = c.MinLimit
			}
			debug.SetMemoryLimit(limit)
		}
	}
	if tuning {
		retune()
		armCleanup()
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
			debug.FreeOSMemory()
			metrics.Read(idleSamples[:1])
			lastCycles = idleSamples[0].Value.Uint64() // our own cycle does not end the quiet period
		}
	}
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
		boostTimer = time.AfterFunc(d, retune)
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
