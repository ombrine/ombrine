package webapi

import (
	"time"

	"browser/dom"
	"browser/js"
)

// Interrupting long host work.
//
// A binding such as getComputedStyle, Range.cloneContents or a canvas fill
// can run for seconds of Go code on a hostile document, and the JS engine
// only notices Interrupt (Stop, the script time limit, close) while
// bytecode runs. Documents therefore carry dom.Document.InterruptHook,
// which style, layout, dom and canvas loops poll every few thousand steps.
// The hook asks the runtime whether it was interrupted; when it was, the
// host work stops early, and wrapFn turns the binding's (partial) result
// into the uncatchable termination.

type hostPollState struct {
	calls  int       // wrapFn nesting depth: host work runs inside script
	intr   error     // the termination seen by a poll (sticky until calls == 0)
	last   time.Time // last real poll of the runtime
	noop   *js.Object
	hooked *dom.Document // w.doc when an existing InterruptHook was chained
}

// hostPollGap throttles real polls of the runtime: a poll is a re-entrant
// call into the engine (well under a microsecond), so this bounds the
// overhead while keeping the reaction to an interrupt far below 100 ms.
const hostPollGap = time.Millisecond

// setInterruptHook makes host work for d poll w's runtime. A document keeps
// the hook of the first window that wrapped it unless it is w's own.
func (w *Window) setInterruptHook(d *dom.Document) {
	if d == nil {
		return
	}
	if d.InterruptHook == nil {
		d.InterruptHook = w.hostInterrupted
		return
	}
	if d.Window == dom.EventTarget(w) && w.hostPoll.hooked != d {
		w.hostPoll.hooked = d
		prev := d.InterruptHook
		d.InterruptHook = func() bool {
			return prev() || w.hostInterrupted()
		}
	}
}

// hostInterrupted reports whether the script running the current binding
// (or exotic property hook: element.style.color, ...) was interrupted.
// Outside script (rendering driven by the engine) it is always false.
func (w *Window) hostInterrupted() bool {
	p := &w.hostPoll
	if p.intr != nil {
		return true
	}
	if (p.calls == 0 && w.depth == 0) || w.rt == nil {
		return false
	}
	now := time.Now()
	if now.Sub(p.last) < hostPollGap {
		return false
	}
	p.last = now
	return w.pollInterrupt()
}

// pollInterrupt asks the runtime, without throttling, whether the script
// running the current host work was interrupted (Interrupt: Stop,
// StopScript, page close; or the time limit). Inside a binding the
// termination is recorded for wrapFn. Owning goroutine only, from host
// work called by the runtime (a microtask checkpoint runs jobs at depth
// 0, so the caller decides).
func (w *Window) pollInterrupt() bool {
	p := &w.hostPoll
	if p.intr != nil {
		return true
	}
	if w.rt == nil {
		return false
	}
	// TODO(js): use a direct accessor (js/TODO.md, "Interrupted()") once
	// it exists. Until then a call into a no-op native function makes the
	// engine check its interrupt flag (and a pending memory check).
	if p.noop == nil {
		p.noop = w.rt.NewFunction("", 0, func(*js.Runtime, js.Value, []js.Value) (js.Value, error) {
			return js.Undefined, nil
		})
	}
	if _, err := w.rt.Call(p.noop.Value(), js.Undefined); err != nil && js.IsInterrupted(err) {
		if p.calls > 0 {
			p.intr = err // wrapFn returns it and clears it
		}
		return true
	}
	return false
}

// blockingPoll is how often script blocked in a synchronous network
// operation checks for an interrupt.
const blockingPoll = 5 * time.Millisecond

// awaitInterruptible waits for the result of a blocking operation running
// on another goroutine (sync XHR, module script fetches) while w's event
// loop is blocked inside script. The runtime cannot see an interrupt
// meanwhile (no bytecode runs), so it is polled: on an interrupt cancel
// is called (the operation must then finish soon: it honours its
// context) and ok is false. The channel must be buffered so that a
// result arriving later is dropped without blocking its sender.
func awaitInterruptible[T any](w *Window, ch <-chan T, cancel func()) (r T, ok bool) {
	t := time.NewTicker(blockingPoll)
	defer t.Stop()
	for {
		select {
		case r = <-ch:
			return r, true
		case <-t.C:
			if w.pollInterrupt() {
				cancel()
				return r, false
			}
		}
	}
}

// hostPollExit is deferred by wrapFn.
func (w *Window) hostPollExit() {
	p := &w.hostPoll
	p.calls--
	if p.calls <= 0 {
		p.calls = 0
		p.intr = nil
	}
}

// hostHook runs the work of an exotic property hook (HostHooks.GetOwn)
// like wrapFn runs a binding: interruptible, and terminating the script
// when the work was stopped by an interrupt.
func (w *Window) hostHook(f func() js.Value) (js.Value, bool, error) {
	w.hostPoll.calls++
	defer w.hostPollExit()
	v := f()
	if e := w.hostPoll.intr; e != nil {
		return js.Undefined, false, e
	}
	return v, true, nil
}

// AwaitBlocking waits up to d for done while the event loop is blocked on
// the engine's behalf (its parser waiting for a parser-blocking script or
// a script-blocking style sheet). Inside script (document.write wrote
// the element) the wait polls for an interrupt (Stop, page close, the
// script time limit), as a synchronous XHR does, and gives up on one.
// It reports whether done closed. Owning goroutine only.
func (w *Window) AwaitBlocking(done <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	if w.hostPoll.calls == 0 && w.depth == 0 {
		select {
		case <-done:
			return true
		case <-t.C:
			return false
		}
	}
	if w.hostPoll.intr != nil {
		return false
	}
	tick := time.NewTicker(blockingPoll)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return true
		case <-t.C:
			return false
		case <-tick.C:
			if w.pollInterrupt() {
				return false
			}
		}
	}
}
