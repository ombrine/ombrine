package webapi

import (
	"browser/dom"
	"browser/html"
	"browser/js"
)

// The page's aggregate DOM budget (dom/budget.go) as seen from script.
//
// The engine gives every document of a page the page's dom.Budget. This
// file makes script-created documents (DOMParser, createHTMLDocument,
// XHR responseXML, parseHTMLUnsafe) share it, tells the budget about the
// nodes script holds (NoteHeld, so a recount finds detached trees kept
// in arrays), and turns an exhausted budget into the termination of the
// running script, as the JS heap limit does: the creating call returns,
// the runtime's interrupt flag ends the script at its next check, and
// the page stays usable for later tasks.

// errDOMBudgetReason is the interrupt reason of a script stopped by the
// DOM budget.
const errDOMBudgetReason = "out of memory: DOM size limit of the page exceeded"

// domBudget returns the budget of w's page (nil: none, workers).
func (w *Window) domBudget() *dom.Budget {
	if w.doc == nil {
		return nil
	}
	return w.doc.Budget()
}

// installDOMBudget hooks w into its document's budget (NewWindow).
func (w *Window) installDOMBudget() {
	b := w.domBudget()
	if b == nil {
		return
	}
	w.rmBudgetHook = b.AddExceedHook(w.domBudgetExceeded)
}

// domBudgetExceeded runs on the loop when a charge finds the budget
// exhausted: script of w on the stack is terminated. Outside script (the
// engine's own parser) nothing is interrupted: the parser stops by
// itself.
func (w *Window) domBudgetExceeded() {
	if w.closed || w.rt == nil || (w.depth == 0 && w.hostPoll.calls == 0) {
		return
	}
	w.rt.Interrupt(errDOMBudgetReason)
	if w.hostPoll.calls > 0 && w.hostPoll.intr == nil {
		// inside a binding: host work stops at its next poll and the
		// binding returns the termination, also when it throws (an
		// innerHTML parse over the budget returns QuotaExceededError)
		w.hostPoll.intr = &js.InterruptedError{Reason: errDOMBudgetReason}
	}
}

// noteWrapped is called for every node w wraps (wrapLocal): the budget
// must count the tree of a node script holds, and a document script got
// from elsewhere (createHTMLDocument, an XML parse) joins the page's
// budget.
func (w *Window) noteWrapped(n *dom.Node) {
	if n.Type == dom.DocumentNode {
		if d := n.AsDocument(); d != nil && d.Budget() == nil {
			d.SetBudget(w.domBudget())
		}
	}
	n.NoteHeld()
}

// scriptParseOptions returns parse options for a document parsed for
// script: charged to the page's budget and interruptible.
func (w *Window) scriptParseOptions(url string) html.ParseOptions {
	return html.ParseOptions{URL: url, Budget: w.domBudget(), Interrupt: w.hostInterrupted}
}

// SetBackground tells w's runtime whether its page is in a background
// tab (the process-wide JS memory ceiling terminates background script
// first; engine SetVisible).
func (w *Window) SetBackground(on bool) {
	if w.rt != nil {
		w.rt.SetBackground(on)
	}
}

// MemoryUsageEstimate returns the JS heap usage of w's runtime as of its
// last measurement plus the charges since (the engine's page weight for
// the memory governor). Owning goroutine only.
func (w *Window) MemoryUsageEstimate() int64 {
	if w.rt == nil || w.closed {
		return 0
	}
	n := w.rt.MemoryUsage()
	if w.wasm != nil && w.wasm.store != nil {
		n += w.wasm.store.MemoryUsed()
	}
	return n
}
