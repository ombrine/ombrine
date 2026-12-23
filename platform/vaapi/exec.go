package vaapi

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// Errors.
var (
	// ErrUnavailable: no libva, no render node, or the device has no such
	// profile/entrypoint. The codec is simply not offered.
	ErrUnavailable = errors.New("vaapi: unavailable")
	// ErrTimeout: a driver call did not return in time; the device is
	// now dead and every later call fails with ErrDeviceLost.
	ErrTimeout = errors.New("vaapi: driver call timed out")
	// ErrDeviceLost: an earlier call timed out or the device was closed.
	ErrDeviceLost = errors.New("vaapi: device lost")
)

// Default timeouts. A decode or encode of one frame takes milliseconds;
// a call that takes seconds means a hung GPU or driver.
const (
	defaultCallTimeout = 2 * time.Second
	initTimeout        = 5 * time.Second
)

// executor runs functions on one goroutine locked to its OS thread
// (libva displays are used from a single thread, as most VA clients do).
// A call that does not finish within its timeout marks the executor
// dead: the stuck function keeps the goroutine, and every later call
// returns ErrDeviceLost at once. The queue is bounded, so callers never
// pile up without limit behind a hung driver either.
type executor struct {
	work chan func()
	dead atomic.Bool
	once sync.Once
	quit chan struct{}
}

func newExecutor() *executor {
	e := &executor{work: make(chan func(), 8), quit: make(chan struct{})}
	go e.loop()
	return e
}

func (e *executor) loop() {
	runtime.LockOSThread()
	// The thread stays locked for the executor's life; if the goroutine
	// exits, the runtime discards the thread, so driver thread-local
	// state never leaks into another goroutine.
	for {
		select {
		case fn := <-e.work:
			fn()
		case <-e.quit:
			return
		}
	}
}

// call runs fn on the executor and waits at most timeout.
func (e *executor) call(timeout time.Duration, fn func()) error {
	if e.dead.Load() {
		return ErrDeviceLost
	}
	done := make(chan struct{})
	job := func() {
		defer close(done)
		defer func() {
			// A panic inside fn (a bug in our glue, never expected from
			// the driver) must not kill the executor goroutine.
			if r := recover(); r != nil {
				e.dead.Store(true)
			}
		}()
		if e.dead.Load() {
			return // the caller already gave up; state may be gone
		}
		fn()
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case e.work <- job:
	case <-t.C:
		e.dead.Store(true)
		return ErrTimeout
	case <-e.quit:
		return ErrDeviceLost
	}
	select {
	case <-done:
		if e.dead.Load() {
			return ErrDeviceLost
		}
		return nil
	case <-t.C:
		e.dead.Store(true)
		return ErrTimeout
	}
}

// stop ends the executor after the queued work (no wait for a stuck
// call).
func (e *executor) stop() {
	e.once.Do(func() {
		e.dead.Store(true)
		close(e.quit)
	})
}
