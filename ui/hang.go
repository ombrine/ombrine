package ui

import "time"

// Page-unresponsive notice: when the active tab's page has been running
// one task (a long script) for hangNotice, the status bubble offers to
// stop it; Escape or the stop button interrupt the script
// (engine.Page.StopScript). The page's event loop runs on its own
// goroutine, so the chrome stays responsive meanwhile.

const (
	hangNotice = 5 * time.Second
	hangText   = "This page is not responding. Press Esc or the stop button to stop the script."
)

// checkHung updates the notice of the active tab (UI ticker).
func (b *Browser) checkHung() {
	t := b.cur()
	if t == nil {
		return
	}
	hung := t.page.Busy() >= hangNotice
	if hung == t.hung {
		return
	}
	t.hung = hung
	switch {
	case hung:
		t.status = hangText
	case t.status == hangText:
		t.status = ""
	}
	b.dirtyPg, b.dirtyCh = true, true
}

// stopHung stops the script of an unresponsive tab; it reports whether
// the tab was unresponsive.
func (b *Browser) stopHung(t *tab) bool {
	if t == nil || !t.hung {
		return false
	}
	t.page.StopScript()
	return true
}
