package mse

// Aggregate memory budget of SourceBuffers (security re-audit MR-2, the
// M4 residual): the per-SourceBuffer quotas (VideoQuota, AudioQuota) and
// MaxSourceBuffers bound one MediaSource, but a page can create any
// number of MediaSources, so a page budget shared by all of its
// SourceBuffers and a process ceiling over every page bound the coded
// frames held in total. A SourceBuffer with a Budget charges the bytes
// its track buffers hold (Bytes) plus the appends it accepted and has not
// run yet; PrepareAppend evicts and then fails with ErrQuota when the
// append does not fit (appendBuffer's QuotaExceededError, as the spec
// allows). The charge follows appends, removal and eviction; Release
// (detach, removeSourceBuffer) drops the frames and returns it, and a
// SourceBuffer that is garbage collected returns whatever it still
// charges.

import (
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"browser/internal/gctune"
)

// Default limits (SetMemoryLimits replaces them from the machine's
// memory: engine.ScaleProcessBudgets).
const (
	DefaultPageBudget    = 512 << 20
	DefaultProcessBudget = 1 << 30
)

var (
	pageLimit atomic.Int64
	procLimit atomic.Int64
	procUsed  atomic.Int64 // bytes charged by every budget of the process
)

func init() {
	if strconv.IntSize == 32 {
		SetMemoryLimits(256<<20, 384<<20)
		return
	}
	SetMemoryLimits(DefaultPageBudget, DefaultProcessBudget)
}

// SetMemoryLimits sets the default page budget and the process ceiling
// (values <= 0 keep the current one). Budgets created earlier follow the
// new page limit unless SetLimit gave them their own.
func SetMemoryLimits(page, process int64) {
	if page > 0 {
		pageLimit.Store(page)
	}
	if process > 0 {
		procLimit.Store(process)
	}
}

// MemoryLimits returns the default page budget and the process ceiling.
func MemoryLimits() (page, process int64) { return pageLimit.Load(), procLimit.Load() }

// ProcessUsage returns the bytes charged by every budget of the process.
func ProcessUsage() int64 { return procUsed.Load() }

// Budget is the memory budget shared by the SourceBuffers of one page
// (goroutine-safe).
type Budget struct {
	mu    sync.Mutex
	used  int64
	limit int64 // 0: the default page limit
}

// NewBudget returns an empty budget with the default page limit.
func NewBudget() *Budget { return &Budget{} }

// SetLimit gives the budget its own limit (0: the default page limit).
func (b *Budget) SetLimit(n int64) {
	b.mu.Lock()
	b.limit = n
	b.mu.Unlock()
}

// Used returns the bytes charged to the budget.
func (b *Budget) Used() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

func (b *Budget) limitLocked() int64 {
	if b.limit > 0 {
		return b.limit
	}
	return pageLimit.Load()
}

// fitsLocked reports whether n more bytes fit in the budget and under
// the process ceiling.
func (b *Budget) fitsLocked(n int64) bool {
	return b.used+n <= b.limitLocked() && procUsed.Load()+n <= procLimit.Load()
}

// free returns the bytes the budget may still take.
func (b *Budget) free() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return min(b.limitLocked()-b.used, procLimit.Load()-procUsed.Load())
}

// add charges n bytes (negative: returns them) unconditionally.
func (b *Budget) add(n int64) {
	if n == 0 {
		return
	}
	b.mu.Lock()
	b.used += n
	b.mu.Unlock()
	procUsed.Add(n)
}

// tryAdd charges n bytes if they fit. Uses a CAS loop on procUsed so
// concurrent reservations across pages cannot race past procLimit.
func (b *Budget) tryAdd(n int64) bool {
	if n < 0 {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used+n > b.limitLocked() {
		return false
	}
	plim := procLimit.Load()
	for {
		cur := procUsed.Load()
		if cur+n > plim {
			return false
		}
		if procUsed.CompareAndSwap(cur, cur+n) {
			b.used += n
			return true
		}
	}
}

// collect runs a rate-limited forced garbage collection (process-wide
// via gctune.ForceGC) so that SourceBuffers the page dropped return
// their charges, and waits briefly for their cleanups. It reports
// whether a collection ran.
func (b *Budget) collect() bool {
	if ran, _ := gctune.ForceGC(); !ran {
		return false
	}
	// cleanups run on their own goroutine after the collection
	time.Sleep(5 * time.Millisecond)
	return true
}

// sbCharge is a SourceBuffer's charge, shared with its cleanup.
type sbCharge struct {
	b *Budget
	n atomic.Int64
}

func (c *sbCharge) release() { c.b.add(-c.n.Swap(0)) }

// SetBudget makes sb charge its coded frames to b (before any append).
func (sb *SourceBuffer) SetBudget(b *Budget) {
	if sb.charge != nil || b == nil {
		return
	}
	sb.charge = &sbCharge{b: b}
	runtime.AddCleanup(sb, (*sbCharge).release, sb.charge)
	sb.syncCharge()
}

// Charged returns the bytes sb charges to its budget.
func (sb *SourceBuffer) Charged() int64 {
	if sb.charge == nil {
		return 0
	}
	return sb.charge.n.Load()
}

// syncCharge brings the charge to the bytes held plus the accepted
// appends not run yet.
func (sb *SourceBuffer) syncCharge() {
	c := sb.charge
	if c == nil {
		return
	}
	want := int64(sb.Bytes()) + sb.reserved
	c.b.add(want - c.n.Swap(want))
}

// reserveBudget charges n bytes for an accepted append, evicting coded
// frames when the budget is full; false when they do not fit.
func (sb *SourceBuffer) reserveBudget(n int) bool {
	c := sb.charge
	if c == nil {
		return true
	}
	sb.syncCharge()
	for try := 0; ; try++ {
		if c.b.tryAdd(int64(n)) {
			c.n.Add(int64(n))
			sb.reserved += int64(n)
			return true
		}
		if try > 0 {
			return false
		}
		// the page's other SourceBuffers keep their frames; this one
		// gives up what eviction allows, and dropped SourceBuffers are
		// collected
		if need := int64(n) - c.b.free(); need > 0 {
			sb.evict(int(min(need, int64(sb.Bytes()))))
			sb.syncCharge()
		}
		if c.b.free() < int64(n) {
			c.b.collect()
		}
	}
}

// budgetRoom returns how far the bytes sb holds may grow during the
// append being run: its reservation plus the budget's free bytes (the
// frames of an append cost more than its byte count: frameOverhead per
// frame). ok is false without a budget.
func (sb *SourceBuffer) budgetRoom() (room int, ok bool) {
	c := sb.charge
	if c == nil {
		return 0, false
	}
	return int(sb.reserved + max(0, c.b.free())), true
}

// CancelAppend returns the reservation of an accepted append of n bytes
// that will not run (aborted, or its SourceBuffer removed).
func (sb *SourceBuffer) CancelAppend(n int) {
	if sb.charge == nil {
		return
	}
	sb.reserved = max(0, sb.reserved-int64(n))
	sb.syncCharge()
}

// Release drops sb's coded frames and partial segment data and returns
// its charge: its MediaSource was detached or it was removed from it, so
// it takes no more appends and feeds no playback (Chromium frees the
// data then too). The page may keep the SourceBuffer object; it holds
// nothing.
func (sb *SourceBuffer) Release() {
	for _, id := range sb.order {
		if tb := sb.buffers[id]; tb != nil {
			tb.release()
		}
	}
	if sb.parser != nil {
		sb.parser.Reset()
		sb.parser = nil
	}
	sb.tracks = nil
	sb.held = nil
	sb.reserved = 0
	sb.syncCharge()
}
