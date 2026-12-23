package ui

// The new tab page: tabs the user opens (Ctrl+T, the + button, the menu,
// a new window, a blank startup) load the engine's about:newtab
// (engine/newtabpage.go: themed, search box, most-visited tiles; the
// private explainer in private windows) while the address bar stays
// empty and keeps the keyboard focus, as in Chromium. Tabs opened to show
// something else (links, restored or reopened tabs, internal pages) do
// not load it first, so it never sits in their back list.

const newTabURL = "about:newtab"

// isNewTabURL reports whether a tab showing u is a blank new tab: no URL
// yet, about:blank or the new tab page (empty address bar, not saved in
// the session).
func isNewTabURL(u string) bool { return u == "" || u == "about:blank" || u == newTabURL }

// loadNewTabPage shows the new tab page in t (a tab just opened).
func (b *Browser) loadNewTabPage(t *tab) {
	if t != nil {
		t.page.Navigate(newTabURL)
	}
}

// openNewTab opens a new tab with the new tab page and focuses the
// address bar.
func (b *Browser) openNewTab() *tab {
	t := b.newTab("")
	b.loadNewTabPage(t)
	b.focusAddress()
	return t
}
