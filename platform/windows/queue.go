package windows

import (
	"sync"

	"browser/platform/internal/ptypes"
)

// Queue limits. Beyond softQueueLimit pending events, pointer motion and
// wheel events are dropped; beyond hardQueueLimit everything is (the
// application has stopped reading Events).
const (
	softQueueLimit = 4096
	hardQueueLimit = 16384
)

// evQueue decouples the window procedure (which must never block on the
// application) from the Events channel. push never blocks; run forwards
// events to the channel on its own goroutine.
type evQueue struct {
	mu      sync.Mutex
	items   []ptypes.Event
	ended   bool
	dropped int
	notify  chan struct{} // capacity 1
}

func newEvQueue() *evQueue { return &evQueue{notify: make(chan struct{}, 1)} }

// push appends e, coalescing it with the last pending event when both are
// pointer moves with the same buttons/modifiers or wheel events with the
// same position, mode and modifiers.
func (q *evQueue) push(e ptypes.Event) {
	q.mu.Lock()
	if q.ended {
		q.mu.Unlock()
		return
	}
	n := len(q.items)
	if n > 0 {
		switch ev := e.(type) {
		case ptypes.MouseEvent:
			if last, ok := q.items[n-1].(ptypes.MouseEvent); ok && ev.Kind == ptypes.MouseMove &&
				last.Kind == ptypes.MouseMove && last.Buttons == ev.Buttons && last.Mods == ev.Mods {
				q.items[n-1] = ev
				q.mu.Unlock()
				return
			}
		case ptypes.DragEvent:
			if last, ok := q.items[n-1].(ptypes.DragEvent); ok && ev.Kind == ptypes.DragOver && last.Kind == ptypes.DragOver {
				q.items[n-1] = ev
				q.mu.Unlock()
				return
			}
		case ptypes.ScreenEvent:
			// a window drag sends WM_MOVE per step: one pending re-read is enough
			if _, ok := q.items[n-1].(ptypes.ScreenEvent); ok {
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
		}
	}
	drop := n >= hardQueueLimit
	if !drop && n >= softQueueLimit {
		switch ev := e.(type) {
		case ptypes.WheelEvent:
			drop = true
		case ptypes.MouseEvent:
			drop = ev.Kind == ptypes.MouseMove
		}
	}
	if drop {
		q.dropped++
		q.mu.Unlock()
		return
	}
	q.items = append(q.items, e)
	q.mu.Unlock()
	q.wake()
}

func (q *evQueue) wake() {
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

// end marks the stream finished: run delivers what is pending, then
// closes the channel.
func (q *evQueue) end() {
	q.mu.Lock()
	q.ended = true
	q.mu.Unlock()
	q.wake()
}

// take removes and returns all pending events.
func (q *evQueue) take() (batch []ptypes.Event, ended bool) {
	q.mu.Lock()
	batch, q.items = q.items, nil
	ended = q.ended
	q.mu.Unlock()
	return batch, ended
}

// run forwards events to out until the queue ends (after delivering the
// rest) or closing is closed (dropping the rest); it then closes out.
func (q *evQueue) run(out chan<- ptypes.Event, closing <-chan struct{}) {
	defer close(out)
	for {
		batch, ended := q.take()
		for _, e := range batch {
			select {
			case out <- e:
			case <-closing:
				return
			}
		}
		if ended && len(batch) == 0 {
			return
		}
		if len(batch) == 0 {
			select {
			case <-q.notify:
			case <-closing:
				return
			}
		}
	}
}
