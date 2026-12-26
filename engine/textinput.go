package engine

import (
	"image"
	"strings"
	"time"

	"browser/dom"
	"browser/internal/geom"
	"browser/platform"
	"browser/webapi"
)

// Soft keyboards (Android): the focused editable described to the input
// method (Config.OnTextInputState: keyboard kind, action key, the text
// around the caret, selection, composition), direct edits by offset from
// the input method (platform.TextEditEvent: setSelection,
// setComposingRegion, deleteSurroundingText, Next/Previous), and
// scrolling the focused editable into view when the keyboard shrinks the
// page (RevealFocusedEditable). Offsets are UTF-16 code units of the
// field's value, as in DOM selectionStart.

// TextInputReport describes the focused editable of the keyboard-focused
// document (Config.OnTextInputState).
type TextInputReport struct {
	// Focused: an editable element has the focus; State.Rect is its
	// caret in device pixels of the page viewport (as OnCaretRect).
	Focused bool
	// HasText: State.Text, TextStart and the offsets describe the value
	// (text fields). contenteditable elements report only the kind,
	// action and caret for now.
	HasText bool
	// FocusSeq changes when another editable takes the focus.
	FocusSeq uint64
	// Gesture: the editable took the focus while its document had
	// transient user activation (a tap or key press the page handled:
	// focus() in a click handler, even a slow one). Soft keyboards open
	// for such focus, as in Chrome, but not for autofocus or a script's
	// focus() on its own.
	Gesture bool
	State   platform.TextInputState
}

// textInputTrack is the reporting state (Page.plat.ti, loop goroutine).
type textInputTrack struct {
	known bool
	last  TextInputReport
	// the focused editable of the last report and what was computed when
	// it took the focus
	node    *dom.Node
	nodeDS  *docState
	seq     uint64
	gesture bool
	action  platform.TextInputAction
	login   platform.LoginHint // textinput_login.go
	// contenteditable (textinput_ce.go): the host's text model and a
	// pending setComposingRegion
	ceModel  *ceTIModel
	ceRegion ceTIRegion
}

// tiWindowRunes bounds the text sent around the caret of a long value on
// each side (4 bytes a rune at most: within MaxTextInputText).
const tiWindowRunes = platform.MaxTextInputText / 8

// reportTextInput calls OnTextInputState when the description of the
// focused editable changed (afterRender).
func (p *Page) reportTextInput() {
	if p.cfg.OnTextInputState == nil {
		return
	}
	st := &p.plat.ti
	if p.hidden {
		st.known = false // report afresh when shown again
		return
	}
	rep := p.textInputReport()
	if st.known && rep == st.last {
		return
	}
	st.known, st.last = true, rep
	p.cfg.OnTextInputState(rep)
}

// textInputReport describes the focused editable.
func (p *Page) textInputReport() TextInputReport {
	none := TextInputReport{State: platform.TextInputState{CompStart: -1, CompEnd: -1}}
	st := &p.plat.ti
	kd := p.keyTarget()
	if kd == nil || kd.unloaded {
		st.node, st.nodeDS = nil, nil
		return none
	}
	f := kd.doc.Focused()
	text := f != nil && f == kd.in.editNode && isTextControl(f)
	if f == nil || !f.IsConnected() || !text && !f.IsContentEditable() {
		st.node, st.nodeDS = nil, nil
		return none
	}
	r, ok := p.caretDeviceRect()
	if !ok {
		return none
	}
	if p.vv.on { // viewport.go: as OnCaretRect
		p.vv.mu.Lock()
		ox := p.vv.ox
		p.vv.mu.Unlock()
		r = r.Sub(image.Pt(ox, 0))
	}
	if f != st.node || kd != st.nodeDS {
		st.node, st.nodeDS = f, kd
		st.seq++
		st.gesture = kd.hasTransientActivation() // activation.go
		st.action = kd.imeDefaultAction(f)
		st.login = kd.loginHint(f) // textinput_login.go
	}
	rep := TextInputReport{Focused: true, FocusSeq: st.seq, Gesture: st.gesture}
	s := &rep.State
	s.Rect, s.CompStart, s.CompEnd = r, -1, -1
	s.Doc = kd.top().textInputDoc() // textinput_login.go
	s.Kind, s.Multiline = imeKind(f)
	s.Signed = imeSigned(f)
	if text && (f.IsReadOnly() || f.IsDisabled()) {
		s.Kind = platform.TextInputNone // no keyboard, as in Chrome
	}
	s.Action = st.action
	s.NoLearning = s.Kind == platform.TextInputPassword // the ui adds private windows
	if !text {
		rep.HasText = kd.ceFillTextInput(s, f) // textinput_ce.go
		return rep
	}
	rep.HasText = true
	kd.fillTextInput(s, f, s.Kind == platform.TextInputPassword)
	s.Login = st.login
	return rep
}

