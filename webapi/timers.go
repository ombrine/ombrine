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
	fn       js.Value
	args     []js.Value
	src      string // string handler
	goFn     func() // internal timers
	canceled bool
	index    int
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
	nesting int // nesting level of the currently running timer task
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
	if ts.nesting >= 5 && delayMS < 4 {
		delayMS = 4
	}
	ts.nextID++
	ts.seq++
	d := time.Duration(delayMS * float64(time.Millisecond))
	t := &timer{id: ts.nextID, seq: ts.seq, when: w.host.Now().Add(d), interval: d, repeat: repeat, nesting: nesting}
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

// NextTimerDeadline returns the earliest pending timer time.
func (w *Window) NextTimerDeadline() (time.Time, bool) {
	if w.closed || len(w.timers.heap) == 0 {
		return time.Time{}, false
	}
	return w.timers.heap[0].when, true
}

// RunDueTimers runs every timer whose deadline is <= now, in deadline
// order (ties in scheduling order), each as its own task followed by a
// microtask checkpoint. Timers scheduled during the run with a deadline
// <= now also run.
func (w *Window) RunDueTimers(now time.Time) {
	defer w.guard("RunDueTimers", w.depth)
	ts := &w.timers
	for i := 0; i < 100000 && !w.closed && len(ts.heap) > 0; i++ {
		t := ts.heap[0]
		if t.when.After(now) {
			return
		}
		heap.Pop(&ts.heap)
		if t.canceled {
			continue
		}
		if t.repeat {
			ts.seq++
			t.seq = ts.seq
			iv := t.interval
			if t.nesting >= 5 && iv < 4*time.Millisecond {
				iv = 4 * time.Millisecond
			}
			t.when = t.when.Add(iv)
			if t.when.Before(now) && iv == 0 {
				t.when = now
			}
			t.nesting++
			heap.Push(&ts.heap, t)
		} else if t.id > 0 {
			delete(ts.byID, t.id)
		}
		w.runTimer(t)
	}
}

func (w *Window) runTimer(t *timer) {
	prev := w.timers.nesting
	w.timers.nesting = t.nesting
	defer func() { w.timers.nesting = prev }()
	if t.goFn != nil {
		w.depth++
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
	list := w.raf.list
	w.raf.list = nil
	w.raf.running = list // cancelAnimationFrame applies to them too
	defer func() { w.raf.running = nil }()
	for _, e := range list {
		if e.canceled || w.closed {
			continue
		}
		w.CallFunction(e.fn, w.global.Value(), js.Number(ts))
	}
}

func (w *Window) installTimers(win *Class) {
	timerFn := func(repeat bool) Fn {
		return func(c *Call) js.Value {
			h := c.Arg(0)
			t := w.newTimer(c.NumOr(1, 0), repeat)
			if h.IsCallable() {
				t.fn = h
				if len(c.Args) > 2 {
					t.args = append([]js.Value(nil), c.Args[2:]...)
				}
			} else {
				t.src = c.Str(0)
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
		didTimeout := false
		if o := c.Obj(1); o != nil {
			if tv := c.Get(o, "timeout"); !tv.IsUndefined() && w.toNum(tv) > 0 {
				didTimeout = false
			}
		}
		t := w.newTimer(1, false)
		start := w.nowMS()
		t.goFn = func() {
			dl := w.rt.NewObject()
			dl.DefineDataProperty("didTimeout", Bool(didTimeout), false, true, true)
			dl.DefineDataProperty("timeRemaining", w.Func("timeRemaining", 0, func(c *Call) js.Value {
				return Num(math.Max(0, 50-(w.nowMS()-start-1)))
			}).Value(), true, true, true)
			w.CallFunction(fn, w.global.Value(), dl.Value())
		}
		return Int(w.scheduleTimer(t))
	})
	win.Method("cancelIdleCallback", 1, func(c *Call) js.Value {
		w.clearTimer(int(c.Long(0)))
		return js.Undefined
	})
}
