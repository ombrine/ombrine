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
	calls int       // wrapFn nesting depth: host work runs inside script
	intr  error     // the termination seen by a poll (sticky until calls == 0)
	last  time.Time // last real poll of the runtime
	noop  *js.Object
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
	if d.InterruptHook == nil || d.Window == dom.EventTarget(w) {
		d.InterruptHook = w.hostInterrupted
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
