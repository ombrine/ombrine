package engine

import (
	"strings"
	"time"
	"unicode/utf8"

	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/platform"
)

// Input-method composition (protocol: platform/internal/ptypes/ime.go).
//
// CompositionStart/Update/End fire compositionstart/compositionupdate/
// compositionend at the focused editable element. The committed text
// arrives right after CompositionEnd as an ordinary KeyEvent pair, which
// is inserted as "insertCompositionText" (input events with isComposing)
// before compositionend fires with the committed data. If no committed
// key follows, compositionend fires with empty data after a short delay.
//
// In a text field (input, textarea) the preedit is part of the value, as
// in Chromium: every update replaces the composed range and fires
// beforeinput/input "insertCompositionText" with isComposing, so pages
// see what is typed while the input method composes (search-as-you-type
// with Android keyboards, which compose every word); the composed range
// is underlined (paintPreedit). A composition cancelled while the field
// keeps the focus removes the range ("deleteCompositionText"); one that
// ends because the focus moved keeps it (Chromium confirms it). In
// contenteditable the preedit is only painted and enters the document
// at commit.

// CompositionDetail is the Detail of composition events.
type CompositionDetail struct{ Data string }

const (
	maxPreeditBytes  = 4096
	compositionGrace = 150 * time.Millisecond
)

type imeState struct {
	ds         *docState
	target     *dom.Node
	active     bool   // composing (preedit shown)
	text       string // current preedit
	cursor     int    // caret in text (UTF-8 byte offset)
	endPending bool   // CompositionEnd seen, waiting for the committed key
	inCommit   bool   // inserting the committed text (isComposing input events)
	swallowUp  string // Key of the committed KeyEvent whose release is dropped
	seq        int

	// a text field's composition in its value (inValue): the composed
	// range is [start, start+n) runes holding placed; the first update
	// replaces the selection [start, start+sel) instead
	inValue bool
	start   int
	n       int
	sel     int
	placed  string
	// kept: the last composition was kept in its field when the focus
	// moved; the input method's own CompositionEnd and commit for it,
	// arriving later, are dropped (dropCommit) rather than typed into
	// the newly focused field
	kept, dropCommit bool
}

// composable reports whether n accepts composition input.
func composable(n *dom.Node) bool {
	if n == nil || !n.IsConnected() {
		return false
	}
	if isTextControl(n) {
		return !n.IsReadOnly() && !n.IsDisabled()
	}
	return n.IsContentEditable()
}

func (p *Page) handleComposition(e platform.CompositionEvent) {
	im := &p.plat.ime
	switch e.Kind {
	case platform.CompositionStart:
		if im.endPending {
			p.finishComposition("")
		}
		if !im.active {
			p.startComposition()
		}
	case platform.CompositionUpdate:
		if im.endPending {
			p.finishComposition("")
		}
		if !im.active && !p.startComposition() {
			return
		}
		ds := im.ds
		if ds.unloaded || ds.doc.Focused() != im.target {
			p.finishComposition("")
			return
		}
		t := e.Text
		if len(t) > maxPreeditBytes {
			t = t[:maxPreeditBytes]
		}
		if !utf8.ValidString(t) {
			t = string([]rune(t))
		}
		cur := e.Cursor
		if cur < 0 || cur > len(t) {
			cur = len(t)
		}
		for cur > 0 && cur < len(t) && !utf8.RuneStart(t[cur]) {
			cur--
		}
		ds.in.blinkStart = time.Now()
		p.dirty = true
		if im.inValue {
			ds.fireComposition(im.target, "compositionupdate", t)
			if im.active && im.ds == ds && ds.doc.Focused() == im.target {
				ds.compositionPlace(im, t, cur)
			}
			return
		}
		data := t
		if p.ceRegionBefore(ds, t) { // textinput_ce.go: a setComposingRegion
			t, cur = "", 0 // its own text: already in the document
		}
		if !im.active || im.ds != ds {
			return // script ended the composition
		}
		im.text, im.cursor = t, cur
		ds.fireComposition(im.target, "compositionupdate", data)
	case platform.CompositionEnd:
		if !im.active {
			if im.kept {
				im.kept = false
				p.dropCommitSoon()
			}
			return
		}
		im.active = false
		im.text, im.cursor = "", 0
		im.endPending = true
		p.dirty = true
		im.seq++
		seq := im.seq
		time.AfterFunc(compositionGrace, func() {
			p.post("user-interaction", func() {
				if im.seq == seq && im.endPending {
					p.finishComposition("")
				}
			})
		})
	}
}

