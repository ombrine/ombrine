package pc

import (
	"sync"
	"time"

	"browser/rtc"
)

// loop is the transport loop: every piece of protocol state of a peer
// connection is touched only by functions run through do. In production
// it is one goroutine fed by a bounded queue; with Env.Inline (tests on
// the virtual clock) functions run on the calling goroutine, queued when
// re-entered, so a test that drives everything from one goroutine is
// deterministic.
type loop struct {
	inline bool
	sched  rtc.Scheduler

	mu      sync.Mutex
	closed  bool
	running bool     // inline: a function is executing
	queue   []func() // inline: re-entrant calls
	ch      chan func()
	exited  chan struct{}
	last    func()    // goroutine mode: run after the queue drains (close)
	onPanic func(any) // optional hook when a loop task panics
}

// loopQueue bounds the commands waiting for the goroutine loop.
const loopQueue = 4096

func newLoop(inline bool, sched rtc.Scheduler) *loop {
	if sched == nil {
		sched = rtc.SystemScheduler
	}
	l := &loop{inline: inline, sched: sched, exited: make(chan struct{})}
	if !inline {
		l.ch = make(chan func(), loopQueue)
		go l.run()
	}
	return l
}

func (l *loop) run() {
	defer close(l.exited)
	for fn := range l.ch {
		func() {
			defer func() {
				if r := recover(); r != nil && l.onPanic != nil {
					l.onPanic(r)
				}
			}()
			fn()
		}()
	}
	l.mu.Lock()
	last := l.last
	l.last = nil
	l.mu.Unlock()
	if last != nil {
		func() {
			defer func() {
				if r := recover(); r != nil && l.onPanic != nil {
					l.onPanic(r)
				}
			}()
			last()
		}()
	}
}

// do queues fn; it reports false when the loop is closed or its queue is
// full (the caller fails the operation).
func (l *loop) do(fn func()) bool {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return false
	}
	if !l.inline {
		select {
		case l.ch <- fn:
			l.mu.Unlock()
			return true
		default:
			l.mu.Unlock()
			return false
		}
	}
	if l.running {
		if len(l.queue) >= loopQueue {
			l.mu.Unlock()
			return false
		}
		l.queue = append(l.queue, fn)
		l.mu.Unlock()
		return true
	}
	l.running = true
	l.mu.Unlock()
	for {
		fn()
		l.mu.Lock()
		if len(l.queue) == 0 {
			l.running = false
			l.mu.Unlock()
			return true
		}
		fn = l.queue[0]
		l.queue[0] = nil
		l.queue = l.queue[1:]
		l.mu.Unlock()
	}
}

// after runs fn on the loop after d.
func (l *loop) after(d time.Duration, fn func()) (stop func() bool) {
	return l.sched.AfterFunc(d, func() { l.do(fn) })
}

// close stops accepting work; fn (may be nil) runs as the last function.
// In goroutine mode close waits up to timeout for the loop to finish.
// last runs even when the queue is full, and strictly after everything
// queued before close.
func (l *loop) close(last func(), timeout time.Duration) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	if !l.inline {
		l.last = last
		close(l.ch)
		l.mu.Unlock()
	} else if l.running {
		// Re-entered from a running function: the drain loop in do
		// runs it after the functions already queued.
		if last != nil {
			l.queue = append(l.queue, last)
		}
		l.mu.Unlock()
	} else {
		l.running = true // do now refuses work: nothing re-enters
		l.mu.Unlock()
		if last != nil {
			last()
		}
		l.mu.Lock()
		l.running = false
		l.mu.Unlock()
	}
	if !l.inline {
		select {
		case <-l.exited:
		case <-time.After(timeout):
		}
	}
}
