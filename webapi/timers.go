package webapi

import (
	"container/heap"
	"math"
	"time"

	"browser/js"
)

// timer is a setTimeout/setInterval entry (or an internal callback).
type timer struct {
	id       int
	seq      uint64
	when     time.Time
	interval time.Duration
	repeat   bool
	nesting  int
	zero     bool // scheduled with a zero delay (Blink's immediate timers; timerthrottle.go)
	fn       js.Value
	args     []js.Value
	src      string // string handler
	goFn     func() // internal timers
	canceled bool
	index    int
	gseq     uint64 // scheduling order among the windows of the frame tree (agent.go), 0 outside one
}

type timerHeap []*timer

func (h timerHeap) Len() int { return len(h) }
func (h timerHeap) Less(i, j int) bool {
	if !h[i].when.Equal(h[j].when) {
		return h[i].when.Before(h[j].when)
	}
	return h[i].seq < h[j].seq
}
func (h timerHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i]; h[i].index = i; h[j].index = j }
func (h *timerHeap) Push(x any)   { t := x.(*timer); t.index = len(*h); *h = append(*h, t) }
func (h *timerHeap) Pop() any {
	old := *h
	n := len(old)
	t := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return t
}

type timerState struct {
	heap    timerHeap
	byID    map[int]*timer
	nextID  int
	seq     uint64
	nesting int    // nesting level of the currently running timer task
	yieldTo *timer // another window's timer this window's last pass yielded to (RunDueTimers)

	thr throttleState // background throttling (timerthrottle.go)

	idle idleState // requestIdleCallback
}

// maxTimers bounds the number of pending timers per window.
const maxTimers = 100000

func (w *Window) newTimer(delayMS float64, repeat bool) *timer {
	ts := &w.timers
	if ts.byID == nil {
		ts.byID = map[int]*timer{}
	}
	if math.IsNaN(delayMS) || delayMS < 0 {
		delayMS = 0
	}
	if delayMS > 2147483647 {
		delayMS = 2147483647
	}
	nesting := ts.nesting + 1
	zero := delayMS == 0
	if ts.nesting >= 5 && delayMS < 4 {
		delayMS = 4
	}
	ts.nextID++
	ts.seq++
	d := time.Duration(delayMS * float64(time.Millisecond))
	t := &timer{id: ts.nextID, seq: ts.seq, when: w.host.Now().Add(d), interval: d, repeat: repeat, nesting: nesting, zero: zero}
	if a := w.agent; a != nil {
		a.timerSeq++
		t.gseq = a.timerSeq
	}
	return t
}

func (w *Window) scheduleTimer(t *timer) int {
	ts := &w.timers
	if len(ts.heap) >= maxTimers {
		return 0
	}
	heap.Push(&ts.heap, t)
	if t.id > 0 {
		ts.byID[t.id] = t
	}
	return t.id
}

// addTimer schedules an internal Go callback (not visible to JS ids).
func (w *Window) addTimer(delayMS float64, repeat bool, fn func()) int {
	t := w.newTimer(delayMS, repeat)
	t.goFn = fn
	return w.scheduleTimer(t)
}

func (w *Window) clearTimer(id int) {
	if t := w.timers.byID[id]; t != nil {
		t.canceled = true
		delete(w.timers.byID, id)
		if t.index >= 0 && t.index < len(w.timers.heap) && w.timers.heap[t.index] == t {
			heap.Remove(&w.timers.heap, t.index)
		}
	}
}

// NextTimerDeadline returns the earliest pending timer time: in a hidden
// page, the earliest throttled wake-up (timerthrottle.go).
func (w *Window) NextTimerDeadline() (time.Time, bool) {
	if w.closed || len(w.timers.heap) == 0 {
		return time.Time{}, false
	}
	if m := w.throttleModeAt(w.host.Now()); m.on {
		return w.throttledNextDeadline(m), true
	}
	return w.timers.heap[0].when, true
}

