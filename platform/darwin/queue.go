package darwin

// Pure-Go event queue (no build tag). AppKit callbacks run on the main
// thread, which must never block on the application: push never blocks,
// and a forwarder goroutine moves events into the Events channel.

import (
	"sync"

	"browser/platform/internal/ptypes"
)

// Queue limits: beyond softQueueLimit pending events pointer motion and
// wheel events are dropped, beyond hardQueueLimit everything is (the
// application stopped reading Events).
const (
	softQueueLimit = 4096
	hardQueueLimit = 16384
)

type eventQueue struct {
	mu      sync.Mutex
	items   []ptypes.Event
	ended   bool
	dropped int
	notify  chan struct{} // capacity 1
	done    chan struct{} // closed by close()
	out     chan ptypes.Event
	exited  chan struct{} // closed when run returns
}

func newEventQueue(buf int) *eventQueue {
	q := newIdleQueue(buf)
	go q.run()
	return q
}

// newIdleQueue returns a queue whose forwarder is not started yet
// (tests start it with go q.run()).
func newIdleQueue(buf int) *eventQueue {
	return &eventQueue{
		notify: make(chan struct{}, 1),
		done:   make(chan struct{}),
		out:    make(chan ptypes.Event, buf),
		exited: make(chan struct{}),
	}
}

// push appends e (never blocks), coalescing consecutive pointer moves
// with equal buttons/modifiers, wheel events at the same position, and
// consecutive resizes.
func (q *eventQueue) push(e ptypes.Event) {
	q.mu.Lock()
	if q.ended {
		q.mu.Unlock()
		return
	}
	if n := len(q.items); n > 0 {
		switch ev := e.(type) {
		case ptypes.MouseEvent:
			if last, ok := q.items[n-1].(ptypes.MouseEvent); ok && ev.Kind == ptypes.MouseMove &&
				last.Kind == ptypes.MouseMove && last.Buttons == ev.Buttons && last.Mods == ev.Mods {
				q.items[n-1] = ev
				q.mu.Unlock()
				return
			}
		case ptypes.WheelEvent:
			if last, ok := q.items[n-1].(ptypes.WheelEvent); ok && last.DeltaMode == ev.DeltaMode &&
				last.Mods == ev.Mods && last.X == ev.X && last.Y == ev.Y {
				last.DX += ev.DX
				last.DY += ev.DY
				q.items[n-1] = last
				q.mu.Unlock()
				return
			}
		case ptypes.DragEvent:
			if last, ok := q.items[n-1].(ptypes.DragEvent); ok && ev.Kind == ptypes.DragOver && last.Kind == ptypes.DragOver {
				q.items[n-1] = ev
				q.mu.Unlock()
				return
			}
		case ptypes.ResizeEvent:
			if _, ok := q.items[n-1].(ptypes.ResizeEvent); ok {
				q.items[n-1] = ev
				q.mu.Unlock()
				return
			}
		}
	}
	n := len(q.items)
	drop := n >= hardQueueLimit
	if !drop && n >= softQueueLimit {
		switch ev := e.(type) {
		case ptypes.WheelEvent:
			drop = true
		case ptypes.MouseEvent:
			drop = ev.Kind == ptypes.MouseMove
		case ptypes.DragEvent:
			drop = ev.Kind == ptypes.DragOver
		}
	}
	if drop {
		q.dropped++
		q.mu.Unlock()
		return
	}
	q.items = append(q.items, e)
	q.mu.Unlock()
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

// run forwards queued events to out until close.
func (q *eventQueue) run() {
	defer close(q.exited)
	var batch []ptypes.Event
	for {
		select {
		case <-q.notify:
		case <-q.done:
			return
		}
		q.mu.Lock()
		batch, q.items = q.items, batch[:0]
		q.mu.Unlock()
		for i, e := range batch {
			select {
			case q.out <- e:
			case <-q.done:
				return
			}
			batch[i] = nil
		}
	}
}

// close stops forwarding, discards pending events and closes the
// Events channel. Safe to call more than once.
func (q *eventQueue) close() {
	q.mu.Lock()
	if q.ended {
		q.mu.Unlock()
		return
	}
	q.ended = true
	q.items = nil
	q.mu.Unlock()
	close(q.done)
	<-q.exited
	close(q.out)
}
