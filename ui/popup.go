package ui

import "browser/engine"

// Tabs opened by window.open (engine/popup.go): the opener holds a
// WindowProxy for the tab and the tab's window.opener points back. The
// UI's part is small: start the tab with engine.Page.NavigateNewTab (it
// takes over the window.open context), close the tab when its script or
// its opener closes it, and show it when its opener focuses it with user
// activation.

// popupConfigure wires a tab's script close and focus requests.
func (b *Browser) popupConfigure(t *tab, cfg *engine.Config) {
	cfg.OnScriptClose = func() {
		t.post(func(b *Browser) {
			// never the window's last tab: closing it would close the
			// window (or quit), which a page must not do
			if i := b.tabIndex(t); i >= 0 && len(b.tabs) > 1 {
				b.closeTab(i)
				b.dirtyCh, b.dirtyPg = true, true
			}
		})
	}
	cfg.OnScriptFocus = func() {
		t.post(func(b *Browser) {
			if i := b.tabIndex(t); i >= 0 && b.cur() != t {
				b.switchTab(i)
				b.dirtyCh, b.dirtyPg = true, true
			}
		})
	}
}
