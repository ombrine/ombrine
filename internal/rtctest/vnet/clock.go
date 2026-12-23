package vnet

import (
	"container/heap"
	"runtime"
	"sync"
	"time"

	"browser/rtc"
)

// Epoch is the default start of a virtual clock: a fixed instant, so runs
// are reproducible.
var Epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// Clock is a virtual clock (it implements rtc.Clock). Time moves only when
// the test calls Advance, AdvanceTo or Step; scheduled callbacks run on the
// goroutine that advances the clock, in time order (ties in scheduling
// order), with the clock reading their due time. Callbacks may schedule
// further callbacks; those due within the advanced window run too.
//
// Now, At, AfterFunc and Timer.Stop are goroutine-safe. Advancing is
// serialised: concurrent Advance calls run one after the other.
type Clock struct {
	advMu sync.Mutex // serialises advancing

	mu     sync.Mutex
	now    time.Time
	seq    uint64
	events eventHeap
}

// NewClock returns a clock reading start (Epoch when start is zero).
func NewClock(start time.Time) *Clock {
	if start.IsZero() {
		start = Epoch
	}
	return &Clock{now: start}
}

// Now returns the virtual time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Timer is a scheduled callback.
type Timer struct {
	c     *Clock
	at    time.Time
	seq   uint64
	fn    func()
	index int // in the heap; -1 when fired or stopped
}

// Stop cancels the callback; it reports whether it was still pending.
func (t *Timer) Stop() bool {
	if t == nil {
		return false
	}
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	if t.index < 0 {
		return false
	}
	heap.Remove(&t.c.events, t.index)
	t.index = -1
	return true
}

// When returns the due time.
func (t *Timer) When() time.Time { return t.at }

// At schedules fn at t (immediately at the next advance when t is not
// after Now).
func (c *Clock) At(t time.Time, fn func()) *Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t.Before(c.now) {
		t = c.now
	}
	c.seq++
	tm := &Timer{c: c, at: t, seq: c.seq, fn: fn}
	heap.Push(&c.events, tm)
	return tm
}

// AfterFunc schedules fn d after Now.
func (c *Clock) AfterFunc(d time.Duration, fn func()) *Timer {
	return c.At(c.Now().Add(d), fn)
}

// Next returns the due time of the earliest pending callback.
func (c *Clock) Next() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.events) == 0 {
		return time.Time{}, false
	}
	return c.events[0].at, true
}

// Pending returns the number of scheduled callbacks.
func (c *Clock) Pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.events)
}

// Advance moves the clock forward by d, running due callbacks.
func (c *Clock) Advance(d time.Duration) {
	if d < 0 {
		d = 0
	}
	c.AdvanceTo(c.Now().Add(d))
}

// AdvanceTo moves the clock to t (never backwards), running every
// callback due at or before t.
func (c *Clock) AdvanceTo(t time.Time) {
	c.advMu.Lock()
	defer c.advMu.Unlock()
	for c.runOne(t, true) {
	}
	c.mu.Lock()
	if t.After(c.now) {
		c.now = t
	}
	c.mu.Unlock()
}

// Step advances to the earliest pending callback and runs it (and nothing
// else). It reports false when nothing is scheduled.
func (c *Clock) Step() bool {
	c.advMu.Lock()
	defer c.advMu.Unlock()
	return c.runOne(time.Time{}, false)
}

// RunFor steps through callbacks until none is due within d of the start,
// then sets the clock to start+d. It is Advance with a bound on the number
// of callbacks (maxEvents <= 0: unbounded); it reports false when the bound
// stopped it early (a livelock in the code under test).
func (c *Clock) RunFor(d time.Duration, maxEvents int) bool {
	c.advMu.Lock()
	defer c.advMu.Unlock()
	end := c.Now().Add(d)
	for n := 0; maxEvents <= 0 || n < maxEvents; n++ {
		if !c.runOne(end, true) {
			c.mu.Lock()
			if end.After(c.now) {
				c.now = end
			}
			c.mu.Unlock()
			return true
		}
	}
	return false
}

// StepUntil drives a test that mixes goroutines blocked on vnet I/O
// (TCP, TLS, UDPConn.ReadFrom) with virtual time. It runs callbacks one at
// a time, as Step does, until done reports true, yielding the processor
// after each callback and whenever nothing is scheduled so the goroutines
// can react. It never advances past the next scheduled callback, so a
// goroutine that reacts before the next callback is due sees exact
// virtual timing. wallTimeout is a real-time safety bound (default 10 s):
// StepUntil returns false when it passes.
func (c *Clock) StepUntil(done func() bool, wallTimeout time.Duration) bool {
	if wallTimeout <= 0 {
		wallTimeout = 10 * time.Second
	}
	deadline := time.Now().Add(wallTimeout)
	for !done() {
		if time.Now().After(deadline) {
			return false
		}
		for i := 0; i < 4; i++ {
			runtime.Gosched()
		}
		if done() {
			return true
		}
		if !c.Step() {
			runtime.Gosched()
		}
	}
	return true
}

// runOne pops and runs the next callback (bounded by limit when useLimit).
func (c *Clock) runOne(limit time.Time, useLimit bool) bool {
	c.mu.Lock()
	if len(c.events) == 0 || (useLimit && c.events[0].at.After(limit)) {
		c.mu.Unlock()
		return false
	}
	tm := heap.Pop(&c.events).(*Timer)
	tm.index = -1
	if tm.at.After(c.now) {
		c.now = tm.at
	}
	c.mu.Unlock()
	tm.fn()
	return true
}

type eventHeap []*Timer

func (h eventHeap) Len() int { return len(h) }
func (h eventHeap) Less(i, j int) bool {
	if !h[i].at.Equal(h[j].at) {
		return h[i].at.Before(h[j].at)
	}
	return h[i].seq < h[j].seq
}
func (h eventHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index = i
	h[j].index = j
}
func (h *eventHeap) Push(x any) {
	t := x.(*Timer)
	t.index = len(*h)
	*h = append(*h, t)
}
func (h *eventHeap) Pop() any {
	old := *h
	n := len(old)
	t := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return t
}

// Scheduler returns c as an rtc.Scheduler (callbacks run on the goroutine
// advancing the clock).
func (c *Clock) Scheduler() rtc.Scheduler { return clockScheduler{c} }

type clockScheduler struct{ c *Clock }

func (s clockScheduler) AfterFunc(d time.Duration, fn func()) func() bool {
	return s.c.AfterFunc(d, fn).Stop
}
