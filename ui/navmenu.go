package ui

import (
	"time"

	"browser/internal/i18n"
	"browser/platform"
)

// Back/forward history lists: right click on the back or forward button,
// or a long press, lists the tab's session history in that direction
// (nearest first) as in Chrome, plus "Show full history".

const longPressDelay = 500 * time.Millisecond

// navButtonMouse handles right clicks and long presses on back/forward.
// True if consumed.
func (b *Browser) navButtonMouse(e platform.MouseEvent) bool {
	if e.Kind != platform.MouseDown || !b.chromeShown() {
		return false
	}
	pt := b.devPt(e.X, e.Y)
	btn := b.buttonAt(pt.X, pt.Y)
	if btn != "back" && btn != "forward" {
		return false
	}
	t := b.cur()
	if t == nil || btn == "back" && !t.back || btn == "forward" && !t.fwd {
		return false
	}
	dir := -1
	if btn == "forward" {
		dir = 1
	}
	if e.Button == platform.ButtonRight {
		b.openHistoryMenu(t, dir)
		return true
	}
	if e.Button == platform.ButtonLeft {
		b.fx.longSeq++
		seq := b.fx.longSeq
		time.AfterFunc(longPressDelay, func() {
			b.post(func() {
				if b.fx.longSeq != seq || b.pressBtn != btn || b.cur() != t {
					return
				}
				b.pressBtn = "" // the release does not navigate
				b.openHistoryMenu(t, dir)
			})
		})
	}
	return false // the press goes on (a click navigates)
}

// openHistoryMenu lists t's session history before (dir < 0) or after the
// current entry.
func (b *Browser) openHistoryMenu(t *tab, dir int) {
	btn := "back"
	if dir > 0 {
		btn = "forward"
	}
	anchor := b.buttonRect(btn)
	// SessionHistoryNow answers at once from the engine's published copy,
	// never waiting for a busy page's event loop: the menu opens now, and
	// an Escape pressed next closes it (instead of reaching the hung-page
	// shortcut that stops the page's script)
	entries, cur := t.page.SessionHistoryNow()
	if b.cur() != t || cur < 0 {
		return
	}
	var rows []menuEntry
	for i := cur + dir; i >= 0 && i < len(entries) && len(rows) < 15; i += dir {
		en := entries[i]
		delta := i - cur
		label := titleOr(clipRunes(en.Title, 200), clipRunes(displayURL(en.URL), 300))
		if label == "" {
			label = newTabTitle() // tabstrip.go
		}
		rows = append(rows, menuEntry{label: label, icon: b.iconFor(en.URL), glyph: glyphPage, act: func() {
			if b.hasTab(t) {
				b.userAction(t).GoToOffset(delta)
			}
		}})
	}
	if len(rows) == 0 {
		return
	}
	rows = append(rows, menuEntry{sep: true}, menuEntry{label: i18n.T("navmenu.full_history", "Show full history"), glyph: glyphHistory, hint: historyShortcut(), act: func() { // appmenu.go
		b.openInternal("about:history")
	}})
	b.openMenu(rows, anchor, false, false)
}
