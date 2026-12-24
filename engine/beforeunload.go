package engine

import (
	"time"
)

// The beforeunload prompt ("Leave site?"), as in Chromium.
//
// Before the current document is left (a navigation of the tab, reload,
// a cross-document history traversal, closing the tab or the window),
// beforeunload is fired in the document and then in its frames, top
// down. A document cancels it with preventDefault(), a non-empty
// returnValue or a handler that returns a value. The first canceling
// document makes the browser draw its own dialog (no page text: only
// "Leave site?" / "Reload site?", Leave and Cancel), and only if that
// document has sticky user activation (the user interacted with it since
// it loaded) and is not sandboxed without allow-modals; otherwise the
// request is ignored with a console message and the document is left.
// After "Leave" the remaining frames still get beforeunload but cannot
// prompt again. "Cancel" keeps the document (the navigation or close is
// dropped). A page whose dialogs the user suppressed, and pages without
// a dialog UI (headless), leave without asking. A UI navigation that
// dismisses the dialog (Abort) counts as Cancel for the navigation that
// asked; the user's own navigation then proceeds, since an aborted
// dialog suppresses the document's further dialogs.

// beforeUnloadNoGesture is the console message of an ignored prompt.
const beforeUnloadNoGesture = "Blocked attempt to show a 'beforeunload' confirmation panel for a frame that never had a user gesture since its load."

// fireBeforeUnloadCanceled fires beforeunload at ds and reports whether a
// listener asked to confirm leaving.
func (ds *docState) fireBeforeUnloadCanceled() bool {
	ds.unloading = true
	defer func() { ds.unloading = false }()
	canceled := false
	ds.p.safely("beforeunload", func() {
		if bw, ok := ds.win.(interface{ FireBeforeUnload() bool }); ok {
			canceled = !bw.FireBeforeUnload()
		} else {
			ds.win.FireLifecycle("beforeunload")
		}
		ds.checkpoint()
	})
	return canceled
}

// confirmUnload fires beforeunload in the current document and its frames
// and, if one of them asks, shows the prompt. It reports whether the
// document may be left. reload selects the "Reload site?" wording.
func (p *Page) confirmUnload(reload bool) bool {
	top := p.cur
	if top == nil || top.unloaded {
		return true
	}
	// a navigation started from a beforeunload handler (or during the
	// prompt) does not fire it again
	if p.sec.inUnloadPrompt {
		return true
	}
	for d, i := top, 0; d != nil && i < 64; d, i = d.parent, i+1 {
		if d.unloading {
			return true
		}
	}
	prompted := false
	queue := []*docState{top}
	for i := 0; i < len(queue) && i < 4*maxFramesPerPage; i++ {
		ds := queue[i]
		if !ds.unloaded {
			if ds.fireBeforeUnloadCanceled() && !prompted {
				if p.cur != top || top.unloaded {
					return true // the handlers navigated or closed the page
				}
				switch {
				case !ds.stickyActivation:
					p.console("warn", beforeUnloadNoGesture)
				case ds.sandbox.on && !ds.sandbox.modals:
					p.console("warn", "Blocked attempt to show a 'beforeunload' confirmation panel: the document is sandboxed and the 'allow-modals' keyword is not set.")
				default:
					prompted = true
					if !p.beforeUnloadDialog(ds, reload) {
						return false
					}
				}
			}
		}
		if p.cur != top {
			return true
		}
		queue = append(queue, ds.childFrames()...)
	}
	return true
}

// beforeUnloadDialog asks the user whether to leave (true) or stay.
func (p *Page) beforeUnloadDialog(ds *docState, reload bool) bool {
	top := ds.top()
	if p.sec.dlgDoc == top && p.sec.dlgSuppressed {
		return true
	}
	req := DialogRequest{Kind: "beforeunload", Reload: reload, Origin: ds.org.Serialize(), Closed: p.quit}
	var r DialogResult
	answered := false
	start := time.Now()
	stops, intrs := p.sec.stops.Load(), p.sec.intrs.Load()
	p.sec.inUnloadPrompt = true
	p.sec.inDialog.Store(true)
	func() {
		defer func() {
			p.sec.inDialog.Store(false)
			p.sec.inUnloadPrompt = false
		}()
		if o := p.agentObserver(); o != nil { // agentapi.go: automation answers
			if ar, ok := o.AgentDialog(req); ok {
				r, answered = ar, true
				return
			}
		}
		if p.cfg.OnJSDialog != nil {
			p.exitFullscreen(true) // never a dialog over a fullscreen page
			r, answered = p.cfg.OnJSDialog(req), true
		}
	}()
	if !answered {
		return true // no dialog UI: leave
	}
	p.afterDialog(ds, start, stops, intrs, false)
	if r.Abort {
		// the user navigated, reloaded, stopped or closed the tab while
		// the prompt was up: this navigation is dropped, the user's own
		// action proceeds without another prompt
		p.sec.dlgDoc, p.sec.dlgSuppressed = top, true
		return false
	}
	return r.OK
}

// ConfirmClose asks the page whether it may be closed (the tab's close
// button, Ctrl+W, closing the window): beforeunload runs on the page's
// event loop and may show the prompt; done is called with the answer,
// at once (on the caller's goroutine) when no prompt is possible,
// from the page's goroutine. A page that is already closed, or whose loop
// does not take the task, answers true. The caller should not wait
// indefinitely for a page that never answers (a script that does not
// return): close it after a short timeout unless the prompt is showing.
func (p *Page) ConfirmClose(done func(ok bool)) {
	if !p.MayPromptOnClose() {
		done(true) // no user activation: no prompt possible
		return
	}
	if !p.post("navigation", func() { done(p.confirmUnload(false)) }) {
		done(true)
	}
}

// MayPromptOnClose reports whether closing the page may show the
// beforeunload prompt (a document of it has had user activation); when
// false the UI closes the tab at once (Chromium likewise skips pages
// without beforeunload handlers). Any goroutine.
func (p *Page) MayPromptOnClose() bool { return p.unloadHint.Load() }
