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
		fn()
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
func (l *loop) close(last func(), timeout time.Duration) {
	if last != nil {
		l.do(last)
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	if !l.inline {
		close(l.ch)
	}
	l.mu.Unlock()
	if !l.inline {
		select {
		case <-l.exited:
		case <-time.After(timeout):
		}
	}
}
