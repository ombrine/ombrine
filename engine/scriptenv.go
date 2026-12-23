package engine

import (
	"image"
	"time"

	"browser/dom"
)

// scriptWindow is the subset of *webapi.Window the engine drives. It is an
// interface so the engine runs without scripting (nullWindow) and so tests
// can substitute implementations.
type scriptWindow interface {
	ExecuteScript(el *dom.Node, src, url string)
	ExecuteModule(el *dom.Node, src, url string)
	DispatchEvent(target *dom.Node, ev *dom.Event) bool
	NextTimerDeadline() (time.Time, bool)
	RunDueTimers(now time.Time)
	HasAnimationFrameCallbacks() bool
	RunAnimationFrameCallbacks(ts float64)
	PerformMicrotaskCheckpoint()
	CanvasBitmap(n *dom.Node) *image.RGBA
	FireLifecycle(name string)
	Close()
}

// interrupter is implemented by script windows that can abort running JS
// from another goroutine (used by Stop and Close).
type interrupter interface {
	Interrupt(reason any)
}

// windowFactory creates the script window for a document. It is set by
// the webapi glue; nil means "no scripting available".
var windowFactory func(h *host) scriptWindow

// nullWindow is used when scripting is disabled: events still propagate
// through the DOM (so activation behaviour such as link navigation and
// checkbox toggling works); the only listeners called are the engine's
// own Go callbacks (func(*dom.Event), e.g. the internal page channel,
// internalchannel.go), which no page can add.
type nullWindow struct{ doc *dom.Document }

func (nullWindow) ExecuteScript(*dom.Node, string, string) {}
func (nullWindow) ExecuteModule(*dom.Node, string, string) {}
func (w nullWindow) DispatchEvent(target *dom.Node, ev *dom.Event) bool {
	if target == nil {
		return true
	}
	return dom.Dispatch(target, ev, invokeGoListener)
}

// invokeGoListener calls engine-registered Go listeners.
func invokeGoListener(l *dom.Listener, ev *dom.Event) {
	if fn, ok := l.Callback.(func(*dom.Event)); ok {
		fn(ev)
	}
}
func (nullWindow) NextTimerDeadline() (time.Time, bool) { return time.Time{}, false }
func (nullWindow) RunDueTimers(time.Time)               {}
func (nullWindow) HasAnimationFrameCallbacks() bool     { return false }
func (nullWindow) RunAnimationFrameCallbacks(float64)   {}
func (nullWindow) PerformMicrotaskCheckpoint()          {}
func (nullWindow) CanvasBitmap(*dom.Node) *image.RGBA   { return nil }
func (nullWindow) FireLifecycle(string)                 {}
func (nullWindow) Close()                               {}