// Timer pass limits: one RunDueTimers call runs at most timerPassMax
// callbacks and stops after the callback that ends past timerPassBudget
// (wall clock), so that input, rendering, Stop and Close interleave with
// a timer storm. Timers still due run in the next pass.
const (
	timerPassMax    = 64
	timerPassBudget = 8 * time.Millisecond
)

// RunDueTimers runs the timers whose deadline is <= now, in deadline
// order (ties in scheduling order), each as its own task followed by a
// microtask checkpoint, within the pass limits above. Timers scheduled
// during the pass with a deadline <= now may also run. A repeating timer
// is re-armed interval after its previous deadline, but never before the
// current time: missed ticks are dropped instead of building a backlog.
// The pass ends early when the window is closed or interrupted
// (Interrupt: Stop, Close, the page-unresponsive dialog), and before a
// timer when another window of the frame tree has a due timer scheduled
// before it: the windows share one event loop, whose timer tasks run in
// deadline and scheduling order across documents (a frame's timers set
// before the parent's run first, as in browsers), while the host runs the
// windows' passes one document after the other.
//
// In a hidden page (timerthrottle.go) a due timer runs only once its
// throttled wake-up has come; the others wait in the heap.
func (w *Window) RunDueTimers(now time.Time) {
	defer w.guard("RunDueTimers", w.depth)
	ts := &w.timers
	w.stopPass.Store(false)
	if m := w.throttleModeAt(now); m.on {
		w.runThrottledTimers(now, m)
		return
	}
	start := time.Now()
	for i := 0; i < timerPassMax && !w.halted() && len(ts.heap) > 0; i++ {
		if i > 0 && (w.stopPass.Load() || time.Since(start) >= timerPassBudget) {
			return
		}
		t := ts.heap[0]
		if t.when.After(now) {
			return
		}
		if a := w.agent; a != nil {
			// yield to an earlier timer of another window (its pass
			// runs it); if that timer is still pending at the next pass
			// (its window gets no passes), run one of ours anyway
			if o := a.earlierTimer(w, t, now); o != nil && ts.yieldTo != o {
				ts.yieldTo = o
				return
			}
			ts.yieldTo = nil
		}
		heap.Pop(&ts.heap)
		if t.canceled {
			continue
		}
		if t.repeat {
			ts.seq++
			t.seq = ts.seq
			if a := w.agent; a != nil {
				a.timerSeq++
				t.gseq = a.timerSeq
			}
			iv := t.interval
			if t.nesting >= 5 && iv < 4*time.Millisecond {
				iv = 4 * time.Millisecond
			}
			t.when = t.when.Add(iv)
			if cur := w.host.Now(); t.when.Before(cur) {
				t.when = cur // drop missed ticks
			}
			if t.nesting < math.MaxInt32 {
				t.nesting++
			}
			heap.Push(&ts.heap, t)
		} else if t.id > 0 {
			delete(ts.byID, t.id)
		}
		w.runTimer(t)
	}
}

