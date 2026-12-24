package main

// $262.agent (test262 INTERPRETING.md): agents are fresh Runtimes on their
// own goroutines, sharing SharedArrayBuffers with the main agent through
// broadcast. Each Runtime has a small event loop (tasks posted from other
// goroutines: setTimeout, Atomics.waitAsync settlements).

import (
	"math/big"
	"sync"
	"time"

	"browser/internal/sharedmem"
	"browser/js"
)

var processStart = time.Now()

// eventLoop queues tasks for one Runtime; post is goroutine-safe.
type eventLoop struct {
	mu     sync.Mutex
	tasks  []func() error
	wake   chan struct{}
	timers []*time.Timer // runtime goroutine only
	active int           // setTimeout callbacks not run yet (runtime goroutine only)
}

func newEventLoop() *eventLoop { return &eventLoop{wake: make(chan struct{}, 1)} }

func (l *eventLoop) post(fn func() error) bool {
	l.mu.Lock()
	if len(l.tasks) > 1<<20 {
		l.mu.Unlock()
		return false
	}
	l.tasks = append(l.tasks, fn)
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default:
	}
	return true
}

func (l *eventLoop) take() []func() error {
	l.mu.Lock()
	t := l.tasks
	l.tasks = nil
	l.mu.Unlock()
	return t
}

func (l *eventLoop) stop() {
	for _, t := range l.timers {
		t.Stop()
	}
	l.timers = nil
}

// install defines setTimeout and wires the Runtime's task poster.
func (l *eventLoop) install(rt *js.Runtime) {
	rt.SetTaskPoster(func(fn func()) bool {
		return l.post(func() error { fn(); return nil })
	})
	id := 0
	rt.Global().DefineDataProperty("setTimeout", rt.NewFunction("setTimeout", 2, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		if len(args) == 0 || !args[0].IsCallable() {
			return js.Undefined, rt.NewError(js.TypeError, "setTimeout: callback is not a function")
		}
		if len(l.timers) > 10000 {
			return js.Undefined, rt.NewError(js.RangeError, "too many timers")
		}
		cb := args[0]
		ms := 0.0
		if len(args) > 1 {
			f, err := rt.ToNumber(args[1])
			if err != nil {
				return js.Undefined, err
			}
			if f == f && f > 0 {
				ms = min(f, 1e9)
			}
		}
		var extra []js.Value
		if len(args) > 2 {
			extra = append(extra, args[2:]...)
		}
		l.active++
		l.timers = append(l.timers, time.AfterFunc(time.Duration(ms*float64(time.Millisecond)), func() {
			l.post(func() error {
				l.active--
				_, err := rt.Call(cb, js.Undefined, extra...)
				return err
			})
		}))
		id++
		return js.Number(float64(id)), nil
	}).Value(), true, false, true)
}

// run drains the microtasks and then runs tasks as they arrive while more
// is wanted and the deadline is not reached. It returns the first error
// (an uncaught exception of a task, or a termination).
func (l *eventLoop) run(rt *js.Runtime, more func() bool, deadline time.Time, quit <-chan struct{}) error {
	for {
		if err := rt.RunJobsErr(); err != nil {
			return err
		}
		if !more() {
			return nil
		}
		d := time.Until(deadline)
		if d <= 0 {
			return nil
		}
		t := time.NewTimer(d)
		select {
		case <-l.wake:
		case <-t.C:
		case <-quit:
		}
		t.Stop()
		if isClosed(quit) {
			return nil
		}
		for _, fn := range l.take() {
			if err := fn(); err != nil {
				return err
			}
			if err := rt.RunJobsErr(); err != nil {
				return err
			}
		}
	}
}

