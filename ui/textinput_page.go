package ui

import (
	"math"
	"unicode/utf16"

	"browser/engine"
	"browser/platform"
)

// Soft keyboards (platform.TextInputStater: Android) and page editables:
// the engine describes the focused field (engine.TextInputReport: kind,
// action key, the text around the caret, selection, composition), which
// goes to the keyboard as the address bar's description does
// (addrTextInputState); the keyboard's direct edits by offset
// (platform.TextEditEvent) go to the address bar or the page; and a
// keyboard that shrinks the window scrolls the focused field into view.

// pageTextInput is the last description of the current tab's focused
// editable.
type pageTextInput struct {
	t   *tab
	rep engine.TextInputReport
	seq uint64 // the FocusSeq whose user gesture was passed on
}

// pageTextInputHook is the engine.Config.OnTextInputState of tab t; nil
// when the window has no soft keyboard.
func (b *Browser) pageTextInputHook(t *tab) func(engine.TextInputReport) {
	if _, ok := b.textInput.(platform.TextInputStater); !ok {
		return nil
	}
	return func(rep engine.TextInputReport) {
		t.post(func(b *Browser) {
			if b.cur() != t {
				return
			}
			b.pageTI.t, b.pageTI.rep = t, rep
			// the caret comes with the description (OnCaretRect follows
			// with the same values)
			b.caretRect, b.caretOK = rep.State.Rect, rep.Focused
			b.updateTextInputRect()
		})
	}
}

// pageTextInputState describes the current tab's focused editable to a
// soft keyboard; false when there is no description to send (no soft
// keyboard, none yet for this tab, a contenteditable element: the caller
// sends the caret only).
func (b *Browser) pageTextInputState() bool {
	ts, ok := b.textInput.(platform.TextInputStater)
	pt := &b.pageTI
	if !ok || pt.t == nil || pt.t != b.cur() || !pt.rep.Focused {
		return false
	}
	rep := pt.rep
	if rep.State.Kind == platform.TextInputNone {
		b.hideTextInput() // mobile.go: inputmode=none, a read-only field
		return true
	}
	if !rep.HasText {
		return false
	}
	st := rep.State
	st.Rect = st.Rect.Add(b.pageOrigin())
	st.NoLearning = st.NoLearning || b.curPrivate()
	if rep.Gesture && rep.FocusSeq != pt.seq {
		// focus() from a tap or click the page handled, maybe later than
		// the backend's own tap window (a slow page)
		if g, ok := b.textInput.(platform.TextInputGesturer); ok {
			g.TextInputGesture()
		}
	}
	pt.seq = rep.FocusSeq
	ts.SetTextInputState(st)
	return true
}

// pageInputDoc is the document of the current tab's focused editable
// (platform.TextInputState.Doc); a number no document has when the
// engine has not described it yet.
func (b *Browser) pageInputDoc() uint64 {
	pt := &b.pageTI
	if pt.t == nil || pt.t != b.cur() || !pt.rep.Focused || pt.rep.State.Doc == 0 {
		return math.MaxUint64
	}
	return pt.rep.State.Doc
}

// revealFocusedOnShrink scrolls the focused page editable into view
// after the window got shorter at the same width (a soft keyboard
// opened), as mobile browsers do.
func (b *Browser) revealFocusedOnShrink(oldW, oldH int) {
	if b.h >= oldH || b.w != oldW || !b.caretOK || b.addrFocus {
		return
	}
	if _, ok := b.textInput.(platform.TextInputStater); !ok {
		return
	}
	if t := b.cur(); t != nil {
		t.page.RevealFocusedEditable()
	}
}

// handleTextEdit applies a soft keyboard's direct edit to the address
// bar or the page.
func (b *Browser) handleTextEdit(e platform.TextEditEvent) {
	if b.saveFieldTextEdit(e) { // phone_savefield.go: the file dialog's path field
		return
	}
	if b.chromeFieldTextEdit(e) { // phone_chrome.go: find bar, bookmark editor
		return
	}
	if b.as != nil && b.as.open && b.as.focus && b.as.kf == "" && !b.addrFocus {
		// the assistant's input (assistant_a11y.go) takes keys only
		if e.Kind == platform.TextEditDelete {
			b.synthKeys("Backspace", e.Before)
			b.synthKeys("Delete", e.After)
		}
		return
	}
	if b.addrFocus {
		b.addrTextEdit(e)
		return
	}
	if t := b.cur(); t != nil {
		t.page.SendInput(e)
	}
}