// runThrottledTimers is RunDueTimers under throttling mode m: the due
// timers whose wake-up has come run in deadline order; the CPU budget is
// charged with the callbacks' run time; repeating timers re-arm on their
// interval grid after the current time.
func (w *Window) runThrottledTimers(now time.Time, m throttleMode) {
	ts := &w.timers
	pg := &m.top.timers.thr
	var held []*timer // due, but their wake-up has not come
	defer func() {
		for _, t := range held {
			if !t.canceled {
				heap.Push(&ts.heap, t)
			}
		}
	}()
	start := time.Now()
	ran := 0
	for ran < timerPassMax && !w.halted() && len(ts.heap) > 0 {
		if ran > 0 && (w.stopPass.Load() || time.Since(start) >= timerPassBudget) {
			return
		}
		t := ts.heap[0]
		if t.when.After(now) {
			return
		}
		if t.canceled {
			heap.Pop(&ts.heap)
			continue
		}
		if w.timerWake(t, m).After(now) {
			heap.Pop(&ts.heap)
			held = append(held, t)
			continue
		}
		if a := w.agent; a != nil {
			if o := a.earlierTimer(w, t, now); o != nil && ts.yieldTo != o {
				ts.yieldTo = o
				return
			}
			ts.yieldTo = nil
		}
		heap.Pop(&ts.heap)
		ran++
		throttled := t.throttleable()
		if m.intensive && throttled && t.nesting > throttleHighNesting {
			pg.lastIntensive = now
		}
		if t.repeat {
			ts.seq++
			t.seq = ts.seq
			if a := w.agent; a != nil {
				a.timerSeq++
				t.gseq = a.timerSeq
			}
			iv := t.interval
			if t.nesting >= 5 && iv < 4*time.Millisecond {
				iv = 4 * time.Millisecond
			}
			throttledRearm(t, iv, w.host.Now())
			if t.nesting < math.MaxInt32 {
				t.nesting++
			}
			heap.Push(&ts.heap, t)
		} else if t.id > 0 {
			delete(ts.byID, t.id)
		}
		if !m.budget || !throttled {
			w.runTimer(t)
			continue
		}
		clock := ts.thr.costNow
		if clock == nil {
			clock = time.Now
		}
		t0 := clock()
		w.runTimer(t)
		pg.chargeBudget(clock().Sub(t0))
	}
}

func (w *Window) runTimer(t *timer) {
	prev := w.timers.nesting
	w.timers.nesting = t.nesting
	defer func() { w.timers.nesting = prev }()
	if t.goFn != nil {
		w.enter()
		func() {
			defer w.guard("timer", w.depth)
			t.goFn()
		}()
		w.exit()
		return
	}
	if t.src != "" {
		w.ExecuteScript(nil, t.src, w.docURL().String())
		return
	}
	w.CallFunction(t.fn, w.global.Value(), t.args...)
}

// ---------------------------------------------------------------------------
// requestAnimationFrame

type rafEntry struct {
	id       int
	fn       js.Value
	canceled bool
}

type rafState struct {
	list    []*rafEntry
	running []*rafEntry // the callbacks of the frame being run
	nextID  int
}

// HasAnimationFrameCallbacks reports whether rAF callbacks are pending.
func (w *Window) HasAnimationFrameCallbacks() bool {
	for _, e := range w.raf.list {
		if !e.canceled {
			return true
		}
	}
	return false
}

// RunAnimationFrameCallbacks runs the callbacks registered before this
// call with the frame timestamp ts (ms, performance.now() timebase).
// Callbacks registered during the run wait for the next frame.
func (w *Window) RunAnimationFrameCallbacks(ts float64) {
	defer w.guard("RunAnimationFrameCallbacks", w.depth)
	ts = w.clampMS(ts) // the frame time a script sees is coarsened (timeclamp.go)
	list := w.raf.list
	w.raf.list = nil
	w.stopPass.Store(false)
	w.raf.running = list // cancelAnimationFrame applies to them too
	defer func() {
		w.raf.running = nil
		// Flush GPU WebGL commands drawn during rAF right away so the
		// GPU helper executes them in parallel with layout and paint.
		w.flushWebGLGPU()
	}()
	for i, e := range list {
		if w.halted() {
			return
		}
		if e.canceled {
			continue
		}
		if w.stopPass.Load() {
			// interrupted (Stop, Close): the rest waits for the next frame
			w.raf.list = append(append([]*rafEntry(nil), list[i:]...), w.raf.list...)
			w.host.RequestRender()
			return
		}
		w.CallFunction(e.fn, w.global.Value(), js.Number(ts))
	}
}

