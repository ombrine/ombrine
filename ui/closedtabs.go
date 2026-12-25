package ui

import (
	"image"
	"time"

	"browser/engine"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// Recently closed tabs: closing a tab remembers its URL, title, favicon,
// back/forward list and position (at most maxClosedTabs per window,
// newest first). The list is part of the saved session, with the
// recently closed windows (sessionrestore.go), so both survive a
// restart. Ctrl+Shift+T reopens the most recently closed tab at its old
// position, or the most recently closed window if that was closed
// later; the lists are shown by a right click on the new-tab button and
// by "Recently closed" in the ☰ menu.

const maxClosedTabs = profile.MaxClosedTabs

type closedTab struct {
	url     string
	title   string
	icon    image.Image
	index   int
	sess    []engine.SessionEntry // back/forward entries (tabsession.go)
	sessIdx int
	at      time.Time // when it was closed
	ctr     string    // container (containers.go)
}

// rememberClosed records tab t (about to be closed from position i).
func (b *Browser) rememberClosed(t *tab, i int) {
	if t == nil || b.isTabPrivate(t) || isNewTabURL(t.url) {
		return
	}
	c := closedTab{url: t.url, title: t.title, icon: t.icon, index: i, sess: t.x.sess, sessIdx: t.x.sessIdx, at: time.Now(), ctr: t.ctr.id}
	if d := t.x.disc; d != nil {
		c.url, c.title = d.url, d.title // a discarded tab's placeholder page
	}
	b.fx.closed = append([]closedTab{c}, b.fx.closed...)
	if len(b.fx.closed) > maxClosedTabs {
		b.fx.closed = b.fx.closed[:maxClosedTabs]
	}
}

// reopenClosedTab reopens the most recently closed tab, or window if
// that was closed later (Ctrl+Shift+T).
func (b *Browser) reopenClosedTab() {
	if w := b.lastClosedWindow(); !w.IsZero() && (len(b.fx.closed) == 0 || w.After(b.fx.closed[0].at)) {
		b.reopenClosedWindow(0) // sessionrestore.go
		return
	}
	if len(b.fx.closed) == 0 {
		return
	}
	b.reopenClosed(0)
}

// canReopenClosed reports whether Ctrl+Shift+T has something to reopen.
func (b *Browser) canReopenClosed() bool {
	return len(b.fx.closed) > 0 || !b.lastClosedWindow().IsZero()
}

// reopenClosed reopens entry i of the recently closed list.
func (b *Browser) reopenClosed(i int) {
	if i < 0 || i >= len(b.fx.closed) {
		return
	}
	c := b.fx.closed[i]
	b.fx.closed = append(b.fx.closed[:i], b.fx.closed[i+1:]...)
	t := b.newTabIn("", c.ctr) // containers.go
	if t == nil {
		return
	}
	t.title, t.icon = c.title, c.icon
	b.moveTabTo(t, c.index)
	if b.addrFocus {
		b.blurAddress()
	}
	b.setAddrOptimistic(t, c.url)
	p := b.userAction(t)
	if !b.restoreSavedHistory(t, c.sess, c.sessIdx, c.url) { // with its back/forward list (tabsession.go)
		p.Navigate(c.url)
	}
}

// moveTabTo moves t to position i (tabs_state.go keeps pinned tabs and
// groups in order).
func (b *Browser) moveTabTo(t *tab, i int) {
	from := b.tabIndex(t)
	if from < 0 || i < 0 || i >= len(b.tabs) || i == from {
		return
	}
	b.moveTab(from, i)
}

// closedTabEntries lists the recently closed windows and tabs as menu
// rows.
func (b *Browser) closedTabEntries() []menuEntry {
	var rows []menuEntry
	for i, w := range b.closedWindows() {
		i := i
		n := len(w.Tabs)
		label := i18n.T("closedtabs.n_tabs", "{n, plural, one {# tab} other {# tabs}}", "n", n)
		if a := w.Active; a >= 0 && a < n {
			label = i18n.T("closedtabs.window", "Window: {title} ({n, plural, one {# tab} other {# tabs}})",
				"title", clipRunes(titleOr(w.Tabs[a].Title, w.Tabs[a].URL), 120), "n", n)
		}
		rows = append(rows, menuEntry{label: label, glyph: glyphPage, act: func() { b.reopenClosedWindow(i) }})
	}
	for i, c := range b.fx.closed {
		i := i
		label := titleOr(clipRunes(c.title, 200), clipRunes(c.url, 300))
		e := menuEntry{label: label, icon: c.icon, glyph: glyphPage, act: func() { b.reopenClosed(i) }}
		if cs := b.containers(); cs != nil && c.ctr != "" {
			if ct, ok := cs.Get(c.ctr); ok {
				e.swatch = containerColor(ct.Color) // containers.go
			}
		}
		rows = append(rows, e)
	}
	return rows
}

// newTabButtonMouse opens newTabMenu on a right click on the new-tab
// button. True if consumed.
func (b *Browser) newTabButtonMouse(e platform.MouseEvent) bool {
	if e.Kind != platform.MouseDown || e.Button != platform.ButtonRight || !b.chromeShown() {
		return false
	}
	pt := b.devPt(e.X, e.Y)
	if b.buttonAt(pt.X, pt.Y) != "newtab" {
		return false
	}
	b.newTabMenu()
	return true
}

// newTabMenu is the right-click menu of the new-tab button.
func (b *Browser) newTabMenu() {
	rows := []menuEntry{
		{label: i18n.T("closedtabs.new_tab", "New tab"), hint: accelLabel(false, "T"), act: func() { b.openNewTab() }},
		{label: i18n.T("closedtabs.reopen", "Reopen closed tab"), hint: accelLabel(true, "T"), disabled: !b.canReopenClosed(), act: b.reopenClosedTab},
	}
	rows = append(rows, b.newTabContainerEntry()...) // containers.go
	if c := b.closedTabEntries(); len(c) > 0 {
		rows = append(rows, menuEntry{sep: true}, menuEntry{label: i18n.T("closedtabs.recently_closed", "Recently closed"), disabled: true})
		rows = append(rows, c...)
	}
	_, plus := b.tabRects()
	b.openMenu(rows, plus, false, false)
}

// recentlyClosedMenu shows the recently closed windows and tabs ("Recently
// closed" in the ☰ menu).
func (b *Browser) recentlyClosedMenu() {
	c := b.closedTabEntries()
	if len(c) == 0 {
		b.openMenu([]menuEntry{{label: i18n.T("closedtabs.none", "No recently closed tabs"), disabled: true}}, b.menuButtonRect(), false, true)
		return
	}
	rows := []menuEntry{{label: i18n.T("closedtabs.reopen", "Reopen closed tab"), hint: accelLabel(true, "T"), disabled: !b.canReopenClosed(), act: b.reopenClosedTab}, {sep: true}}
	b.openMenu(append(rows, c...), b.menuButtonRect(), false, true)
}

func init() {
	menuRecentlyClosed = (*Browser).recentlyClosedMenu // menu.go
}
