package sharedmem

import (
	"sync"
	"sync/atomic"
	"time"
)

// WaitResult is the outcome of a wait.
type WaitResult uint8

// Wait results.
const (
	// WaitOK: woken by Notify ("ok").
	WaitOK WaitResult = iota
	// WaitNotEqual: the value differed from the expected one ("not-equal").
	WaitNotEqual
	// WaitTimedOut: the timeout expired ("timed-out").
	WaitTimedOut
	// WaitInterrupted: the agent was interrupted (terminate the script).
	WaitInterrupted
	// WaitPending: WaitAsync registered a waiter; done will be called.
	WaitPending
	// WaitTooMany: WaitAsync refused a waiter (MaxAsyncWaiters).
	WaitTooMany
	// WaitInvalid: the offset or size is invalid.
	WaitInvalid
)

func (r WaitResult) String() string {
	switch r {
	case WaitOK:
		return "ok"
	case WaitNotEqual:
		return "not-equal"
	case WaitTimedOut:
		return "timed-out"
	case WaitInterrupted:
		return "interrupted"
	case WaitPending:
		return "pending"
	case WaitTooMany:
		return "too-many"
	}
	return "invalid"
}

// Forever is the timeout of a wait without one.
const Forever time.Duration = -1

// TimeoutFromMillis converts an ECMAScript timeout in milliseconds (already
// ToNumber'd; NaN means +Infinity, negatives mean 0) to a Duration.
func TimeoutFromMillis(ms float64) time.Duration {
	switch {
	case ms != ms: // NaN
		return Forever
	case ms <= 0:
		return 0
	case ms >= float64(1<<62)/1e6:
		return Forever
	}
	d := time.Duration(ms * 1e6)
	if d <= 0 && ms > 0 {
		d = 1
	}
	return d
}

// Agent is one thread of execution that may wait on shared memory.
type Agent struct {
	canBlock atomic.Bool

	mu          sync.Mutex
	intr        chan struct{} // closed while interrupted
	interrupted bool
	blockHook   func(blocking bool)
}

// NewAgent returns an agent; canBlock is [[CanBlock]] (false for a
// window's event loop).
func NewAgent(canBlock bool) *Agent {
	a := &Agent{intr: make(chan struct{})}
	a.canBlock.Store(canBlock)
	return a
}

// CanBlock reports whether the agent may block in Wait.
func (a *Agent) CanBlock() bool { return a != nil && a.canBlock.Load() }

// SetCanBlock changes [[CanBlock]] (a js.Runtime that becomes a window's
// event loop after its agent was handed out). Safe from any goroutine.
func (a *Agent) SetCanBlock(canBlock bool) {
	if a != nil {
		a.canBlock.Store(canBlock)
	}
}

// Interrupt wakes the agent's current wait, and makes later waits return
// WaitInterrupted at once, until ClearInterrupt. Safe from any goroutine.
func (a *Agent) Interrupt() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if !a.interrupted {
		a.interrupted = true
		close(a.intr)
	}
	a.mu.Unlock()
}

// ClearInterrupt ends the interrupted state.
func (a *Agent) ClearInterrupt() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.interrupted {
		a.interrupted = false
		a.intr = make(chan struct{})
	}
	a.mu.Unlock()
}

// Interrupted reports whether the agent is interrupted.
func (a *Agent) Interrupted() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.interrupted
}

// SetBlockHook registers a function called on the waiting goroutine with
// true just before a Wait blocks and false right after it wakes (the js
// runtime stops its time-limit clock meanwhile).
func (a *Agent) SetBlockHook(f func(blocking bool)) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.blockHook = f
	a.mu.Unlock()
}

func (a *Agent) state() (<-chan struct{}, func(bool)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.intr, a.blockHook
}

// waiter is one entry of a waiter list.
type waiter struct {
	prev, next *waiter
	list       *waitList
	notified   bool
	ch         chan struct{}    // synchronous waiter: signalled by Notify
	done       func(WaitResult) // asynchronous waiter
	timer      *time.Timer
}

// waitList is the FIFO waiter list of one byte offset.
type waitList struct {
	head, tail *waiter
	off        int
}

func (l *waitList) push(w *waiter) {
	w.list = l
	w.prev = l.tail
	if l.tail != nil {
		l.tail.next = w
	} else {
		l.head = w
	}
	l.tail = w
}

func (l *waitList) remove(w *waiter) {
	if w.prev != nil {
		w.prev.next = w.next
	} else {
		l.head = w.next
	}
	if w.next != nil {
		w.next.prev = w.prev
	} else {
		l.tail = w.prev
	}
	w.prev, w.next, w.list = nil, nil, nil
}

// enqueue adds w to the list of off. Caller holds wmu.
func (b *Buffer) enqueue(off int, w *waiter) {
	if b.waiters == nil {
		b.waiters = make(map[int]*waitList)
	}
	l := b.waiters[off]
	if l == nil {
		l = &waitList{off: off}
		b.waiters[off] = l
	}
	l.push(w)
	if w.done != nil {
		b.nasync++
	}
}

