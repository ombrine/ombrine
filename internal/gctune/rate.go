package gctune

import (
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"time"
)

// DefaultForceGCInterval is the default minimum time between two forced
// garbage collections process-wide (ForceGC and FreeOSMemory).
const DefaultForceGCInterval = 5 * time.Second

// LimiterConfig configures a Limiter. Zero function fields use the real
// runtime clock, collector and metrics.
type LimiterConfig struct {
	// Interval is the minimum time between two forced collections.
	// Zero uses DefaultForceGCInterval; negative disables rate limiting.
	Interval time.Duration
	// Fresh: a ForceGC call that finds a collection running waits for
	// it (at most inFlightWait), and one that comes less than Fresh
	// after a collection ended reports it as its own (its cleanups are
	// still returning budget charges). Zero: neither (the process-wide
	// limiter uses DefaultFresh).
	Fresh    time.Duration
	Now      func() time.Time
	GC       func()
	FreeOS   func()
	LiveHeap func() int64
}

// DefaultFresh is the process-wide limiter's LimiterConfig.Fresh.
const DefaultFresh = 100 * time.Millisecond

// inFlightWait bounds how long ForceGC waits for a collection another
// caller is running (a forced collection of a large heap takes about a
// second of every core).
const inFlightWait = 2 * time.Second

// Limiter rate-limits forced garbage collections (runtime.GC and
// debug.FreeOSMemory) to at most one per interval. Callers arriving
// while a forced collection is in progress or before the interval has
// elapsed do not trigger another collection and instead receive the
// live-heap figure of the most recent completed GC (/gc/heap/live:bytes).
//
// A zero Limiter is ready to use with DefaultForceGCInterval and the
// real runtime functions.
type Limiter struct {
	mu       sync.Mutex
	interval time.Duration
	hasInt   bool
	last     time.Time
	hasLast  bool
	inFlight bool
	done     chan struct{} // closed when the running collection ends
	fresh    time.Duration
	hasFresh bool
	ran      uint64
	skipped  uint64

	now      func() time.Time
	gc       func()
	freeOS   func()
	liveHeap func() int64
}

// NewLimiter returns a Limiter configured by cfg.
func NewLimiter(cfg LimiterConfig) *Limiter {
	l := &Limiter{
		hasInt:   true,
		fresh:    max(cfg.Fresh, 0),
		hasFresh: true,
		now:      cfg.Now,
		gc:       cfg.GC,
		freeOS:   cfg.FreeOS,
		liveHeap: cfg.LiveHeap,
	}
	switch {
	case cfg.Interval == 0:
		l.interval = DefaultForceGCInterval
	case cfg.Interval > 0:
		l.interval = cfg.Interval
	default:
		l.interval = 0
	}
	return l
}

func (l *Limiter) intervalLocked() time.Duration {
	if !l.hasInt {
		return DefaultForceGCInterval
	}
	return l.interval
}

// Interval returns the minimum time between forced collections (0 means
// rate limiting is disabled).
func (l *Limiter) Interval() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.intervalLocked()
}

// SetInterval sets the minimum time between forced collections (<= 0
// disables rate limiting).
func (l *Limiter) SetInterval(d time.Duration) {
	l.mu.Lock()
	l.hasInt = true
	if d <= 0 {
		l.interval = 0
	} else {
		l.interval = d
	}
	l.mu.Unlock()
}

// Reset clears the timestamp of the last forced collection so the next
// caller may collect immediately.
func (l *Limiter) Reset() {
	l.mu.Lock()
	l.last = time.Time{}
	l.hasLast = false
	l.mu.Unlock()
}

// Delay returns how long until a forced collection may run: 0 when one
// may run now, a short wait while one is in progress.
func (l *Limiter) Delay() time.Duration {
	nowFn := l.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inFlight {
		return inFlightDelay
	}
	interval := l.intervalLocked()
	if interval <= 0 || !l.hasLast {
		return 0
	}
	return max(0, interval-now.Sub(l.last))
}

// inFlightDelay is what Delay returns while a forced collection runs:
// by then it has usually finished, and its live-heap figure is fresh.
const inFlightDelay = 50 * time.Millisecond

// Stats returns the number of forced collections executed and skipped by
// this limiter.
func (l *Limiter) Stats() (ran, skipped uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ran, l.skipped
}

