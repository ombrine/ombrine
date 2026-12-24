package sir

import (
	"sync/atomic"
	"time"
)

// Budget is the per-draw execution allowance shared by all workers of a
// draw: a lane-instruction allowance, a wall-clock deadline and an abort
// flag. Machines charge it at least once per batch and periodically at
// loop back edges (so an endless loop on one huge triangle stops within
// about the deadline); when any limit is hit the budget becomes exceeded
// for every worker and the runs return ErrBudget.
//
// All methods are safe for concurrent use.
type Budget struct {
	left     atomic.Int64 // remaining lane-instructions (unlimited: 1<<62)
	initial  int64
	start    time.Time
	timeout  time.Duration // <= 0: none
	reason   atomic.Uint32 // BudgetReason; 0 while not exceeded
	limitIns bool
}

// BudgetReason tells why a Budget expired.
type BudgetReason uint32

const (
	BudgetOK           BudgetReason = iota
	BudgetInstructions              // lane-instruction allowance used up
	BudgetDeadline                  // wall-clock deadline passed
	BudgetAborted                   // Abort was called
)

func (r BudgetReason) String() string {
	switch r {
	case BudgetOK:
		return "ok"
	case BudgetInstructions:
		return "instruction budget exhausted"
	case BudgetDeadline:
		return "deadline exceeded"
	case BudgetAborted:
		return "aborted"
	}
	return "unknown"
}

const unlimitedInsts = int64(1) << 62

// NewBudget returns a budget of laneInsts lane-instructions (one
// instruction executed for one lane of a batch counts 1; a batch of n
// lanes counts n per instruction) and a wall-clock timeout measured from
// now. A value <= 0 disables that limit.
func NewBudget(laneInsts int64, timeout time.Duration) *Budget {
	b := &Budget{start: time.Now(), timeout: timeout, initial: unlimitedInsts}
	if laneInsts > 0 {
		b.initial = laneInsts
		b.limitIns = true
	}
	b.left.Store(b.initial)
	return b
}

// Abort makes the budget exceeded (for example when the frame task's
// deadline passed or the context is being lost).
func (b *Budget) Abort() { b.expire(BudgetAborted) }

func (b *Budget) expire(r BudgetReason) {
	b.reason.CompareAndSwap(0, uint32(r))
}

// Exceeded reports whether the budget expired. It also checks the
// deadline.
func (b *Budget) Exceeded() bool {
	if b.reason.Load() != 0 {
		return true
	}
	if b.timeout > 0 && time.Since(b.start) > b.timeout {
		b.expire(BudgetDeadline)
		return true
	}
	return false
}

// Reason tells why the budget expired (BudgetOK while it has not).
func (b *Budget) Reason() BudgetReason { return BudgetReason(b.reason.Load()) }

// Used returns the lane-instructions charged so far.
func (b *Budget) Used() int64 { return b.initial - b.left.Load() }

// Elapsed returns the time since the budget was created.
func (b *Budget) Elapsed() time.Duration { return time.Since(b.start) }

// Charge consumes n lane-instructions (other pipeline stages may charge
// their own work too) and checks the abort flag and the deadline. It
// returns false when the budget is exceeded. Callers should batch: each
// call reads the clock.
func (b *Budget) Charge(n int64) bool {
	b.consume(n)
	return !b.Exceeded()
}

// consume charges n lane-instructions without reading the clock and
// reports whether the budget is still valid.
func (b *Budget) consume(n int64) bool {
	if n > 0 && b.left.Add(-n) < 0 {
		b.expire(BudgetInstructions)
	}
	return b.reason.Load() == 0
}

// clockQuantum is how many lane-instructions a Machine runs between
// deadline checks (about 20-100 microseconds of work).
const clockQuantum = 1 << 16
