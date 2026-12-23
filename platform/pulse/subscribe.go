package pulse

import (
	"errors"
	"sync"
	"time"

	"browser/platform/internal/ptypes"
)

// Device-change notifications: one shared background connection
// subscribed to sink, source and server events, started by the first
// Watch and closed when the last watcher cancels. Bursts are coalesced;
// after a server restart the watcher reconnects with backoff and notifies
// (once when the server goes away, once when it is back).

const (
	cmdSubscribe = 35

	subMaskSink   = 0x0001
	subMaskSource = 0x0002
	subMaskServer = 0x0080

	subFacilityMask = 0x0F
	subFacilitySink = 0x00
	subFacilitySrc  = 0x01
	subFacilitySrv  = 0x07
	subTypeMask     = 0x30
	subTypeNew      = 0x00
	subTypeChange   = 0x10
	subTypeRemove   = 0x20
)

// Watch timing (variables for tests).
var (
	watchCoalesce   = 100 * time.Millisecond
	watchBackoffMin = 250 * time.Millisecond
	watchBackoffMax = 10 * time.Second
)

var watch struct {
	mu   sync.Mutex
	next int
	fns  map[int]func()
	run  *watchRun
}

type watchRun struct {
	stop chan struct{}
	done chan struct{}
	kick chan struct{}
}

// Watch calls fn (on a background goroutine) after sources or sinks were
// added or removed, the default source or sink changed, or the server
// went away or came back. The first watcher connects synchronously: an
// unreachable server fails with an error wrapping ptypes.ErrNoCapture.
func Watch(fn func()) (cancel func(), err error) {
	if fn == nil {
		return nil, errors.New("pulse: Watch needs a callback")
	}
	watch.mu.Lock()
	defer watch.mu.Unlock()
	if watch.run == nil {
		w := &watchRun{stop: make(chan struct{}), done: make(chan struct{}), kick: make(chan struct{}, 1)}
		c, err := w.connect()
		if err != nil {
			return nil, captureError(err, ptypes.ErrNoCapture)
		}
		watch.run = w
		go w.loop(c)
	}
	if watch.fns == nil {
		watch.fns = map[int]func(){}
	}
	id := watch.next
	watch.next++
	watch.fns[id] = fn
	var once sync.Once
	return func() {
		once.Do(func() {
			watch.mu.Lock()
			defer watch.mu.Unlock()
			delete(watch.fns, id)
			if len(watch.fns) == 0 && watch.run != nil {
				close(watch.run.stop)
				watch.run = nil
			}
		})
	}, nil
}

// connect dials and subscribes.
func (w *watchRun) connect() (*conn, error) {
	c, err := dial("")
	if err != nil {
		return nil, err
	}
	c.setEvent(w.event)
	if _, err := c.call(cmdSubscribe, func(t *tsWriter) {
		t.u32(subMaskSink | subMaskSource | subMaskServer)
	}); err != nil {
		c.close(err)
		return nil, err
	}
	return c, nil
}

// subscribeRelevant reports whether a subscription event changes the
// device list: sinks and sources appearing or disappearing, and server
// changes (the default sink/source). Volume and port changes of
// existing devices (CHANGE) are ignored.
func subscribeRelevant(ev uint32) bool {
	switch ev & subFacilityMask {
	case subFacilitySink, subFacilitySrc:
		t := ev & subTypeMask
		return t == subTypeNew || t == subTypeRemove
	case subFacilitySrv:
		return true
	}
	return false
}

// event runs on the read loop goroutine: never block.
func (w *watchRun) event(cmd uint32, r *tsReader) {
	if cmd != cmdSubscribeEvent {
		return
	}
	ev := r.u32()
	r.u32() // index
	if r.err != nil || !subscribeRelevant(ev) {
		return
	}
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// notify calls the watchers if this run is still the current one.
func (w *watchRun) notify() {
	watch.mu.Lock()
	if watch.run != w {
		watch.mu.Unlock()
		return
	}
	fns := make([]func(), 0, len(watch.fns))
	for _, f := range watch.fns {
		fns = append(fns, f)
	}
	watch.mu.Unlock()
	for _, f := range fns {
		f()
	}
}

// loop runs until the last watcher cancels.
func (w *watchRun) loop(c *conn) {
	defer close(w.done)
	defer func() {
		if c != nil {
			c.close(errClosed)
		}
	}()
	defer func() { recover() }() // defence in depth: a watcher callback panicked
	backoff := watchBackoffMin
	for {
		if c == nil {
			t := time.NewTimer(backoff)
			select {
			case <-w.stop:
				t.Stop()
				return
			case <-t.C:
			}
			nc, err := w.connect()
			if err != nil {
				backoff = min(backoff*2, watchBackoffMax)
				continue
			}
			c, backoff = nc, watchBackoffMin
			w.notify()
			continue
		}
		select {
		case <-w.stop:
			return
		case <-c.done:
			c = nil
			w.notify()
		case <-w.kick:
			t := time.NewTimer(watchCoalesce)
		coalesce:
			for {
				select {
				case <-w.stop:
					t.Stop()
					return
				case <-w.kick:
				case <-t.C:
					break coalesce
				}
			}
			w.notify()
		}
	}
}
