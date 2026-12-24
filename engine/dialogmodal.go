package engine

import "browser/dom"

// dialogCloser is implemented by script windows that run a modal
// dialog's close request (webapi.Window.DialogCloseRequest).
type dialogCloser interface {
	DialogCloseRequest(dlg *dom.Node, cancelable bool)
}

// dialogEscape is the default action of an Escape key press: a close
// request for the topmost modal dialog (HTML close watchers, as Chromium):
// its cancel event is cancelable only when the document had a user
// activation since the last cancelable cancel, so a page cannot keep the
// dialog open against repeated Escape presses.
func (ds *docState) dialogEscape() {
	m := ds.doc.TopModalDialog()
	if m == nil {
		return
	}
	w, ok := ds.win.(dialogCloser)
	if !ok {
		return
	}
	cancelable := !ds.lastActivation.IsZero() && !ds.lastActivation.Equal(ds.closeActivation)
	if cancelable {
		ds.closeActivation = ds.lastActivation
	}
	w.DialogCloseRequest(m, cancelable)
}
