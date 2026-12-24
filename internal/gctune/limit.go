package gctune

import (
	"math"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"time"
)

// The soft memory limit when the live heap does not fit under it.
//
// Go's memory limit makes the collector work harder as the process nears
// it, which is the point while there is garbage to find. When the LIVE
// heap alone is at or above the limit there is none: the heap goal
// collapses onto the live heap, every allocation triggers a cycle, and
// the collector runs back to back, held only by the runtime's cap of
// half the CPU (a phone with a 1 GB limit and 2 GB of live pages ran 602
// cycles in one browsing session, with page loads of 18 to 40 s). The
// limit cannot give memory back; only the browser can, by dropping
// caches and background tabs.
//
// So the limit Start installs is the policy's SOFT limit (SoftLimit):
// the level the browser steers by. The memory saver, the back/forward
// cache and the memory governor (ui, engine) compare the live heap with
// it and free memory as it comes near. The limit given to the runtime
// follows the live heap when that is not enough: after every collection,
// if the live heap plus overHeadroom of it (and what the runtime holds
// outside the heap) no longer fits, the runtime's limit is raised to
// exactly that, so the collector keeps a normal rhythm (a cycle per
// overHeadroom of the live heap allocated) instead of spinning; it comes
// back down with the heap. It is never raised past the HARD limit
// (desktops: 90% of physical memory; phones: 1.6 times the soft limit,
// which is 40% of the memory, 27% on low-RAM devices): beyond that the process is about to be killed
// anyway, OverHardLimit reports it, and the governor stops the heaviest
// tab, the visible one included.

const (
	// overHeadroom: the heap may grow by live/overHeadroom between
	// collections while the limit follows the live heap.
	overHeadroom = 5
	// limitStep: the runtime's limit changes in steps of this size
	// (setting it stops the world briefly).
	limitStep = 32 << 20
)

// limit state, guarded by mu.
var (
	limitOurs bool    // Start installed the limit (GOMEMLIMIT was not set)
	softLimit int64   // the policy's limit
	hardRatio float64 // hard limit / soft limit
	hardMax   int64   // the hard limit never exceeds it (0: no bound)
	curLimit  int64   // what the runtime was last given
)

// installLimit records soft as the policy's limit and gives it to the
// runtime (Start).
func installLimit(soft int64, ratio float64, max int64) {
	mu.Lock()
	limitOurs, softLimit, hardRatio, hardMax, curLimit = true, soft, ratio, max, soft
	mu.Unlock()
	debug.SetMemoryLimit(soft)
}

// hardLimitLocked returns the hard limit (mu held).
func hardLimitLocked() int64 {
	h := int64(float64(softLimit) * hardRatio)
	if hardMax > 0 {
		h = min(h, hardMax)
	}
	return max(h, softLimit)
}

// adoptLocked notices a limit set behind our back (a developer tool
// simulating a smaller machine calls debug.SetMemoryLimit after Start):
// it becomes the soft limit (mu held).
func adoptLocked() {
	if !limitOurs {
		return
	}
	if l := debug.SetMemoryLimit(-1); l != curLimit && l > 0 && l != math.MaxInt64 {
		softLimit, curLimit, hardMax = l, l, 0
	}
}

// SoftLimit returns the soft memory limit the browser steers by, in
// bytes (0: none). It is the policy's limit, not the runtime's current
// one, which may be higher while the live heap does not fit.
func SoftLimit() int64 {
	mu.Lock()
	defer mu.Unlock()
	if limitOurs {
		adoptLocked()
		return softLimit
	}
	if l := debug.SetMemoryLimit(-1); l > 0 && l != math.MaxInt64 {
		return l // GOMEMLIMIT, or a limit set by the embedder
	}
	return 0
}

// HardLimit returns the level past which the limit no longer follows the
// live heap (0: none).
func HardLimit() int64 {
	mu.Lock()
	defer mu.Unlock()
	if !limitOurs {
		return 0
	}
	adoptLocked()
	return hardLimitLocked()
}

var limitSamples = []metrics.Sample{
	{Name: "/gc/heap/live:bytes"},
	{Name: "/memory/classes/total:bytes"},
	{Name: "/memory/classes/heap/released:bytes"},
	{Name: "/memory/classes/heap/objects:bytes"},
	{Name: "/memory/classes/heap/free:bytes"},
}

// heapReading is what the limit policy reads from the runtime.
type heapReading struct {
	live    int64 // heap live after the last collection
	nonHeap int64 // mapped memory that is neither objects nor free pages
}

func readHeap() heapReading {
	ss := append([]metrics.Sample(nil), limitSamples...) // (any goroutine)
	metrics.Read(ss)
	u := func(i int) int64 {
		if ss[i].Value.Kind() == metrics.KindUint64 {
			return int64(ss[i].Value.Uint64())
		}
		return 0
	}
	return heapReading{live: u(0), nonHeap: max(u(1)-u(2)-u(3)-u(4), 0)}
}

// OverHardLimit reports whether the live heap no longer fits under the
// hard limit: nothing the collector does can help, and the process is
// close to being killed by the system.
func OverHardLimit() bool {
	hard := HardLimit()
	if hard <= 0 {
		return false
	}
	r := readHeap()
	return r.live+r.nonHeap > hard
}

// followLimit returns the limit to give the runtime for reading r:
// soft while the live heap fits under it with its headroom, else what
// the heap needs, in limitStep steps, at most hard.
func followLimit(soft, hard int64, r heapReading, floor int64) int64 {
	if soft <= 0 {
		return soft
	}
	need := r.live + max(r.live/overHeadroom, floor) + r.nonHeap
	need += need / 32 // the runtime keeps 3% of the limit as headroom
	if need <= soft {
		return soft
	}
	need = (need + limitStep - 1) / limitStep * limitStep
	return max(soft, min(need, hard))
}

// retuneLimit runs after every collection (retune; mu held).
func retuneLimit() {
	if !limitOurs {
		return
	}
	adoptLocked()
	if l := followLimit(softLimit, hardLimitLocked(), readHeap(), cfg.Floor); l != curLimit {
		curLimit = l
		debug.SetMemoryLimit(l)
	}
}

// releaseEvery is the least time between two collections forced by
// ReleaseMemory: the system repeats its low-memory reports every few
// seconds while it is short, and a forced collection of a large heap
// costs a second of every core.
const releaseEvery = 10 * time.Second

var releaseState struct {
	mu      sync.Mutex
	last    time.Time
	pending bool
}

// releaseLimited calls run now, or once releaseEvery has passed since
// the last time (calls in between are folded into that one). after is
// time.AfterFunc (tests replace it).
func releaseLimited(now time.Time, run func(), after func(time.Duration, func())) {
	rs := &releaseState
	rs.mu.Lock()
	if rs.pending {
		rs.mu.Unlock()
		return
	}
	if wait := releaseEvery - now.Sub(rs.last); !rs.last.IsZero() && wait > 0 {
		rs.pending = true
		rs.mu.Unlock()
		after(wait, func() {
			rs.mu.Lock()
			rs.pending, rs.last = false, time.Now()
			rs.mu.Unlock()
			run()
		})
		return
	}
	rs.last = now
	rs.mu.Unlock()
	run()
}

// HeapOver reports whether the live heap (after the last collection) is
// above frac of the soft limit; false when there is no limit. The
// memory saver, the back/forward cache and the memory governor decide
// with it.
func HeapOver(frac float64) bool {
	soft := SoftLimit()
	if soft <= 0 {
		return false
	}
	return float64(readHeap().live) > frac*float64(soft)
}
