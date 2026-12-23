package ui

import (
	"strconv"
	"strings"

	"browser/internal/geom"
	"browser/platform"
)

// The tab context menu (right click on a tab; a list menu, listmenu.go)
// and the tab keyboard shortcuts, as in Chromium.

// openTabMenu shows the context menu of t at x, y (chrome px).
func (b *Browser) openTabMenu(t *tab, x, y float64) {
	b.closeTabOverlays()
	b.tx.cardTab, b.tx.hoverTab = nil, nil
	b.openMenu(b.tabMenuEntries(t), geom.RectXYWH(x, y-2, 0, 0), false, false)
}

func (b *Browser) tabMenuEntries(t *tab) []menuEntry {
	idx := b.tabIndex(t)
	n := len(b.tabs)
	right := 0
	for i := idx + 1; i < n; i++ {
		if !b.tabs[i].x.pinned {
			right++
		}
	}
	others := 0
	for _, u := range b.tabs {
		if u != t && !u.x.pinned {
			others++
		}
	}
	es := []menuEntry{
		{label: "New tab to the right", disabled: n >= maxTabs, act: func() { b.newTabRightOf(t) }},
	}
	if gs := b.groups(); len(gs) > 0 && !(len(gs) == 1 && t.x.group == gs[0]) {
		es = append(es, menuEntry{label: "Add tab to group", sub: func() []menuEntry { return b.groupSubmenu(t) }})
	} else {
		es = append(es, menuEntry{label: "Add tab to new group", act: func() {
			if g := b.addToNewGroup(t); g != nil {
				b.openGroupEditor(g, -1)
			}
		}})
	}
	if t.x.group != nil {
		es = append(es, menuEntry{label: "Remove from group", act: func() { b.removeFromGroup(t) }})
	}
	if b.canOpenWindows() {
		es = append(es, menuEntry{label: "Move tab to new window", disabled: n < 2, act: func() { b.moveTabToNewWindow(t) }})
	}
	es = append(es,
		menuEntry{sep: true},
		menuEntry{label: "Reload", hint: accelLabel(false, "R"), act: func() { b.reloadTab(t) }},
		menuEntry{label: "Duplicate", disabled: n >= maxTabs, act: func() { b.duplicateTab(t) }},
	)
	if t.x.pinned {
		es = append(es, menuEntry{label: "Unpin", act: func() { b.setPinned(t, false) }})
	} else {
		es = append(es, menuEntry{label: "Pin", act: func() { b.setPinned(t, true) }})
	}
	if site := t.siteKey(); site != "" {
		if b.siteMuted(site) {
			es = append(es, menuEntry{label: "Unmute site", act: func() { b.setSiteMuted(site, false) }})
		} else {
			es = append(es, menuEntry{label: "Mute site", act: func() { b.setSiteMuted(site, true) }})
		}
	}
	es = append(es,
		menuEntry{sep: true},
		menuEntry{label: "Close", hint: accelLabel(false, "W"), act: func() {
			if i := b.tabIndex(t); i >= 0 {
				b.closeTab(i)
			}
		}},
		menuEntry{label: "Close other tabs", disabled: others == 0, act: func() {
			b.closeTabsWhere(func(u *tab) bool { return u != t && !u.x.pinned })
		}},
		menuEntry{label: "Close tabs to the right", disabled: right == 0, act: func() { b.closeTabsRightOf(t) }},
		menuEntry{sep: true},
		menuEntry{label: "Reopen closed tab", hint: accelLabel(true, "T"), disabled: len(b.fx.closed) == 0, act: b.reopenClosedTab}, // closedtabs.go
	)
	return es
}

// groupSubmenu lists "New group" and the window's other groups for t.
func (b *Browser) groupSubmenu(t *tab) []menuEntry {
	es := []menuEntry{{label: "New group", act: func() {
		if g := b.addToNewGroup(t); g != nil {
			b.openGroupEditor(g, -1)
		}
	}}, {sep: true}}
	for _, g := range b.groups() {
		if g == t.x.group {
			continue
		}
		label := g.title
		if label == "" {
			n := len(b.groupTabs(g))
			label = strconv.Itoa(n) + " tab"
			if n != 1 {
				label += "s"
			}
		}
		g := g
		es = append(es, menuEntry{label: label, hint: groupColors[max(0, min(g.color, len(groupColors)-1))].name,
			act: func() { b.addToGroup(t, g) }})
	}
	return es
}

// newTabRightOf opens a new tab right of t (in t's group).
func (b *Browser) newTabRightOf(t *tab) {
	nt := b.newTab("")
	if nt == nil {
		return
	}
	b.insertTabAfter(nt, t)
	b.loadNewTabPage(nt) // newtab.go
	b.focusAddress()
}

// duplicateTab opens t's URL in a new tab right of it (same zoom, pinned
// state and group).
func (b *Browser) duplicateTab(t *tab) {
	u := t.url
	if t.x.disc != nil {
		u = t.x.disc.url
	}
	nt := b.newTab("")
	if nt == nil {
		return
	}
	nt.zoom = t.zoom
	nt.page.SetZoom(nt.zoom)
	if t.x.pinned {
		b.setPinned(nt, true)
	} else {
		b.insertTabAfter(nt, t)
	}
	if u != "" && u != "about:blank" {
		b.navigateInput(nt, u)
	}
}

// reloadTab reloads t (a discarded tab reloads when it is shown).
func (b *Browser) reloadTab(t *tab) {
	if t.x.disc != nil || b.tabIndex(t) < 0 {
		return
	}
	if b.stopHung(t) {
		return
	}
	b.userAction(t).Reload()
}

// closeTabsRightOf closes the unpinned tabs right of t.
func (b *Browser) closeTabsRightOf(t *tab) {
	i := b.tabIndex(t)
	if i < 0 {
		return
	}
	right := map[*tab]bool{}
	for _, u := range b.tabs[i+1:] {
		if !u.x.pinned {
			right[u] = true
		}
	}
	b.closeTabsWhere(func(u *tab) bool { return right[u] })
}

// tabShortcut handles the tab-management shortcuts; true if consumed.
func (b *Browser) tabShortcut(e platform.KeyEvent) bool {
	ctrl, shift, alt := accelMods(e.Mods), e.Mods.Shift(), e.Mods.Alt()
	key := strings.ToLower(e.Key)
	switch {
	case ctrl && shift && !alt && key == "a":
		if b.tx.search != nil {
			b.closeTabOverlays()
		} else {
			b.openTabSearch()
		}
	case ctrl && !shift && !alt && key == "n":
		_, _ = b.openWindow(nil, nil)
	case ctrl && shift && !alt && key == "n":
		_, _ = b.openPrivateWindow() // windows.go
	case ctrl && !shift && !alt && len(e.Key) == 1 && e.Key[0] >= '1' && e.Key[0] <= '9':
		// Ctrl+1..8: tab n; Ctrl+9: last tab
		if len(b.tabs) == 0 {
			return true
		}
		i := int(e.Key[0] - '1')
		if e.Key == "9" || i >= len(b.tabs) {
			i = len(b.tabs) - 1
		}
		b.switchTab(i)
	case e.Mods.Ctrl() && shift && !alt && (e.Key == "PageUp" || e.Key == "PageDown"):
		// move the active tab left / right
		d := 1
		if e.Key == "PageUp" {
			d = -1
		}
		b.moveTab(b.active, b.active+d)
		b.tx.follow = true
	default:
		return false
	}
	return true
}