func (l *Limiter) readLive() int64 {
	if l.liveHeap != nil {
		return l.liveHeap()
	}
	return LiveHeap()
}

// ForceGC runs runtime.GC if no forced collection is in progress and the
// interval has elapsed since the last one finished. It returns whether a
// collection has just completed and the live-heap bytes of the most
// recent completed GC. With Fresh set, a collection another caller was
// running (ForceGC waits for it) or that ended less than Fresh ago
// counts as just completed: the caller rechecks its budget instead of
// failing at once, without a second collection.
func (l *Limiter) ForceGC() (ran bool, liveBytes int64) {
	return l.run(false)
}

func (l *Limiter) freshLocked() time.Duration {
	if !l.hasFresh {
		return DefaultFresh
	}
	return l.fresh
}

// FreeOSMemory runs debug.FreeOSMemory (which forces a collection and
// returns free pages to the OS) under the same rate limit as ForceGC.
func (l *Limiter) FreeOSMemory() (ran bool, liveBytes int64) {
	return l.run(true)
}

func (l *Limiter) run(free bool) (ran bool, liveBytes int64) {
	nowFn := l.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	l.mu.Lock()
	interval := l.intervalLocked()
	if l.inFlight || (interval > 0 && l.hasLast && now.Sub(l.last) < interval) {
		l.skipped++
		fresh := l.freshLocked()
		if free || fresh <= 0 {
			l.mu.Unlock()
			return false, l.readLive()
		}
		if l.inFlight {
			done := l.done
			l.mu.Unlock()
			t := time.NewTimer(inFlightWait)
			defer t.Stop()
			select {
			case <-done:
				return true, l.readLive()
			case <-t.C:
				return false, l.readLive()
			}
		}
		recent := now.Sub(l.last) < fresh
		l.mu.Unlock()
		return recent, l.readLive()
	}
	l.inFlight = true
	l.done = make(chan struct{})
	l.ran++
	l.mu.Unlock()

	defer func() {
		end := nowFn()
		l.mu.Lock()
		l.inFlight = false
		l.last = end
		l.hasLast = true
		close(l.done)
		l.mu.Unlock()
	}()

	if free {
		if l.freeOS != nil {
			l.freeOS()
		} else {
			debug.FreeOSMemory()
		}
	} else {
		if l.gc != nil {
			l.gc()
		} else {
			runtime.GC()
		}
	}
	return true, l.readLive()
}

// defaultLimiter is the process-wide forced-GC limiter shared by all
// budget paths and memory-release timers.
var defaultLimiter Limiter

// LiveHeap returns the live heap bytes marked by the most recent
// completed GC (/gc/heap/live:bytes), without forcing a collection or
// stopping the world.
func LiveHeap() int64 {
	var s [1]metrics.Sample
	s[0].Name = "/gc/heap/live:bytes"
	metrics.Read(s[:])
	if s[0].Value.Kind() == metrics.KindUint64 {
		return int64(s[0].Value.Uint64())
	}
	return 0
}

// ForceGC runs runtime.GC at most once per ForceGCInterval process-wide.
// Callers arriving in between do not wait for a collection and receive
// the most recent completed GC's live-heap figure instead.
func ForceGC() (ran bool, liveBytes int64) { return defaultLimiter.ForceGC() }

// FreeOSMemory runs debug.FreeOSMemory under the same process-wide rate
// limit as ForceGC.
func FreeOSMemory() (ran bool, liveBytes int64) { return defaultLimiter.FreeOSMemory() }

// ForceGCDelay returns how long until the process-wide limiter lets a
// forced collection run (0: now).
func ForceGCDelay() time.Duration { return defaultLimiter.Delay() }

// SetForceGCInterval sets the process-wide minimum interval between
// forced garbage collections (<= 0 disables rate limiting).
func SetForceGCInterval(d time.Duration) { defaultLimiter.SetInterval(d) }

// ForceGCInterval returns the process-wide minimum interval between
// forced garbage collections.
func ForceGCInterval() time.Duration { return defaultLimiter.Interval() }

// ResetForceGC clears the process-wide limiter's last-collection
// timestamp (for tests).
func ResetForceGC() { defaultLimiter.Reset() }

// ForceGCStats returns the number of forced collections executed and
// skipped by the process-wide limiter.
func ForceGCStats() (ran, skipped uint64) { return defaultLimiter.Stats() }