// startComposition begins a composition in the focused editable element
// of the keyboard-focused document; false if there is none.
func (p *Page) startComposition() bool {
	ds := p.keyTarget()
	if ds == nil || ds.unloaded {
		return false
	}
	f := ds.doc.Focused()
	if !composable(f) {
		return false
	}
	im := &p.plat.ime
	*im = imeState{ds: ds, target: f, active: true, seq: im.seq + 1}
	data := ""
	if f == ds.in.editNode && isTextControl(f) {
		r := ds.syncEdit(f)
		s0, s1 := ds.in.selection()
		if s0 < s1 {
			data = string(r[s0:s1])
		}
		im.inValue, im.start, im.sel = true, s0, s1-s0
	}
	ds.fireComposition(f, "compositionstart", data)
	return true
}

// dropCommitSoon drops the input method's commit of a composition kept in
// its field if it comes within the grace delay.
func (p *Page) dropCommitSoon() {
	im := &p.plat.ime
	im.dropCommit = true
	im.seq++
	seq := im.seq
	time.AfterFunc(compositionGrace, func() {
		p.post("user-interaction", func() {
			if im.seq == seq {
				im.dropCommit = false
			}
		})
	})
}

// confirmComposition ends the composition in text field f of ds keeping
// its text, before the focus leaves f (Chromium fires compositionend
// before blur).
func (p *Page) confirmComposition(ds *docState, f *dom.Node) {
	im := &p.plat.ime
	if !im.active && !im.endPending || im.ds != ds || im.target != f || !im.inValue {
		return
	}
	committed, active, pending := im.placed, im.active, im.endPending
	seq := im.seq
	*im = imeState{seq: seq + 1, kept: active}
	if pending {
		p.dropCommitSoon()
	}
	p.dirty = true
	ds.fireComposition(f, "compositionend", committed)
}

// finishComposition fires compositionend with the committed text and
// resets the composition state. A text field composition ended without a commit is removed while the
// field keeps the focus (cancelled), and kept (with its text as the
// data) when the focus moved.
func (p *Page) finishComposition(committed string) {
	im := &p.plat.ime
	ds, target := im.ds, im.target
	kept := false
	if committed == "" && im.inValue && im.placed != "" && ds != nil && !ds.unloaded && target != nil && target.IsConnected() {
		if ds.doc.Focused() == target && target == ds.in.editNode {
			im.inCommit = true
			ds.compositionReplace(im, "", 0, "deleteCompositionText")
			im.inCommit = false
		} else {
			committed = im.placed
			// the input method has not ended it yet: drop its end and
			// commit when they come
			kept = im.active
		}
	}
	seq := im.seq
	*im = imeState{seq: seq + 1, kept: kept}
	p.dirty = true
	if ds != nil && !ds.unloaded && target != nil && target.IsConnected() {
		ds.fireComposition(target, "compositionend", committed)
	}
}

// imeKey handles the KeyEvent pair carrying text committed by the input
// method; true consumes the event. KeyEvents during a composition
// ("Process") go to the page as usual (keyEvent marks them isComposing).
func (p *Page) imeKey(e platform.KeyEvent) bool {
	im := &p.plat.ime
	if !e.Down {
		if im.swallowUp != "" && e.Key == im.swallowUp {
			im.swallowUp = ""
			return true
		}
		return false
	}
	if im.dropCommit && e.Text != "" && e.Key == e.Text && e.Code == "" && e.Keycode == 0 {
		// the commit of a composition already kept in its field
		im.dropCommit = false
		im.swallowUp = e.Key
		return true
	}
	if !im.endPending && isBareCommit(e) {
		// text committed without a composition (dictation, character
		// viewer, Input.insertText): beforeinput/input only, no key events
		ds := p.keyTarget()
		if ds == nil || ds.unloaded {
			return false
		}
		f := ds.doc.Focused()
		if !ds.insertCommitted(f, e.Text) {
			return false
		}
		p.plat.activation = time.Now()
		im.swallowUp = e.Key
		return true
	}
	if !im.endPending || e.Text == "" {
		return false
	}
	ds, f := im.ds, im.target
	committed := e.Text
	if ds == nil || ds.unloaded || f == nil || ds.doc.Focused() != f {
		kept := im.inValue && im.placed != ""
		p.finishComposition("")
		if kept { // the preedit stayed in the field the focus left
			im.swallowUp = e.Key
			return true
		}
		return false
	}
	if f == ds.in.editNode && isTextControl(f) {
		im.endPending = false
		if im.inValue && committed != im.placed {
			ds.fireComposition(f, "compositionupdate", committed) // as Chromium
		}
		if ds.unloaded || ds.doc.Focused() != f {
			p.finishComposition("")
			im.swallowUp = e.Key
			return true
		}
		im.inCommit = true
		if im.inValue {
			ds.compositionReplace(im, committed, len(committed), "insertCompositionText")
		} else {
			r := ds.syncEdit(f)
			s0, s1 := ds.in.selection()
			ds.edit(f, r, committed, "insertCompositionText", s0, s1)
		}
		im.inCommit = false
		p.finishComposition(committed)
		im.swallowUp = e.Key
		return true
	}
	if h := ds.ceKeyHost(f); h != nil {
		same := p.ceRegionBefore(ds, committed) // textinput_ce.go: a setComposingRegion
		im.endPending = false
		if !same {
			im.inCommit = true
			ds.ceInsertText(h, committed, "insertCompositionText")
			im.inCommit = false
		}
		p.finishComposition(committed)
		im.swallowUp = e.Key
		return true
	}
	p.finishComposition(committed)
	return false
}

