package ui

import (
	"sync"
	"time"

	"browser/internal/i18n"
)

// Closing a tab or the window asks the page first (engine
// Page.ConfirmClose): beforeunload runs and the page may show the
// "Leave site?" prompt (engine/beforeunload.go), drawn by the tab-modal
// dialog (dialog.go). A background tab that prompts is brought to the
// front. A page that does not answer within unloadAckTimeout (a busy or
// hung script) and has not shown the prompt is closed anyway, as in
// Chromium. Closing several tabs at once (other tabs, a group) and
// quitting every window (Ctrl+Q, Exit) do not ask yet.

const unloadAckTimeout = 1500 * time.Millisecond

// unloadMessage is the English text of the prompt (tests compare it).
const unloadMessage = "Changes that you made may not be saved." // i18n:ignore: shown through beforeunload.message

// tabUnload is a close of a tab waiting for its page's answer (not
// zero-sized: each request has its own identity).
type tabUnload struct{ asked time.Time }

// askUnload asks t's page whether it may be closed and then runs fn on
// t's window's UI goroutine, at most once. A second request while one is
// pending is ignored (fn is not run).
func (b *Browser) askUnload(t *tab, fn func(b *Browser, ok bool)) {
	if t == nil || t.unload != nil {
		return
	}
	if t.page == nil || !t.page.MayPromptOnClose() || t.dialog != nil && t.dialog.req.Kind != "beforeunload" {
		// (without user activation no prompt is possible: close at once)
		// a page blocked in alert/confirm/prompt cannot run beforeunload:
		// closing dismisses that dialog (dialog.go), as before
		fn(b, true)
		return
	}
	u := &tabUnload{asked: time.Now()}
	t.unload = u
	var once sync.Once
	finish := func(ok bool) {
		once.Do(func() {
			t.postUser(func(b *Browser) {
				if t.unload == u {
					t.unload = nil
				}
				fn(b, ok)
			})
		})
	}
	t.page.ConfirmClose(finish)
	time.AfterFunc(unloadAckTimeout, func() {
		t.postUser(func(b *Browser) {
			if t.unload == u && (t.dialog == nil || t.dialog.req.Kind != "beforeunload") {
				finish(true) // no answer and no prompt: close anyway
			}
		})
	})
}

// closeTabAsk closes tab i once its page allows it.
func (b *Browser) closeTabAsk(i int) {
	if i < 0 || i >= len(b.tabs) {
		return
	}
	t := b.tabs[i]
	b.askUnload(t, func(b *Browser, ok bool) {
		if j := b.tabIndex(t); ok && j >= 0 {
			b.closeTab(j)
		}
	})
}

// closeWindowAsk closes the window (the window manager's close button)
// once every tab's page allowed it, asking one tab at a time.
func (b *Browser) closeWindowAsk() {
	tabs := append([]*tab(nil), b.tabs...)
	var next func(b *Browser, k int)
	next = func(b *Browser, k int) {
		for k < len(tabs) && b.tabIndex(tabs[k]) < 0 {
			k++ // closed or moved to another window meanwhile
		}
		if k >= len(tabs) {
			b.quit = true
			return
		}
		b.askUnload(tabs[k], func(b *Browser, ok bool) {
			if ok {
				next(b, k+1)
			}
		})
	}
	next(b, 0)
}

// unloadDialog fills in the browser's own text of a beforeunload prompt
// (the page supplies none).
func unloadDialog(d *dialogState) {
	d.title, d.okText = i18n.T("beforeunload.leave_title", "Leave site?"), i18n.T("beforeunload.leave", "Leave")
	if d.req.Reload {
		d.title, d.okText = i18n.T("beforeunload.reload_title", "Reload site?"), i18n.T("beforeunload.reload", "Reload")
	}
	d.req.Message = i18n.T("beforeunload.message", "Changes that you made may not be saved.")
	d.req.OfferSuppress = false
}

// showUnloadTab brings a background tab whose page shows the
// beforeunload prompt to the front.
func (b *Browser) showUnloadTab(t *tab, d *dialogState) {
	if d.req.Kind != "beforeunload" || b.cur() == t {
		return
	}
	if i := b.tabIndex(t); i >= 0 {
		b.switchTab(i)
	}
}