func isClosed(c <-chan struct{}) bool {
	if c == nil {
		return false
	}
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// pollSleep sleeps d, returning early with the Runtime's pending interrupt
// (time limit) or when quit is closed.
func pollSleep(rt *js.Runtime, d time.Duration, quit <-chan struct{}) error {
	end := time.Now().Add(d)
	for {
		if err := rt.CheckInterrupt(); err != nil {
			return err
		}
		if isClosed(quit) {
			return nil
		}
		rem := time.Until(end)
		if rem <= 0 {
			return nil
		}
		time.Sleep(min(rem, 5*time.Millisecond))
	}
}

func msArg(rt *js.Runtime, args []js.Value) (time.Duration, error) {
	if len(args) == 0 {
		return 0, nil
	}
	f, err := rt.ToNumber(args[0])
	if err != nil || f != f || f <= 0 {
		return 0, err
	}
	return time.Duration(min(f, 60e3) * float64(time.Millisecond)), nil
}

type bmsg struct {
	buf *sharedmem.Buffer
	num float64
	big *big.Int
}

type agent struct {
	rt   *js.Runtime
	msgs chan bmsg
	loop *eventLoop
}

// agentGroup holds the agents started by one test.
type agentGroup struct {
	r       *runner
	mu      sync.Mutex
	agents  []*agent
	reports []string
	quit    chan struct{}
	wg      sync.WaitGroup
}

func newAgentGroup(r *runner) *agentGroup { return &agentGroup{r: r, quit: make(chan struct{})} }

func monotonicNow() js.Value {
	return js.Number(float64(time.Since(processStart).Nanoseconds()) / 1e6)
}

// installMain defines $262.agent in the main agent's Runtime.
func (g *agentGroup) installMain(rt *js.Runtime, d262 *js.Object) {
	ag := rt.NewObject()
	fn := func(name string, n int, f js.NativeFunc) {
		ag.DefineDataProperty(name, rt.NewFunction(name, n, f).Value(), true, false, true)
	}
	fn("start", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		if len(args) == 0 {
			return js.Undefined, nil
		}
		src, err := rt.ToString(args[0])
		if err != nil {
			return js.Undefined, err
		}
		g.mu.Lock()
		n := len(g.agents)
		g.mu.Unlock()
		if n >= 64 {
			return js.Undefined, rt.NewError(js.RangeError, "too many agents")
		}
		g.start(src)
		return js.Undefined, nil
	})
	fn("broadcast", 2, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		var buf *sharedmem.Buffer
		if len(args) > 0 && args[0].Object() != nil {
			buf = args[0].Object().SharedBuffer()
		}
		if buf == nil {
			return js.Undefined, rt.NewError(js.TypeError, "broadcast: not a SharedArrayBuffer")
		}
		m := bmsg{buf: buf}
		if len(args) > 1 {
			if b := args[1].BigInt(); b != nil {
				m.big = new(big.Int).Set(b)
			} else {
				f, err := rt.ToNumber(args[1])
				if err != nil {
					return js.Undefined, err
				}
				m.num = f
			}
		}
		g.mu.Lock()
		agents := append([]*agent(nil), g.agents...)
		g.mu.Unlock()
		// blocks until every agent has taken the message
		for _, a := range agents {
			for sent := false; !sent; {
				select {
				case a.msgs <- m:
					sent = true
				case <-time.After(5 * time.Millisecond):
					if err := rt.CheckInterrupt(); err != nil {
						return js.Undefined, err
					}
				}
			}
		}
		return js.Undefined, nil
	})
	fn("getReport", 0, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if len(g.reports) == 0 {
			return js.Null, nil
		}
		s := g.reports[0]
		g.reports = g.reports[1:]
		return js.String(s), nil
	})
	fn("sleep", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		d, err := msArg(rt, args)
		if err != nil {
			return js.Undefined, err
		}
		return js.Undefined, pollSleep(rt, d, nil)
	})
	fn("monotonicNow", 0, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		return monotonicNow(), nil
	})
	d262.DefineDataProperty("agent", ag.Value(), true, false, true)
}

// start runs src in a new agent.
func (g *agentGroup) start(src string) {
	rt := js.New()
	rt.SetTimeLimit(g.r.timeout)
	rt.SetMemoryLimit(g.r.memLimit)
	a := &agent{rt: rt, msgs: make(chan bmsg), loop: newEventLoop()}
	g.mu.Lock()
	g.agents = append(g.agents, a)
	g.mu.Unlock()
	g.wg.Add(1)
	go g.runAgent(a, src)
}

func (g *agentGroup) runAgent(a *agent, src string) {
	defer g.wg.Done()
	defer func() { recover() }()
	defer a.loop.stop()
	rt := a.rt
	var cb js.Value
	gl := rt.Global()
	gl.DefineDataProperty("print", rt.NewFunction("print", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		return js.Undefined, nil
	}).Value(), true, false, true)
	a.loop.install(rt)
	d262 := rt.NewObject()
	ag := rt.NewObject()
	fn := func(name string, n int, f js.NativeFunc) {
		ag.DefineDataProperty(name, rt.NewFunction(name, n, f).Value(), true, false, true)
	}
	fn("receiveBroadcast", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		if len(args) > 0 && args[0].IsCallable() {
			cb = args[0]
		}
		return js.Undefined, nil
	})
	fn("report", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		s := "undefined"
		if len(args) > 0 {
			var err error
			if s, err = rt.ToString(args[0]); err != nil {
				return js.Undefined, err
			}
		}
		g.mu.Lock()
		if len(g.reports) < 10000 {
			g.reports = append(g.reports, s)
		}
		g.mu.Unlock()
		return js.Undefined, nil
	})
	fn("leaving", 0, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		return js.Undefined, nil
	})
	fn("sleep", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		d, err := msArg(rt, args)
		if err != nil {
			return js.Undefined, err
		}
		return js.Undefined, pollSleep(rt, d, g.quit)
	})
	fn("monotonicNow", 0, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		return monotonicNow(), nil
	})
	d262.DefineDataProperty("agent", ag.Value(), true, false, true)
	d262.DefineDataProperty("global", gl.Value(), true, false, true)
	gl.DefineDataProperty("$262", d262.Value(), true, false, true)

	if _, err := rt.RunScript("agent.js", src); err != nil && js.IsInterrupted(err) {
		return
	}
	for {
		if rt.RunJobsErr() != nil || isClosed(g.quit) {
			return
		}
		select {
		case <-g.quit:
			return
		case m := <-a.msgs:
			if isClosed(g.quit) || !cb.IsCallable() {
				continue
			}
			sab := rt.NewSharedArrayBuffer(m.buf)
			num := js.Number(m.num)
			if m.big != nil {
				num = js.BigInt(m.big)
			}
			if _, err := rt.Call(cb, js.Undefined, sab.Value(), num); err != nil && js.IsInterrupted(err) && isClosed(g.quit) {
				return
			}
		case <-a.loop.wake:
			for _, f := range a.loop.take() {
				if isClosed(g.quit) {
					return
				}
				f()
				if rt.RunJobsErr() != nil && isClosed(g.quit) {
					return
				}
			}
		}
	}
}

// stop terminates the group's agents and waits (bounded) for them.
func (g *agentGroup) stop() {
	close(g.quit)
	g.mu.Lock()
	agents := g.agents
	g.mu.Unlock()
	for _, a := range agents {
		a.rt.Interrupt("test finished")
	}
	done := make(chan struct{})
	go func() { g.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}
