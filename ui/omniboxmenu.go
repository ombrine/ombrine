package ui

import (
	"runtime"
	"strings"
	"unicode/utf8"

	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// The address bar's context menu (right click, the Menu key or
// Shift+F10 while it has focus), as in Chromium: Cut, Copy, Paste,
// "Paste and go" / "Paste and search", Delete, Select all. A right click
// on the unfocused bar focuses it and selects its text first. The
// clipboard is read on a goroutine (its owner may stall) and the menu
// opens when the text arrives, unless the user moved on meanwhile.

// maxAddrPaste bounds clipboard text pasted into the address bar.
const maxAddrPaste = 8192

// openAddressMenu opens the menu at chrome (x, y) (keyboard: below the
// caret, first row focused).
func (b *Browser) openAddressMenu(x, y float64, keyboard bool) {
	if b.cur() == nil {
		return
	}
	if !b.addrFocus {
		b.focusAddress() // selects all, as Chromium's right click does
	}
	b.closeSuggest()
	seq := b.navSeq
	anchor := geom.RectXYWH(x, y-2, 0, 0)
	if keyboard {
		r := b.addressRect()
		cx := b.addrTextX() + b.painter(nil).measure(string(b.addr[:min(b.caret, len(b.addr))]))
		anchor = geom.RectXYWH(min(cx, r.Max.X-20), r.Max.Y-4, 0, 0)
	}
	clip := b.clip
	if clip == nil {
		b.showAddressMenu("", seq, anchor, keyboard)
		return
	}
	go func() {
		s, err := clip.ReadClipboard()
		if err != nil {
			s = ""
		}
		b.postUser(func() { b.showAddressMenu(s, seq, anchor, keyboard) })
	}()
}

// cleanPaste turns clipboard text into one address-bar line.
func cleanPaste(s string) string {
	if len(s) > maxAddrPaste {
		s = s[:maxAddrPaste]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case r < 0x20 || r == 0x7f:
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// pasteGoesTo reports whether "Paste and go" (true) or "Paste and
// search" (false) describes navigating to s.
func pasteGoesTo(s string) bool {
	c := ClassifyInput(s)
	switch c.Kind {
	case InputURL:
		return true
	case InputAmbiguous:
		return strings.Contains(c.Host, ".")
	}
	return false
}

func (b *Browser) showAddressMenu(clipStr string, seq uint64, anchor geom.Rect, keyboard bool) {
	t := b.cur()
	if !b.addrFocus || b.navSeq != seq || t == nil {
		return
	}
	paste := cleanPaste(clipStr)
	s0, s1 := min(b.anchor, b.caret), max(b.anchor, b.caret)
	s1 = min(s1, len(b.addr))
	hasSel := s0 < s1
	accel := platform.ModCtrl
	if runtime.GOOS == "darwin" {
		accel = platform.ModMeta
	}
	key := func(k string, m platform.Mods) func() {
		return func() {
			if b.addrFocus {
				b.addrKey(platform.KeyEvent{Key: k, Mods: m, Down: true})
			}
		}
	}
	goLabel := i18n.T("omniboxmenu.paste_search", "Paste and search")
	if pasteGoesTo(paste) {
		goLabel = i18n.T("omniboxmenu.paste_go", "Paste and go")
	}
	es := []menuEntry{
		{label: i18n.T("common.undo", "Undo"), hint: accelLabel(false, "Z"), disabled: !b.addrCanUndo(), act: func() {
			if b.addrFocus {
				b.addrUndo()
			}
		}},
		{sep: true},
		{label: i18n.T("common.cut", "Cut"), hint: accelLabel(false, "X"), disabled: !hasSel || b.clip == nil, act: func() {
			if b.addrFocus {
				b.addrUndoPush(addrEditOther)
				b.addrKey(platform.KeyEvent{Key: "x", Mods: accel, Down: true})
			}
		}},
		{label: i18n.T("common.copy", "Copy"), hint: accelLabel(false, "C"), disabled: !hasSel || b.clip == nil, act: key("c", accel)},
		{label: i18n.T("common.paste", "Paste"), hint: accelLabel(false, "V"), disabled: paste == "", act: func() {
			if b.addrFocus {
				b.addrPaste(paste)
			}
		}},
		{label: goLabel, disabled: paste == "", act: func() { b.pasteAndGo(paste) }},
		{label: i18n.T("common.delete", "Delete"), disabled: !hasSel, act: func() {
			if b.addrFocus {
				b.addrUndoPush(addrEditOther)
				b.addrKey(platform.KeyEvent{Key: "Delete", Down: true})
			}
		}},
		{sep: true},
		{label: i18n.T("common.select_all", "Select all"), hint: accelLabel(false, "A"), disabled: len(b.addr) == 0 || (s0 == 0 && s1 == len(b.addr)), act: key("a", accel)},
	}
	b.openMenu(es, anchor, false, keyboard)
}

// addrPaste replaces the address bar's selection with s (already
// cleaned), like Ctrl+V.
func (b *Browser) addrPaste(s string) {
	if s == "" {
		return
	}
	b.addrUndoPush(addrEditOther)
	// typed text goes through addrKey so that suggestions follow; a
	// one-rune paste must not count as typing (inline completion)
	b.addrKey(platform.KeyEvent{Key: "Unidentified", Text: s, Down: true})
}

// pasteAndGo navigates the current tab to s ("Paste and go"/"Paste and
// search").
func (b *Browser) pasteAndGo(s string) {
	t := b.cur()
	if t == nil || s == "" {
		return
	}
	b.closeSuggest()
	b.addrUndoReset()
	b.addrFocus = false
	t.editing = false
	b.addr = []rune(s)
	b.navigateInput(t, s)
	b.updateTextInputRect()
	b.dirtyCh = true
}
