package ui

import (
	"image"
	"math"

	"browser/internal/geom"
	"browser/platform"
)

// Soft keyboards for the path field of the browser's own file dialog
// (downloads.go saveDialog: "Save file", "Save page as", choosing files
// to upload; the only file dialog where the platform has none, as on
// Android).
//
// The field is described to the keyboard like the chrome's fields
// (phone_chrome.go): a file path layout (no autocorrect), Done, the text
// with the selection and the composition. The composition is edited in
// the field itself: it replaces the selection, each update replaces it,
// and at its end it is taken out again, as the committed text follows
// as a KeyEvent that saveDialogKey inserts. setSelection,
// setComposingRegion and deleteSurroundingText apply to the field.
//
// The field is described from the first event after it takes the
// dialog's keyboard focus; the keyboard shows on a tap on the field (the
// platform shows it only right after a tap), so the dialog opens with
// its listing in view.

// saveIME is the dialog field described to the soft keyboard
// (phoneUI.sv).
type saveIME struct {
	d      *saveDialog // the dialog (nil: none)
	sent   bool
	last   platform.TextInputState
	c0, c1 int // the composition in d.field (runes); c0 < 0: none
}

// saveFieldFocus returns the dialog whose path field has the keyboard
// focus, and the field's rectangle (chrome px).
func (b *Browser) saveFieldFocus() (*saveDialog, geom.Rect, bool) {
	d := b.dl.save
	if d == nil || d.kf != "" {
		return nil, geom.Rect{}, false
	}
	return d, b.saveLayout().field, true
}

// saveIMEState returns the soft keyboard state of dialog d, reset when
// it belongs to another dialog or the field changed under the
// composition.
func (b *Browser) saveIMEState(d *saveDialog) *saveIME {
	st := &b.ph.sv
	if st.d != d {
		*st = saveIME{d: d, c0: -1, c1: -1}
	}
	if st.c0 >= 0 && (st.c0 > st.c1 || st.c1 > len(d.field)) {
		st.c0, st.c1 = -1, -1
	}
	return st
}

// saveIMESync follows the field's keyboard focus after each event
// (Browser.handle): it describes the field while it has the focus, and
// hands the keyboard back to the page (or closes it) when it loses it.
func (b *Browser) saveIMESync(ev platform.Event) {
	if _, ok := b.textInput.(platform.TextInputStater); !ok {
		return
	}
	d, fr, ok := b.saveFieldFocus()
	if !ok {
		if b.ph.sv.d != nil {
			b.ph.sv = saveIME{}
			b.updateTextInputRect() // the page's field, or none: the keyboard closes
		}
		return
	}
	st := b.saveIMEState(d)
	switch e := ev.(type) {
	case platform.KeyEvent:
		st.c0, st.c1 = -1, -1 // a key edits the field as it is
	case platform.TouchEvent:
		if e.Phase == platform.TouchEnd && e.Changed >= 0 && e.Changed < len(e.Points) {
			p := e.Points[e.Changed]
			if fr.Inset(-10, -10, -10, -10).Contains(geom.Pt(p.X/b.scale, p.Y/b.scale)) {
				st.sent = false // a tap on the field: show the keyboard again
			}
		}
	}
	b.updateTextInputRect() // saveFieldInput
}

// saveFieldInput describes the dialog's focused path field to a soft
// keyboard (updateTextInputRect); false when it has not the focus.
func (b *Browser) saveFieldInput() bool {
	ts, ok := b.textInput.(platform.TextInputStater)
	if !ok {
		return false
	}
	d, fr, ok := b.saveFieldFocus()
	if !ok {
		return false
	}
	st := b.saveIMEState(d)
	s := b.saveFieldState(d, fr, st)
	if st.sent && s == st.last {
		return true
	}
	st.last, st.sent = s, true
	ts.SetTextInputState(s)
	return true
}

