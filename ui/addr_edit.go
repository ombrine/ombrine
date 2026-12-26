package ui

import (
	"runtime"
	"strings"
	"time"
	"unicode"

	"browser/platform"
)

// Address-bar keyboard editing extensions and undo/redo:
//
//   - Word movement and word deletion: Ctrl+←/→/Backspace/Delete on
//     Windows/Linux, Option+←/→/Backspace/Delete on macOS.
//   - macOS line movement and deletion (⌘←/→/↑/↓, ⌘⌫/⌦) and Cocoa Emacs
//     bindings (Ctrl+A/E/B/F/H/D/K), matching engine/editkeys.go.
//   - Bounded undo/redo stack (Ctrl+Z / Ctrl+Shift+Z / Ctrl+Y; on macOS
//     ⌘Z / ⇧⌘Z) exposed in the address-bar context menu (omniboxmenu.go).

// addrEditGOOS is runtime.GOOS (tests override it to exercise macOS
// editing bindings on other platforms).
var addrEditGOOS = runtime.GOOS

const maxAddrUndo = 100

type addrEditKind uint8

const (
	addrEditNone addrEditKind = iota
	addrEditInsert
	addrEditDelete
	addrEditOther
)

type addrSnap struct {
	text   string
	anchor int
	caret  int
}

type addrUndoState struct {
	tab      *tab
	undo     []addrSnap
	redo     []addrSnap
	lastKind addrEditKind
	lastText string
}

func (b *Browser) addrSnapNow() addrSnap {
	b.clampAddrSel()
	return addrSnap{text: string(b.addr), anchor: b.anchor, caret: b.caret}
}

func (b *Browser) addrUndoReset() {
	b.fx.addrUndo = addrUndoState{}
}

func (b *Browser) addrUndoSync() {
	t := b.cur()
	if !b.addrFocus || t == nil || (b.fx.addrUndo.tab != nil && b.fx.addrUndo.tab != t) {
		b.addrUndoReset()
	}
}

// addrUndoPush records the current address-bar text before an edit.
// Consecutive single-character typing or single-character deletions
// coalesce into one undo entry; word/line/clipboard/selection edits
// start a new entry.
func (b *Browser) addrUndoPush(kind addrEditKind) {
	b.addrUndoSync()
	t := b.cur()
	if t == nil || !b.addrFocus {
		return
	}
	u := &b.fx.addrUndo
	u.tab = t
	snap := b.addrSnapNow()
	u.redo = nil
	coalesce := (kind == addrEditInsert || kind == addrEditDelete) &&
		u.lastKind == kind &&
		len(u.undo) > 0 &&
		snap.anchor == snap.caret
	if !coalesce {
		if len(u.undo) > 0 && u.undo[len(u.undo)-1].text == snap.text {
			u.undo[len(u.undo)-1] = snap
		} else {
			if len(u.undo) >= maxAddrUndo {
				copy(u.undo, u.undo[1:])
				u.undo = u.undo[:maxAddrUndo-1]
			}
			u.undo = append(u.undo, snap)
		}
	}
	u.lastKind = kind
	u.lastText = snap.text
}

func (b *Browser) addrCanUndo() bool {
	b.addrUndoSync()
	return len(b.fx.addrUndo.undo) > 0
}

func (b *Browser) addrApplySnap(s addrSnap) {
	b.addr = []rune(s.text)
	b.anchor, b.caret = s.anchor, s.caret
	b.clampAddrSel()
	b.blinkStart = time.Now()
	b.dirtyCh = true
	b.navSeq++
	b.updateTextInputRect()
	b.addrSelectionChanged()
	b.addrChanged(platform.KeyEvent{})
}

func (b *Browser) addrUndo() bool {
	b.addrUndoSync()
	u := &b.fx.addrUndo
	if len(u.undo) == 0 {
		return false
	}
	cur := b.addrSnapNow()
	prev := u.undo[len(u.undo)-1]
	u.undo = u.undo[:len(u.undo)-1]
	if len(u.redo) >= maxAddrUndo {
		copy(u.redo, u.redo[1:])
		u.redo = u.redo[:maxAddrUndo-1]
	}
	u.redo = append(u.redo, cur)
	u.lastKind = addrEditNone
	u.lastText = prev.text
	b.addrApplySnap(prev)
	return true
}

