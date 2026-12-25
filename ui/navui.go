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
// if a post was dropped (syncURL). Text the UI shows ahead of the engine
// (setAddrOptimistic) is likewise replaced by the engine's URL once the
// engine reports one after it, even if that post was dropped and the URL
// did not change.

// Page-controlled strings shown in the chrome (URLs up to netload's 2 MiB,
// titles, status text) are cut to these many runes before they are stored
// for display, so shaping them on every repaint cannot freeze the UI
// goroutine (and with it every tab).
const (
	maxAddrDisplay   = 4096
	maxTitleDisplay  = 1024
	maxStatusDisplay = 2048
)

// clipRunes returns s cut to at most n runes ("…" appended if cut).
func clipRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := 0
	for k := range s {
		if i == n {
			return s[:k] + "…"
		}
		i++
	}
	return s
}

// addrText is the address-bar text for URL s.
func addrText(s string) []rune {
	return []rune(clipRunes(displayURL(s), maxAddrDisplay))
}

// addrInput is the text to navigate to when the user presses Enter in
// t's address bar: an unedited, clipped URL stands for the full URL.
func addrInput(t *tab, typed string) string {
	if full := displayURL(t.url); typed != full && typed == clipRunes(full, maxAddrDisplay) {
		return full
	}
	return typed
}

// applyURL applies an OnURL update of t (UI goroutine).
func (b *Browser) applyURL(t *tab, s string) {
	prev := t.url
	t.url = s
	b.dlTabNavigated(t, s) // downloads.go: drop prompts after cross-origin navigation
	if t.print != nil {
		// re-render the preview: it closes if the page navigated to
		// another document (engine.ErrPrintDocumentChanged; print.go)
		b.schedulePrintRender(t, printDebounce)
	}
	b.siteZoomOnURL(t, s) // settings.go
	if b.cur() == t && !b.addrFocus {
		b.addr = addrText(s)
		if prev == welcomeURL && s == newTabURL && b.phoneStartFocus() {
			// "Start browsing" on about:welcome goes to about:newtab:
			// focus the address bar so the user can type right away
			b.focusAddress()
		}
	}
	b.dirtyCh = true
}

// syncURL repairs a dropped OnURL or OnHistory post for every tab (UI
// ticker).
func (b *Browser) syncURL() {
	for _, t := range b.tabs {
		t.mu.Lock()
		s, seq := t.engURL, t.engSeq
		bk, fw := t.engBack, t.engFwd
		t.mu.Unlock()
		if bk != t.back || fw != t.fwd {
			t.back, t.fwd = bk, fw
			b.dirtyCh = true
		}
		if s == "" {
			continue
		}
		if s != t.url || b.cur() == t && !b.addrFocus && seq != t.optSeq && string(b.addr) != string(addrText(s)) {
			b.applyURL(t, s)
		}
	}
}

// setAddrOptimistic shows s in t's address bar (if t is the current tab)
// ahead of the engine: typed input on Enter, an internal page, a tab
// opened by a page. It stays only until the engine reports a URL to show
// (syncURL).
func (b *Browser) setAddrOptimistic(t *tab, s string) {
	t.mu.Lock()
	t.optSeq = t.engSeq
	t.mu.Unlock()
	if b.cur() == t {
		b.addr = []rune(clipRunes(s, maxAddrDisplay))
	}
}

// userAction returns t's page for a navigation the user starts (address
// bar, Back/Forward/Reload/Stop): a JavaScript dialog of the tab is
// dismissed first (its script is terminated), since it blocks the page's
// event loop.
func (b *Browser) userAction(t *tab) *engine.Page {
	b.answerDialog(t, engine.DialogResult{Abort: true})
	b.closePrint(t) // a navigation the user starts closes the print preview (print.go)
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
		r.Popup.Discard() // window.open's proxy reads closed (popup.go)
		return
	}
	b.jsInherit(t) // jstier.go: the opener's temporary JavaScript tiers
	if b.cur() == t {
		b.addrFocus = false
	}
	if r.Popup == nil {
		// Strip userinfo before showing a link-opened URL optimistically;
		// window.open popups wait for the engine's committed URL so an
		// opener cannot flash an unverified origin while loading.
		b.setAddrOptimistic(t, displayURL(stripURLUserinfo(r.URL)))
	}
	t.page.NavigateNewTab(r) // NavigateFrom, plus window.open's opener link (popup.go)
}

func stripURLUserinfo(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = nil
	return u.String()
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