func (w *Window) installTimers(win *Class) {
	timerFn := func(repeat bool) Fn {
		return func(c *Call) js.Value {
			h := c.Arg(0)
			var src string
			if !h.IsCallable() {
				// a string handler: CSP 'unsafe-eval' (csp.go); blocked,
				// the violation is reported and no timer is created
				// (Chromium returns 0, nothing is thrown)
				// Trusted Types first (trustedtypes.go: a TypeError when
				// blocked), as in Chromium
				op := "setTimeout"
				if repeat {
					op = "setInterval"
				}
				src = w.ttTimerSource(c, h, op)
				if w.cspAllowsEval(src) != "" {
					c.NumOr(1, 0)
					return Int(0)
				}
			}
			delay := c.NumOr(1, 0)
			if w.scr != nil {
				var blocked bool
				delay, blocked = w.scriptletCheckTimer(repeat, h, src, delay)
				if blocked {
					w.timers.nextID++
					return Int(w.timers.nextID)
				}
			}
			t := w.newTimer(delay, repeat)
			if h.IsCallable() {
				t.fn = h
				if len(c.Args) > 2 {
					t.args = append([]js.Value(nil), c.Args[2:]...)
				}
			} else {
				t.src = src
				if t.src == "" {
					t.src = " "
				}
			}
			return Int(w.scheduleTimer(t))
		}
	}
	clear := func(c *Call) js.Value {
		if c.Has(0) {
			w.clearTimer(int(c.Long(0)))
		}
		return js.Undefined
	}
	win.Method("setTimeout", 1, timerFn(false))
	win.Method("setInterval", 1, timerFn(true))
	win.Method("clearTimeout", 0, clear)
	win.Method("clearInterval", 0, clear)
	win.Method("queueMicrotask", 1, func(c *Call) js.Value {
		c.Need(1)
		fn := c.Arg(0)
		if !fn.IsCallable() {
			c.TypeError("parameter 1 is not of type 'Function'.")
		}
		w.rt.EnqueueJob(func() {
			if _, err := w.rt.Call(fn, js.Undefined); err != nil {
				w.reportException(err)
			}
		})
		return js.Undefined
	})
	win.Method("requestAnimationFrame", 1, func(c *Call) js.Value {
		c.Need(1)
		fn := c.Arg(0)
		if !fn.IsCallable() {
			c.TypeError("parameter 1 is not of type 'Function'.")
		}
		if w.scr != nil && w.scriptletBlockRAF(fn) {
			w.raf.nextID++
			return Int(w.raf.nextID)
		}
		if len(w.raf.list) > maxTimers {
			return Int(0)
		}
		w.raf.nextID++
		w.raf.list = append(w.raf.list, &rafEntry{id: w.raf.nextID, fn: fn})
		w.host.RequestRender()
		return Int(w.raf.nextID)
	})
	win.Method("cancelAnimationFrame", 1, func(c *Call) js.Value {
		id := int(c.Long(0))
		for _, l := range [][]*rafEntry{w.raf.list, w.raf.running} {
			for _, e := range l {
				if e.id == id {
					e.canceled = true
				}
			}
		}
		return js.Undefined
	})
	win.Method("requestIdleCallback", 1, func(c *Call) js.Value {
		c.Need(1)
		fn := c.Arg(0)
		if !fn.IsCallable() {
			c.TypeError("parameter 1 is not of type 'Function'.")
		}
		timeout := 0.0
		if o := c.Obj(1); o != nil {
			if tv := c.Get(o, "timeout"); !tv.IsUndefined() {
				if v := w.toNum(tv); v > 0 && !math.IsInf(v, 0) {
					timeout = v
				}
			}
		}
		return Int(w.requestIdle(fn, timeout))
	})
	win.Method("cancelIdleCallback", 1, func(c *Call) js.Value {
		w.cancelIdle(int(c.Long(0)))
		return js.Undefined
	})
}

// ---------------------------------------------------------------------------
// requestIdleCallback (W3C Cooperative Scheduling of Background Tasks)
//
// The host's event loop starts idle periods when it has nothing else to
// do (RunIdleCallbacks, with the period's deadline: at most 50 ms, and
// before the next timer or rendering step). A callback runs either in an
// idle period, where deadline.timeRemaining() counts down to the period's
// end, or, when its timeout elapses first, as a timer task with
// didTimeout true and timeRemaining() 0. Hosts that never drive idle
// periods (SetIdleDriven not called) get the callbacks as 1 ms timers
// with a 50 ms budget.

type idleEntry struct {
	id      int
	fn      js.Value
	timer   int // timeout timer (0: none)
	removed bool
}