// isBareCommit reports whether a key press is the KeyEvent form of text
// committed by an input method or the platform text system (Key == Text,
// no physical key) rather than a typed key: only multi-character commits
// qualify, a single character is indistinguishable from a synthetic key
// press and is delivered as one.
func isBareCommit(e platform.KeyEvent) bool {
	return e.Down && e.Code == "" && e.Keycode == 0 && e.Text != "" && e.Key == e.Text &&
		utf8.RuneCountInString(e.Text) > 1 && !e.Mods.Ctrl() && !e.Mods.Alt() && !e.Mods.Meta()
}

// insertCommitted inserts committed text at the caret of the focused
// editable element f as insertText; false if f is not editable.
func (ds *docState) insertCommitted(f *dom.Node, s string) bool {
	if f == nil || !f.IsConnected() {
		return false
	}
	if f == ds.in.editNode && isTextControl(f) {
		r := ds.syncEdit(f)
		s0, s1 := ds.in.selection()
		ds.edit(f, r, s, "insertText", s0, s1)
		return true
	}
	if h := ds.ceKeyHost(f); h != nil {
		ds.ceInsertText(h, s, "insertText")
		return true
	}
	return false
}

// compositionPlace puts the preedit t (caret at byte offset cur) into
// the composed range of the text field.
func (ds *docState) compositionPlace(im *imeState, t string, cur int) {
	ds.compositionReplace(im, t, cur, "insertCompositionText")
}

// compositionReplace replaces the composed range of im's text field with
// t (caret at byte offset cur of t), firing beforeinput (not cancelable
// during a composition, as in Chromium) and input with inputType.
func (ds *docState) compositionReplace(im *imeState, t string, cur int, inputType string) {
	f := im.target
	in := &ds.in
	if f == nil || !f.IsConnected() || f != in.editNode || f.IsReadOnly() || f.IsDisabled() {
		return
	}
	if cur < 0 || cur > len(t) {
		cur = len(t)
	}
	pre := t[:cur]
	if !f.IsHTMLElement("textarea") {
		t, pre = strings.Map(dropNewline, t), strings.Map(dropNewline, pre)
	}
	hasData := inputType != "deleteCompositionText"
	r := ds.syncEdit(f)
	s, e := compositionRange(im, in, r)
	bi := dom.NewEvent("beforeinput", true, false)
	bi.Interface = "InputEvent"
	bi.Composed = true
	bi.Detail = &InputDetail{InputType: inputType, Data: t, HasData: hasData, IsComposing: true}
	ds.dispatch(f, bi)
	if !ds.current() || !f.IsConnected() || f != in.editNode {
		return
	}
	r = ds.syncEdit(f) // a listener may have changed the value
	s, e = compositionRange(im, in, r)
	nv := string(r[:s]) + t + string(r[e:])
	f.SetEditText(nv)
	nv = f.EditText()
	if in.execCmd == 0 && nv != string(r) {
		ds.userEdited = true
	}
	ds.afTyped(f, string(r), nv)                          // password manager: what the user typed (autofill.go)
	ds.tcRecord(f, r, nv, in.anchor, in.caret, inputType) // editundo.go
	in.editValue = nv
	rv := []rune(nv)
	s = min(s, len(rv))
	n := min(utf8.RuneCountInString(t), len(rv)-s)
	im.start, im.n, im.sel, im.placed = s, n, 0, string(rv[s:s+n])
	in.caret = s + min(utf8.RuneCountInString(pre), n)
	in.anchor = in.caret
	in.blinkStart = time.Now()
	ds.p.dirty = true
	ie := dom.NewEvent("input", true, false)
	ie.Interface = "InputEvent"
	ie.Composed = true
	ie.Detail = &InputDetail{InputType: inputType, Data: t, HasData: hasData && t != "", IsComposing: true} // data null when emptied (Chromium)
	ds.dispatch(f, ie)
	if ds.current() {
		ds.afEdited(f) // password manager: provisional login (autofill.go)
		ds.revealFieldCaret(f)
	}
}