// fillTextInput puts the value of text field f (a window around the
// caret of a long one), its selection and its composition into s. A
// password is sent as bullets: the keyboard gets the offsets, not the
// text.
func (ds *docState) fillTextInput(s *platform.TextInputState, f *dom.Node, password bool) {
	r := ds.syncEdit(f)
	a, b := ds.in.selection()
	s.SelStart, s.SelEnd = runeToUTF16(r, a), runeToUTF16(r, b)
	if im := &ds.p.plat.ime; im.active && im.inValue && im.ds == ds && im.target == f {
		if cs, ce := compositionRange(im, &ds.in, r); ce > cs {
			s.CompStart, s.CompEnd = runeToUTF16(r, cs), runeToUTF16(r, ce)
		}
	}
	w0, w1 := 0, len(r)
	if len(r) > 2*tiWindowRunes {
		w0 = max(0, min(a-tiWindowRunes, len(r)-2*tiWindowRunes))
		w1 = min(len(r), w0+2*tiWindowRunes)
	}
	s.TextStart = runeToUTF16(r, w0)
	if password {
		s.Text = strings.Repeat("•", runeToUTF16(r, w1)-s.TextStart)
		return
	}
	s.Text = string(r[w0:w1])
}

// imeKind maps a focused editable to a soft keyboard kind, as Chrome:
// inputmode first (except on password fields), then the input type.
func imeKind(f *dom.Node) (platform.TextInputKind, bool) {
	if f.IsHTMLElement("textarea") {
		return imeInputMode(f, platform.TextInputText), true
	}
	if !f.IsHTMLElement("input") {
		return imeInputMode(f, platform.TextInputText), true // contenteditable
	}
	k := platform.TextInputText
	switch f.InputType() {
	case "password":
		return platform.TextInputPassword, false
	case "email":
		k = platform.TextInputEmail
	case "number":
		k = platform.TextInputDecimal // Chrome: signed decimal digits
	case "tel":
		k = platform.TextInputTel
	case "url":
		k = platform.TextInputURL
	case "search":
		k = platform.TextInputSearch
	}
	return imeInputMode(f, k), false
}

// imeSigned reports whether f is a number field without an inputmode
// of its own: its value may be negative.
func imeSigned(f *dom.Node) bool {
	_, mode := f.GetAttribute("inputmode")
	return !mode && f.IsHTMLElement("input") && f.InputType() == "number"
}

// imeInputMode applies the inputmode attribute (HTML): none hides the
// keyboard (TextInputNone).
func imeInputMode(f *dom.Node, k platform.TextInputKind) platform.TextInputKind {
	v, ok := f.GetAttribute("inputmode")
	if !ok {
		return k
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "none":
		return platform.TextInputNone
	case "text":
		return platform.TextInputText
	case "decimal":
		return platform.TextInputDecimal
	case "numeric":
		return platform.TextInputNumber
	case "tel":
		return platform.TextInputTel
	case "search":
		return platform.TextInputSearch
	case "email":
		return platform.TextInputEmail
	case "url":
		return platform.TextInputURL
	}
	return k
}

