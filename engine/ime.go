package engine

import (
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
// compositionend at the focused editable element. The preedit is painted
// inline at the caret of a text field (paintPreedit) and never enters the
// field's value: the committed text arrives right after CompositionEnd as
// an ordinary KeyEvent pair, which is inserted as "insertCompositionText"
// (input events with isComposing) before compositionend fires with the
// committed data. If no committed key follows, compositionend fires with
// empty data after a short delay.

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
		im.text, im.cursor = t, cur
		ds.in.blinkStart = time.Now()
		p.dirty = true
		ds.fireComposition(im.target, "compositionupdate", t)
	case platform.CompositionEnd:
		if !im.active {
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
		if s0, s1 := ds.in.selection(); s0 < s1 {
			data = string(r[s0:s1])
		}
	}
	ds.fireComposition(f, "compositionstart", data)
	return true
}

// finishComposition fires compositionend with the committed text and
// resets the composition state.
func (p *Page) finishComposition(committed string) {
	im := &p.plat.ime
	ds, target := im.ds, im.target
	seq := im.seq
	*im = imeState{seq: seq + 1}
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
		p.finishComposition("")
		return false
	}
	if f == ds.in.editNode && isTextControl(f) {
		r := ds.syncEdit(f)
		s0, s1 := ds.in.selection()
		im.endPending = false
		im.inCommit = true
		ds.edit(f, r, committed, "insertCompositionText", s0, s1)
		im.inCommit = false
		p.finishComposition(committed)
		im.swallowUp = e.Key
		return true
	}
	if h := ds.ceKeyHost(f); h != nil {
		im.endPending = false
		im.inCommit = true
		ds.ceInsertText(h, committed, "insertCompositionText")
		im.inCommit = false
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

func (ds *docState) fireComposition(target *dom.Node, typ, data string) {
	ev := dom.NewEvent(typ, true, typ == "compositionstart")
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