// compositionRange returns the composed range of the field value r: the
// range holding the placed preedit (at first the selection), or the
// selection when the value changed under the composition (a script).
func compositionRange(im *imeState, in *inputState, r []rune) (int, int) {
	s, e := im.start, im.start+im.n+im.sel
	if s < 0 || e > len(r) || string(r[s:s+im.n]) != im.placed {
		return in.selection()
	}
	return s, e
}

func dropNewline(c rune) rune {
	if c == '\n' || c == '\r' {
		return -1
	}
	return c
}

func (ds *docState) fireComposition(target *dom.Node, typ, data string) {
	ev := dom.NewEvent(typ, true, true) // all three cancelable in Chromium (UI Events: only compositionstart)
	ev.Interface = "CompositionEvent"
	ev.Composed = true
	ev.Detail = &CompositionDetail{Data: data}
	ds.dispatch(target, ev)
}

// composing reports whether input events of ds are part of a composition
// commit (InputEvent.isComposing).
func (ds *docState) composing() bool {
	im := &ds.p.plat.ime
	return im.ds == ds && (im.inCommit || im.active)
}

// paintPreedit paints the composition text of field n at the caret
// (underlined, over the field background) with its own caret; false when
// n has no composition (the caller paints the normal caret).
func (ds *docState) paintPreedit(c *gfx.Canvas, n *dom.Node, g fieldGeom, r []rune) bool {
	im := &ds.p.plat.ime
	if im.inValue && im.active && im.ds == ds && im.target == n && im.n > 0 && im.start+im.n <= len(r) {
		// the preedit is in the value: underline the composed range
		// (one line), the caller paints the caret
		a := ds.caretRect(n, g, r, im.start)
		b := ds.caretRect(n, g, r, im.start+im.n)
		if a.Min.Y == b.Min.Y && b.Min.X != a.Min.X {
			col := gfx.SolidRGBA(0, 0, 0, 255)
			if cs := g.cs; cs != nil {
				col = gfx.SolidRGBA(cs.Color.R, cs.Color.G, cs.Color.B, 255)
			}
			th := max(1, 1/ds.p.dpr)
			uy := min(a.Min.Y+g.asc+max(1.5, g.desc/2), a.Max.Y-th)
			c.FillRect(geom.Rect{Min: geom.Pt(min(a.Min.X, b.Min.X), uy), Max: geom.Pt(max(a.Min.X, b.Min.X), uy+th)}, col)
		}
		return false
	}
	if !im.active || im.ds != ds || im.target != n || im.text == "" || g.face == nil {
		return false
	}
	s0, _ := ds.in.selection()
	cr := ds.caretRect(n, g, r, s0)
	w := g.measure(im.text)
	x, top, bottom := cr.Min.X, cr.Min.Y, cr.Max.Y
	bg := gfx.SolidRGBA(255, 255, 255, 255)
	fg := gfx.SolidRGBA(0, 0, 0, 255)
	if cs := g.cs; cs != nil {
		if b := cs.BackgroundColor; b.A == 255 {
			bg = gfx.SolidRGBA(b.R, b.G, b.B, 255)
		}
		fg = gfx.SolidRGBA(cs.Color.R, cs.Color.G, cs.Color.B, 255)
	}
	c.FillRect(geom.Rect{Min: geom.Pt(x, top), Max: geom.Pt(x+w+1, bottom)}, bg)
	base := top + g.asc
	text.DrawText(c, text.Shape(g.face, g.size, im.text, g.opts), geom.Pt(x, base), fg)
	th := max(1, 1/ds.p.dpr)
	uy := base + max(1.5, g.desc/2)
	if uy+th > bottom+1 {
		uy = bottom - th
	}
	c.FillRect(geom.Rect{Min: geom.Pt(x, uy), Max: geom.Pt(x+w, uy+th)}, fg)
	if ds.in.winFocused && ds.in.blinkPhase() == 0 {
		cx := x + g.measure(im.text[:im.cursor])
		c.FillRect(geom.Rect{Min: geom.Pt(cx, top), Max: geom.Pt(cx+th, bottom)}, fg)
	}
	return true
}
