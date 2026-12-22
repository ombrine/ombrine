package ui

import (
	"net/url"

	"browser/engine"
)

// Address bar integrity and page-opened tabs.
//
// The address bar shows what the engine reports through Config.OnURL:
// the committed URL of the current document, or the URL of a pending
// browser-initiated navigation (engine/navui.go notifyURL). The UI shows
// typed input optimistically when the user presses Enter, but the engine
// re-sends the URL to show after every Navigate call, every commit and
// whenever a pending navigation is dropped, so a typed URL never stays
// over another document. OnURL updates are not allowed to get lost: the
// latest value is also kept in tab.engURL and the UI ticker re-applies it
// if a post was dropped (syncURL).

// applyURL applies an OnURL update of t (UI goroutine).
func (b *Browser) applyURL(t *tab, s string) {
	t.url = s
	if b.cur() == t && !b.addrFocus {
		b.addr = []rune(displayURL(s))
	}
	b.dirtyCh = true
}

// syncURL repairs a dropped OnURL post for every tab (UI ticker).
func (b *Browser) syncURL() {
	for _, t := range b.tabs {
		t.mu.Lock()
		s := t.engURL
		t.mu.Unlock()
		if s != "" && s != t.url {
			b.applyURL(t, s)
		}
	}
}

// userAction returns t's page for a navigation the user starts (address
// bar, Back/Forward/Reload/Stop): a JavaScript dialog of the tab is
// dismissed first (its script is terminated), since it blocks the page's
// event loop.
func (b *Browser) userAction(t *tab) *engine.Page {
	b.answerDialog(t, engine.DialogResult{Abort: true})
	return t.page
}

// openTabFromPage opens a tab requested by a page (engine
// Config.OnNewTab). Its first navigation keeps the opener as initiator
// (engine.Page.NavigateFrom), so it is not treated like typed input:
// SameSite=Strict cookies are not sent cross-site, and Sec-Fetch-Site and
// Referer describe the opener.
func (b *Browser) openTabFromPage(r engine.NewTabRequest) {
	t := b.newTabWith("", r.Sandbox)
	if t == nil {
		return
	}
	if b.cur() == t {
		b.addrFocus = false
		b.addr = []rune(displayURL(r.URL))
	}
	t.page.NavigateFrom(r.URL, r.Initiator)
}

// noticeHost is the host shown in the fullscreen notice and dialog
// titles ("" for URLs without a host: file:, data:, about:).
func noticeHost(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.Host
}