func (b *Browser) addrRedo() bool {
	b.addrUndoSync()
	u := &b.fx.addrUndo
	if len(u.redo) == 0 {
		return false
	}
	cur := b.addrSnapNow()
	next := u.redo[len(u.redo)-1]
	u.redo = u.redo[:len(u.redo)-1]
	if len(u.undo) >= maxAddrUndo {
		copy(u.undo, u.undo[1:])
		u.undo = u.undo[:maxAddrUndo-1]
	}
	u.undo = append(u.undo, cur)
	u.lastKind = addrEditNone
	u.lastText = next.text
	b.addrApplySnap(next)
	return true
}

func addrIsWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func addrWordLeft(r []rune, i int) int {
	i = max(0, min(i, len(r)))
	for i > 0 && !addrIsWordRune(r[i-1]) {
		i--
	}
	for i > 0 && addrIsWordRune(r[i-1]) {
		i--
	}
	return i
}

func addrWordRight(r []rune, i int) int {
	i = max(0, min(i, len(r)))
	for i < len(r) && !addrIsWordRune(r[i]) {
		i++
	}
	for i < len(r) && addrIsWordRune(r[i]) {
		i++
	}
	return i
}

// addrEditKey handles word/Mac/Emacs address-bar editing keys and
// undo/redo, and snapshots the text before keys that fall through to
// addrKey. It returns true when it consumed e.
func (b *Browser) addrEditKey(e platform.KeyEvent) bool {
	b.addrUndoSync()
	b.clampAddrSel()
	s0, s1 := min(b.anchor, b.caret), max(b.anchor, b.caret)
	mac := addrEditGOOS == "darwin"
	ctrl, alt, meta, shift := e.Mods.Ctrl(), e.Mods.Alt(), e.Mods.Meta(), e.Mods.Shift()
	accel := ctrl && !alt && !meta
	wordMod := ctrl && !alt && !meta
	if mac {
		accel = meta && !alt && !ctrl
		wordMod = alt && !ctrl && !meta
	}
	emacs := mac && ctrl && !alt && !meta
	key := strings.ToLower(e.Key)

	moveTo := func(i int) {
		i = max(0, min(i, len(b.addr)))
		b.caret = i
		if !shift {
			b.anchor = i
		}
		b.fx.addrUndo.lastKind = addrEditNone
		b.blinkStart = time.Now()
		b.dirtyCh = true
		b.navSeq++
		b.updateTextInputRect()
		b.addrSelectionChanged()
	}
	deleteRange := func(from, to int, kind addrEditKind) {
		from = max(0, min(from, len(b.addr)))
		to = max(from, min(to, len(b.addr)))
		if from == to {
			return
		}
		b.addrUndoPush(kind)
		r := append([]rune{}, b.addr[:from]...)
		r = append(r, b.addr[to:]...)
		b.addr = r
		b.caret, b.anchor = from, from
		b.blinkStart = time.Now()
		b.dirtyCh = true
		b.navSeq++
		b.updateTextInputRect()
		b.addrSelectionChanged()
		b.addrChanged(platform.KeyEvent{Key: e.Key, Mods: e.Mods, Down: true})
	}

	switch {
	case accel && !shift && key == "z":
		b.addrUndo()
		return true
	case accel && shift && key == "z", !mac && ctrl && !shift && !alt && !meta && key == "y":
		b.addrRedo()
		return true
	case wordMod && e.Key == "ArrowLeft":
		moveTo(addrWordLeft(b.addr, b.caret))
		return true
	case wordMod && e.Key == "ArrowRight":
		moveTo(addrWordRight(b.addr, b.caret))
		return true
	case wordMod && !shift && e.Key == "Backspace":
		if s0 != s1 {
			deleteRange(s0, s1, addrEditOther)
		} else {
			deleteRange(addrWordLeft(b.addr, s0), s0, addrEditOther)
		}
		return true
	case wordMod && !shift && e.Key == "Delete":
		if s0 != s1 {
			deleteRange(s0, s1, addrEditOther)
		} else {
			deleteRange(s1, addrWordRight(b.addr, s1), addrEditOther)
		}
		return true
	case mac && meta && !ctrl && !alt && (e.Key == "ArrowLeft" || e.Key == "ArrowUp"):
		moveTo(0)
		return true
	case mac && meta && !ctrl && !alt && (e.Key == "ArrowRight" || e.Key == "ArrowDown"):
		moveTo(len(b.addr))
		return true
	case mac && meta && !shift && !ctrl && !alt && e.Key == "Backspace":
		if s0 != s1 {
			deleteRange(s0, s1, addrEditOther)
		} else {
			deleteRange(0, s0, addrEditOther)
		}
		return true
	case mac && meta && !shift && !ctrl && !alt && e.Key == "Delete":
		if s0 != s1 {
			deleteRange(s0, s1, addrEditOther)
		} else {
			deleteRange(s1, len(b.addr), addrEditOther)
		}
		return true
	case emacs && key == "a":
		moveTo(0)
		return true
	case emacs && key == "e":
		moveTo(len(b.addr))
		return true
	case emacs && key == "b":
		if s0 != s1 && !shift {
			moveTo(s0)
		} else {
			moveTo(b.caret - 1)
		}
		return true
	case emacs && key == "f":
		if s0 != s1 && !shift {
			moveTo(s1)
		} else {
			moveTo(b.caret + 1)
		}
		return true
	case emacs && !shift && key == "h":
		if s0 != s1 {
			deleteRange(s0, s1, addrEditDelete)
		} else if s0 > 0 {
			deleteRange(s0-1, s0, addrEditDelete)
		}
		return true
	case emacs && !shift && key == "d":
		if s0 != s1 {
			deleteRange(s0, s1, addrEditDelete)
		} else if s1 < len(b.addr) {
			deleteRange(s1, s1+1, addrEditDelete)
		}
		return true
	case emacs && !shift && key == "k":
		if s0 != s1 {
			deleteRange(s0, s1, addrEditOther)
		} else {
			deleteRange(s1, len(b.addr), addrEditOther)
		}
		return true
	}

	// Keys that fall through to addrKey (browser.go): snapshot before
	// mutations so Ctrl+Z / Undo reverses them too.
	plain := !ctrl && !alt && !meta
	switch {
	case e.Key == "Enter" || e.Key == "Escape" || e.Key == "Tab":
		b.addrUndoReset()
	case e.Key == "ArrowLeft" || e.Key == "ArrowRight" || e.Key == "Home" || e.Key == "End":
		b.fx.addrUndo.lastKind = addrEditNone
	case plain && e.Key == "Backspace":
		if s0 != s1 {
			b.addrUndoPush(addrEditOther)
		} else if s0 > 0 {
			b.addrUndoPush(addrEditDelete)
		}
	case plain && e.Key == "Delete":
		if s0 != s1 {
			b.addrUndoPush(addrEditOther)
		} else if s1 < len(b.addr) {
			b.addrUndoPush(addrEditDelete)
		}
	case accel && !shift && key == "x":
		if b.clip != nil && s0 != s1 {
			b.addrUndoPush(addrEditOther)
		}
	case accel && !shift && key == "v":
		if b.clip != nil {
			b.addrUndoPush(addrEditOther)
		}
	case plain && e.Text != "":
		if r := []rune(e.Text); len(r) > 0 && r[0] >= 0x20 && r[0] != 0x7f {
			if s0 != s1 || unicode.IsSpace(r[0]) {
				b.addrUndoPush(addrEditOther)
			} else {
				b.addrUndoPush(addrEditInsert)
			}
		}
	}
	return false
}