// handleLoginFill passes the second half of a login picked in the
// system's password manager to the page whose field asked for it.
func (b *Browser) handleLoginFill(e platform.LoginFillEvent) {
	if b.loginFocused(e.Seq) {
		b.pageTI.t.page.SendInput(e)
	}
}

// loginPage reports whether an editable of the current tab's page has the
// focus. Text for a sign-in field goes to the page then, which drops it
// unless it is still the document of that field (engine loginTextFits).
func (b *Browser) loginPage() bool {
	pt := &b.pageTI
	return pt.t != nil && pt.t == b.cur() && !b.addrFocus && pt.rep.Focused
}

// loginFocused reports whether the sign-in field with this LoginHint.Seq
// still has the focus, in the current tab.
func (b *Browser) loginFocused(seq uint32) bool {
	return seq != 0 && b.loginPage() && b.pageTI.rep.State.Login.Seq == seq
}

// synthKeys delivers n presses of key k (at most 256).
func (b *Browser) synthKeys(k string, n int) {
	for i := 0; i < min(max(n, 0), 256); i++ {
		b.handleKey(platform.KeyEvent{Key: k, Code: k, Down: true})
		b.handleKey(platform.KeyEvent{Key: k, Code: k})
	}
}

// addrTextEdit applies a direct edit to the address bar (offsets: UTF-16
// units of b.addr, as addrTextInputState reports them).
func (b *Browser) addrTextEdit(e platform.TextEditEvent) {
	b.clampAddrSel()
	at := func(u int) int { return addrRuneAt(b.addr, u) }
	switch e.Kind {
	case platform.TextEditSelect:
		b.preedit = ""
		b.anchor, b.caret = at(e.Start), at(e.End)
		b.addrSelectionChanged()
	case platform.TextEditComposeRegion:
		s, t := at(e.Start), at(e.End)
		if s > t {
			s, t = t, s
		}
		if s == t || b.preedit != "" {
			return
		}
		// the region becomes the preedit (handleComposition): the next
		// update replaces it, the commit puts it back
		b.preedit = string(b.addr[s:t])
		b.addr = append(append([]rune{}, b.addr[:s]...), b.addr[t:]...)
		b.anchor, b.caret = s, s
	case platform.TextEditDelete:
		b.preedit = ""
		s0, s1 := min(b.anchor, b.caret), max(b.anchor, b.caret)
		end := at(addrUTF16(b.addr[:s1]) + max(0, min(e.After, 2*len(b.addr))))
		start := at(max(0, addrUTF16(b.addr[:s0])-max(0, e.Before)))
		if start == s0 && end == s1 {
			return
		}
		r := append(append(append([]rune{}, b.addr[:start]...), b.addr[s0:s1]...), b.addr[end:]...)
		b.addr = r
		b.anchor, b.caret = start, start+(s1-s0)
		b.navSeq++                                         // editing drops a pending ambiguous-input lookup
		b.addrChanged(platform.KeyEvent{Key: "Backspace"}) // suggest.go
	default:
		return // Next/Previous: the address bar's key is Go
	}
	b.dirtyCh = true
	b.updateTextInputRect()
}

// addrUTF16 is the length of rs in UTF-16 units.
func addrUTF16(rs []rune) int {
	n := 0
	for _, c := range rs {
		n += max(1, utf16.RuneLen(c))
	}
	return n
}

// addrRuneAt converts a UTF-16 offset of rs to a rune index (clamped).
func addrRuneAt(rs []rune, u int) int {
	n := 0
	for i, c := range rs {
		if n >= u {
			return i
		}
		n += max(1, utf16.RuneLen(c))
	}
	return len(rs)
}