// saveFieldState is the TextInputState of the field: its text, the
// selection, the composition (UTF-16 offsets) and the caret rectangle
// (window device px), as paintSaveDialog lays it out.
func (b *Browser) saveFieldState(d *saveDialog, fr geom.Rect, st *saveIME) platform.TextInputState {
	c := min(max(d.caret, 0), len(d.field))
	cx := b.painter(nil).measure(string(d.field[:c]))
	x := fr.Min.X + 8 + math.Min(cx, fr.W()-20)
	s := platform.TextInputState{
		Kind:       platform.TextInputURL, // a path: no autocorrect, a "/" key
		Action:     platform.ActionDone,
		NoLearning: b.privateWindow() || b.cfg.Private,
		Rect:       image.Rect(int(x*b.scale), int((fr.Min.Y+6)*b.scale), int(x*b.scale)+1, int(math.Ceil((fr.Max.Y-6)*b.scale))),
		Text:       string(d.field),
		CompStart:  -1,
		CompEnd:    -1,
	}
	s0, s1 := d.sel()
	s.SelStart, s.SelEnd = addrUTF16(d.field[:s0]), addrUTF16(d.field[:s1])
	if st.c0 >= 0 {
		s.CompStart, s.CompEnd = addrUTF16(d.field[:st.c0]), addrUTF16(d.field[:st.c1])
	}
	if len(s.Text) > platform.MaxTextInputText {
		s.Text = "" // offsets still right
		s.TextStart = s.SelStart
	}
	return s
}

// saveSplice puts ins in place of field[i:j] (a new slice).
func saveSplice(field []rune, i, j int, ins []rune) []rune {
	return append(append(append(make([]rune, 0, len(field)-(j-i)+len(ins)), field[:i]...), ins...), field[j:]...)
}

// saveFieldComposition edits a soft keyboard's composition in the
// dialog's focused path field. True if consumed.
func (b *Browser) saveFieldComposition(e platform.CompositionEvent) bool {
	if _, ok := b.textInput.(platform.TextInputStater); !ok {
		return false
	}
	d, _, ok := b.saveFieldFocus()
	if !ok {
		return false
	}
	st := b.saveIMEState(d)
	switch e.Kind {
	case platform.CompositionStart, platform.CompositionUpdate:
		t := []rune(cleanDialogText(e.Text, true))
		if st.c0 < 0 {
			if len(t) == 0 {
				return true
			}
			s0, s1 := d.sel() // typing replaces the selection
			d.field = saveSplice(d.field, s0, s1, nil)
			st.c0, st.c1 = s0, s0
		}
		if len(d.field)-(st.c1-st.c0)+len(t) > 4096 {
			return true
		}
		d.field = saveSplice(d.field, st.c0, st.c1, t)
		st.c1 = st.c0 + len(t)
		d.caret, d.anchor = st.c1, st.c1
	default: // the end: the committed text follows as a KeyEvent
		if st.c0 >= 0 {
			d.field = saveSplice(d.field, st.c0, st.c1, nil)
			d.caret, d.anchor = st.c0, st.c0
			st.c0, st.c1 = -1, -1
		}
	}
	d.err, d.replace = "", ""
	b.dl.dirty = true
	b.updateTextInputRect()
	return true
}

// saveFieldTextEdit applies a soft keyboard's direct edit to the
// dialog's focused path field (offsets: UTF-16 units of the field, as
// saveFieldState reports them). True if consumed.
func (b *Browser) saveFieldTextEdit(e platform.TextEditEvent) bool {
	if _, ok := b.textInput.(platform.TextInputStater); !ok {
		return false
	}
	d, _, ok := b.saveFieldFocus()
	if !ok {
		return false
	}
	st := b.saveIMEState(d)
	at := func(u int) int { return addrRuneAt(d.field, u) }
	switch e.Kind {
	case platform.TextEditSelect:
		st.c0, st.c1 = -1, -1
		d.anchor, d.caret = at(e.Start), at(e.End)
	case platform.TextEditComposeRegion:
		s, t := at(e.Start), at(e.End)
		if s > t {
			s, t = t, s
		}
		if s == t || st.c0 >= 0 {
			return true
		}
		st.c0, st.c1 = s, t // the next update replaces it
	case platform.TextEditDelete:
		st.c0, st.c1 = -1, -1
		s0, s1 := d.sel()
		end := at(addrUTF16(d.field[:s1]) + max(0, min(e.After, 2*len(d.field))))
		start := at(max(0, addrUTF16(d.field[:s0])-max(0, e.Before)))
		if start == s0 && end == s1 {
			return true
		}
		d.field = saveSplice(saveSplice(d.field, s1, end, nil), start, s0, nil)
		d.anchor, d.caret = start, start+(s1-s0)
		d.err, d.replace = "", ""
		d.refreshList()
	default:
		return true // Next/Previous: the field's key is Done
	}
	b.dl.dirty = true
	b.updateTextInputRect()
	return true
}
