package ui

import (
	"time"

	"browser/internal/i18n"
)

// Page-unresponsive notice: when the active tab's page has been running
// one task (a long script) for hangNotice, the status bubble offers to
// stop it; Escape or the stop button interrupt the script
// (engine.Page.StopScript). The page's event loop runs on its own
// goroutine, so the chrome stays responsive meanwhile.

const hangNotice = 5 * time.Second

// hangText is the status line of an unresponsive page.
func hangText() string {
	return i18n.T("hang.notice", "This page is not responding. Press Esc or the stop button to stop the script.")
}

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
	case hung && b.phoneLayout():
		// phone_hang.go: a bar with Wait and Stop instead (no Esc key, no
		// stop button there)
	case hung:
		t.status = hangText()
	case t.status == hangText():
		t.status = ""
	}
	if !hung && b.ph.hangWait == t {
		b.ph.hangWait = nil
	}
	b.dirtyPg, b.dirtyCh = true, true
	b.fxDirty() // the phone's bar is an overlay (browse.go)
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
