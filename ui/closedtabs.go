package ui

import (
	"image"

	"browser/engine"
	"browser/platform"
)

// Recently closed tabs: closing a tab remembers its URL, title, favicon
// and position (at most maxClosedTabs, newest first; memory only).
// Ctrl+Shift+T reopens the most recent one at its old position; the list
// is shown by a right click on the new-tab button.

const maxClosedTabs = 25

type closedTab struct {
	url     string
	title   string
	icon    image.Image
	index   int
	sess    []engine.SessionEntry // back/forward entries (tabsession.go)
	sessIdx int
}

// rememberClosed records tab t (about to be closed from position i).
func (b *Browser) rememberClosed(t *tab, i int) {
	if t == nil || isNewTabURL(t.url) {
		return
	}
	c := closedTab{url: t.url, title: t.title, icon: t.icon, index: i, sess: t.x.sess, sessIdx: t.x.sessIdx}
	b.fx.closed = append([]closedTab{c}, b.fx.closed...)
	if len(b.fx.closed) > maxClosedTabs {
		b.fx.closed = b.fx.closed[:maxClosedTabs]
	}
}

// reopenClosedTab reopens the most recently closed tab (Ctrl+Shift+T).
func (b *Browser) reopenClosedTab() {
	if len(b.fx.closed) == 0 {
		return
	}
	b.reopenClosed(0)
}

// reopenClosed reopens entry i of the recently closed list.
func (b *Browser) reopenClosed(i int) {
	if i < 0 || i >= len(b.fx.closed) {
		return
	}
	c := b.fx.closed[i]
	b.fx.closed = append(b.fx.closed[:i], b.fx.closed[i+1:]...)
	t := b.newTab("")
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

// closedTabEntries lists the recently closed tabs as menu rows.
func (b *Browser) closedTabEntries() []menuEntry {
	var rows []menuEntry
	for i, c := range b.fx.closed {
		i := i
		label := titleOr(clipRunes(c.title, 200), clipRunes(c.url, 300))
		rows = append(rows, menuEntry{label: label, icon: c.icon, glyph: glyphPage, act: func() { b.reopenClosed(i) }})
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
		{label: "New tab", hint: accelLabel(false, "T"), act: func() { b.openNewTab() }},
		{label: "Reopen closed tab", hint: accelLabel(true, "T"), disabled: len(b.fx.closed) == 0, act: b.reopenClosedTab},
	}
	if c := b.closedTabEntries(); len(c) > 0 {
		rows = append(rows, menuEntry{sep: true}, menuEntry{label: "Recently closed", disabled: true})
		rows = append(rows, c...)
	}
	_, plus := b.tabRects()
	b.openMenu(rows, plus, false, false)
}