// imeDefaultAction picks the keyboard's action key for f: enterkeyhint,
// else as Chrome: Enter in a multi-line editable, Search for a search
// field, Next when a later text field of the same form exists, else Go.
func (ds *docState) imeDefaultAction(f *dom.Node) platform.TextInputAction {
	if v, ok := f.GetAttribute("enterkeyhint"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "enter":
			return platform.ActionEnter
		case "done":
			return platform.ActionDone
		case "go":
			return platform.ActionGo
		case "next":
			return platform.ActionNext
		case "previous":
			return platform.ActionPrevious
		case "search":
			return platform.ActionSearch
		case "send":
			return platform.ActionSend
		}
	}
	k, multi := imeKind(f)
	switch {
	case multi:
		return platform.ActionEnter
	case k == platform.TextInputSearch:
		return platform.ActionSearch
	case ds.imeNextField(f, false) != nil:
		return platform.ActionNext
	}
	return platform.ActionGo
}

// imeNextField returns the next (back: previous) text field after f in
// sequential focus order that belongs to f's form, is enabled and
// editable; nil if none or f has no form (Chrome's
// NextFocusableElementForImeAndAutofill, without selects).
func (ds *docState) imeNextField(f *dom.Node, back bool) *dom.Node {
	if !isTextControl(f) {
		return nil
	}
	form := f.FormOwner()
	if form == nil {
		return nil
	}
	order := ds.tabOrder()
	idx := -1
	for i, n := range order {
		if n == f {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	step := 1
	if back {
		step = -1
	}
	for i := idx + step; i >= 0 && i < len(order); i += step {
		n := order[i]
		if isTextControl(n) && !n.IsReadOnly() && !n.IsDisabled() && n.FormOwner() == form {
			return n
		}
	}
	return nil
}

// handleTextEdit applies a soft keyboard's direct edit to the focused
// editable of the keyboard-focused document (platInputPre).
func (p *Page) handleTextEdit(e platform.TextEditEvent) {
	kd := p.keyTarget()
	if kd == nil || kd.unloaded {
		return
	}
	f := kd.doc.Focused()
	field := f != nil && f.IsConnected() && f == kd.in.editNode && isTextControl(f)
	im := &p.plat.ime
	switch e.Kind {
	case platform.TextEditFocusNext, platform.TextEditFocusPrevious:
		back := e.Kind == platform.TextEditFocusPrevious
		p.imeSettle(kd, f)
		if field {
			if n := kd.imeNextField(f, back); n != nil {
				kd.focus(n, false)
				if kd.current() && kd.doc.Focused() == n {
					kd.scrollIntoViewIfNeeded(n)
				}
				return
			}
		}
		var mods platform.Mods
		if back {
			mods = platform.ModShift
		}
		p.synthKey("Tab", mods, 1)
		return
	case platform.TextEditDelete:
		if !field {
			// contenteditable: as many Backspace/Delete presses
			p.synthKey("Backspace", 0, e.Before)
			p.synthKey("Delete", 0, e.After)
			return
		}
		p.imeSettle(kd, f)
		kd.imeDeleteSurrounding(f, e.Before, e.After)
		return
	}
	if !field {
		p.ceTextEdit(kd, f, e) // contenteditable: textinput_ce.go
		return
	}
	r := kd.syncEdit(f)
	a := utf16ToRune(r, max(0, e.Start))
	b := utf16ToRune(r, max(0, e.End))
	if b < a {
		a, b = b, a
	}
	switch e.Kind {
	case platform.TextEditSelect:
		if im.active || im.endPending {
			p.imeSettle(kd, f)
			r = kd.syncEdit(f)
			a, b = min(a, len(r)), min(b, len(r))
		}
		kd.in.anchor, kd.in.caret = a, b
		kd.in.blinkStart = time.Now()
		p.dirty = true
	case platform.TextEditComposeRegion:
		if im.active || im.endPending {
			p.imeSettle(kd, f)
			r = kd.syncEdit(f)
			a, b = min(a, len(r)), min(b, len(r))
		}
		if a == b || f.IsReadOnly() || f.IsDisabled() {
			return
		}
		// the existing text a..b becomes the composition (ime.go): the
		// next update replaces it, a commit of the same text keeps it
		placed := string(r[a:b])
		*im = imeState{ds: kd, target: f, active: true, seq: im.seq + 1,
			inValue: true, start: a, n: b - a, placed: placed}
		p.dirty = true
		kd.fireComposition(f, "compositionstart", placed)
	}
}

// imeSettle ends a composition before a direct edit, keeping its text
// in a text field (the backend normally finishes it first).
func (p *Page) imeSettle(kd *docState, f *dom.Node) {
	im := &p.plat.ime
	if !im.active && !im.endPending {
		return
	}
	if im.inValue && im.ds == kd && im.target == f {
		p.confirmComposition(kd, f) // ime.go
		return
	}
	p.finishComposition("")
}

// imeDeleteSurrounding deletes before UTF-16 units before the selection
// of text field f and after units after it, keeping the selection
// (deleteSurroundingText), with input events.
func (ds *docState) imeDeleteSurrounding(f *dom.Node, before, after int) {
	in := &ds.in
	r := ds.syncEdit(f)
	_, s1 := in.selection()
	if after > 0 {
		e := utf16ToRune(r, runeToUTF16(r, s1)+min(after, len(r)*2))
		if e > s1 {
			anchor, caret := in.anchor, in.caret
			ds.edit(f, r, "", "deleteContentForward", s1, e)
			if !ds.current() || ds.doc.Focused() != f || f != in.editNode {
				return
			}
			r = ds.syncEdit(f)
			in.anchor, in.caret = min(anchor, len(r)), min(caret, len(r))
		}
	}
	if before > 0 {
		s0, _ := in.selection()
		b := utf16ToRune(r, max(0, runeToUTF16(r, s0)-before))
		if b < s0 {
			anchor, caret := in.anchor, in.caret
			ds.edit(f, r, "", "deleteContentBackward", b, s0)
			if !ds.current() || ds.doc.Focused() != f || f != in.editNode {
				return
			}
			r = ds.syncEdit(f)
			d := s0 - b
			in.anchor, in.caret = max(0, min(anchor-d, len(r))), max(0, min(caret-d, len(r)))
		}
	}
}

// maxSynthKeys bounds the key presses one edit synthesizes.
const maxSynthKeys = 256

// synthKey delivers n presses of key k to the keyboard-focused document
// (an edit the focused element cannot take by offset).
func (p *Page) synthKey(k string, mods platform.Mods, n int) {
	n = min(max(n, 0), maxSynthKeys)
	for i := 0; i < n; i++ {
		kd := p.keyTarget()
		if kd == nil || kd.unloaded {
			return
		}
		kd.in.mods = mods
		kd.handleKey(platform.KeyEvent{Key: k, Code: k, Mods: mods, Down: true})
		if kd = p.keyTarget(); kd == nil || kd.unloaded {
			return
		}
		kd.handleKey(platform.KeyEvent{Key: k, Code: k, Mods: mods})
	}
}

// revealMargin is how much room below a focused field
// RevealFocusedEditable also brings into view (CSS px): the hint or
// error message a page shows under it.
const revealMargin = 72

// RevealFocusedEditable scrolls the focused editable element into view
// if it is not fully visible (centered, as Chrome does when a soft
// keyboard shrinks the page), along with a little room below it. The ui
// calls it after a resize that made the page shorter while an editable
// has the focus. Goroutine-safe.
func (p *Page) RevealFocusedEditable() {
	p.post("user-interaction", func() {
		kd := p.keyTarget()
		if kd == nil || kd.unloaded {
			return
		}
		f := kd.doc.Focused()
		if f == nil || !f.IsConnected() || !(isTextControl(f) || f.IsContentEditable()) {
			return
		}
		kd.scrollIntoViewIfNeeded(f)
		t := kd.layoutTree()
		if t == nil {
			return
		}
		bb, ok := t.BorderBox(f)
		if !ok {
			return
		}
		// the room below, without losing the field's top
		vh := float64(p.devH) / max(p.dpr, 0.01)
		extra := min(float64(revealMargin), max(0, vh-bb.H())/2)
		r := geom.Rect{Min: bb.Min, Max: geom.Pt(bb.Max.X, bb.Max.Y+extra)}
		kd.scrollRectIntoView(f, r, webapi.ScrollIntoViewOptions{Block: webapi.ScrollAlignNearest, Inline: webapi.ScrollAlignNearest}, 0)
		p.dirty = true
	})
}