type idleState struct {
	list   []*idleEntry
	nextID int
	driven bool // the host runs idle periods
}

// maxIdlePeriod is the longest idle period (spec: 50 ms).
const maxIdlePeriod = 50 * time.Millisecond

// SetIdleDriven tells the window that its host runs idle periods with
// RunIdleCallbacks (otherwise idle callbacks run as short timers).
func (w *Window) SetIdleDriven() { w.timers.idle.driven = true }

// HasIdleCallbacks reports whether idle callbacks are pending.
// They are not run 10 s after the page was hidden (timerthrottle.go).
func (w *Window) HasIdleCallbacks() bool {
	return !w.closed && len(w.timers.idle.list) > 0 && !w.idleSuspended()
}

// RunIdleCallbacks runs an idle period ending at deadline: the idle
// callbacks pending at the call run in order, each as its own task, while
// time remains. Callbacks requested during the period wait for the next.
func (w *Window) RunIdleCallbacks(deadline time.Time) {
	defer w.guard("RunIdleCallbacks", w.depth)
	is := &w.timers.idle
	if max := w.host.Now().Add(maxIdlePeriod); deadline.After(max) {
		deadline = max
	}
	n := len(is.list)
	for i := 0; i < n && len(is.list) > 0 && !w.closed; i++ {
		if !w.host.Now().Before(deadline) {
			return
		}
		e := is.list[0]
		is.list[0] = nil
		is.list = is.list[1:]
		w.runIdle(e, deadline, false)
	}
}

func (w *Window) requestIdle(fn js.Value, timeoutMS float64) int {
	is := &w.timers.idle
	if len(is.list) >= maxTimers {
		return 0
	}
	is.nextID++
	e := &idleEntry{id: is.nextID, fn: fn}
	is.list = append(is.list, e)
	if timeoutMS > 0 {
		e.timer = w.addTimer(timeoutMS, false, func() {
			if w.takeIdle(e) {
				w.runIdle(e, time.Time{}, true)
			}
		})
	}
	if !is.driven {
		w.addTimer(1, false, func() {
			if w.takeIdle(e) {
				w.runIdle(e, w.host.Now().Add(maxIdlePeriod), false)
			}
		})
	}
	return e.id
}

// takeIdle removes e from the pending list; false if it already ran or
// was cancelled.
func (w *Window) takeIdle(e *idleEntry) bool {
	if e.removed {
		return false
	}
	is := &w.timers.idle
	for i, x := range is.list {
		if x == e {
			copy(is.list[i:], is.list[i+1:])
			is.list[len(is.list)-1] = nil
			is.list = is.list[:len(is.list)-1]
			break
		}
	}
	e.removed = true
	return true
}

func (w *Window) cancelIdle(id int) {
	for _, e := range w.timers.idle.list {
		if e.id == id {
			w.takeIdle(e)
			if e.timer != 0 {
				w.clearTimer(e.timer)
			}
			return
		}
	}
}

// runIdle invokes an idle callback with an IdleDeadline for deadline (a
// timed-out callback has no time remaining).
func (w *Window) runIdle(e *idleEntry, deadline time.Time, timedOut bool) {
	e.removed = true
	if e.timer != 0 && !timedOut {
		w.clearTimer(e.timer)
	}
	dl := w.rt.NewObject()
	dl.DefineDataProperty("didTimeout", Bool(timedOut), false, true, true)
	dl.DefineDataProperty("timeRemaining", w.Func("timeRemaining", 0, func(c *Call) js.Value {
		if timedOut {
			return Num(0)
		}
		// deadline - performance.now(), both clamped (timeclamp.go)
		ms := w.clampMS(float64(deadline.Sub(w.timeOrigin))/float64(time.Millisecond)) - w.nowMS()
		return Num(math.Max(0, math.Min(ms, float64(maxIdlePeriod/time.Millisecond))))
	}).Value(), true, true, true)
	w.CallFunction(e.fn, w.global.Value(), dl.Value())
}