// dequeue removes w from its list if it is still queued. Caller holds wmu.
func (b *Buffer) dequeue(w *waiter) bool {
	l := w.list
	if l == nil {
		return false
	}
	l.remove(w)
	if l.head == nil {
		delete(b.waiters, l.off)
	}
	if w.done != nil {
		b.nasync--
	}
	return true
}

// Wait blocks the calling goroutine (agent a) until a Notify at off, the
// timeout (Forever: none) or an interrupt of a, if the size-byte value at
// off equals expected (truncated to size); else it returns WaitNotEqual.
// The comparison and the enqueueing are atomic with respect to Notify.
// Callers check a.CanBlock() and the access before (see the package
// comment).
func (b *Buffer) Wait(a *Agent, off, size int, expected uint64, timeout time.Duration) WaitResult {
	if !b.valid(off, size) {
		return WaitInvalid
	}
	var intr <-chan struct{}
	var hook func(bool)
	if a != nil {
		intr, hook = a.state()
		select {
		case <-intr:
			return WaitInterrupted
		default:
		}
	}
	b.wmu.Lock()
	if b.Load(off, size) != expected&mask(size) {
		b.wmu.Unlock()
		return WaitNotEqual
	}
	if timeout == 0 {
		b.wmu.Unlock()
		return WaitTimedOut
	}
	w := &waiter{ch: make(chan struct{}, 1)}
	b.enqueue(off, w)
	b.wmu.Unlock()

	var tc <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		tc = t.C
	}
	if hook != nil {
		hook(true)
		defer hook(false)
	}
	res := WaitOK
	select {
	case <-w.ch:
		return WaitOK
	case <-tc:
		res = WaitTimedOut
	case <-intr:
		res = WaitInterrupted
	}
	b.wmu.Lock()
	defer b.wmu.Unlock()
	if w.notified {
		// Notify dequeued us concurrently: it counted us as woken
		if res == WaitInterrupted {
			return WaitInterrupted
		}
		return WaitOK
	}
	b.dequeue(w)
	return res
}

// AsyncWaiter is a pending WaitAsync registration.
type AsyncWaiter struct {
	b *Buffer
	w *waiter
}

// WaitAsync is the non-blocking Wait of Atomics.waitAsync: if the value at
// off equals expected it registers a waiter and returns WaitPending; done
// is then called exactly once, from another goroutine (Notify's caller or
// a timer), with WaitOK or WaitTimedOut, unless Cancel runs first. done
// must not block (post a task to the agent's event loop). Otherwise it
// returns WaitNotEqual, WaitTimedOut (a zero timeout), WaitTooMany or
// WaitInvalid without calling done.
func (b *Buffer) WaitAsync(off, size int, expected uint64, timeout time.Duration, done func(WaitResult)) (WaitResult, *AsyncWaiter) {
	if !b.valid(off, size) || done == nil {
		return WaitInvalid, nil
	}
	b.wmu.Lock()
	defer b.wmu.Unlock()
	if b.Load(off, size) != expected&mask(size) {
		return WaitNotEqual, nil
	}
	if timeout == 0 {
		return WaitTimedOut, nil
	}
	if b.nasync >= MaxAsyncWaiters {
		return WaitTooMany, nil
	}
	w := &waiter{done: done}
	b.enqueue(off, w)
	if timeout > 0 {
		w.timer = time.AfterFunc(timeout, func() {
			b.wmu.Lock()
			ok := b.dequeue(w)
			b.wmu.Unlock()
			if ok {
				done(WaitTimedOut)
			}
		})
	}
	return WaitPending, &AsyncWaiter{b: b, w: w}
}

// Cancel removes a pending asynchronous waiter (its agent is going away).
// It reports whether the waiter was still pending; if so done will not be
// called.
func (aw *AsyncWaiter) Cancel() bool {
	if aw == nil {
		return false
	}
	aw.b.wmu.Lock()
	ok := aw.b.dequeue(aw.w)
	aw.b.wmu.Unlock()
	if ok && aw.w.timer != nil {
		aw.w.timer.Stop()
	}
	return ok
}

// Notify wakes up to count waiters (count < 0: all) waiting at off, in FIFO
// order, and returns how many it woke. Asynchronous waiters' done
// callbacks run after the waiter list is unlocked, on this goroutine.
func (b *Buffer) Notify(off, count int) int {
	if off < 0 || count == 0 {
		return 0
	}
	var async []*waiter
	n := 0
	b.wmu.Lock()
	if l := b.waiters[off]; l != nil {
		for w := l.head; w != nil && (count < 0 || n < count); {
			next := w.next
			b.dequeue(w)
			w.notified = true
			if w.done != nil {
				if w.timer != nil {
					w.timer.Stop()
				}
				async = append(async, w)
			} else {
				w.ch <- struct{}{} // buffered (1), sent once
			}
			n++
			w = next
		}
	}
	b.wmu.Unlock()
	for _, w := range async {
		w.done(WaitOK)
	}
	return n
}

// Waiters returns the number of waiters (synchronous and asynchronous)
// queued at off (tests, $262.agent.getReport-style diagnostics).
func (b *Buffer) Waiters(off int) int {
	b.wmu.Lock()
	defer b.wmu.Unlock()
	n := 0
	if l := b.waiters[off]; l != nil {
		for w := l.head; w != nil; w = w.next {
			n++
		}
	}
	return n
}
