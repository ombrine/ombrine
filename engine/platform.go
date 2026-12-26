package engine

import (
	"image"
	"math"
	"time"

	"browser/css"
	"browser/dom"
	"browser/platform"
)

// Platform integration: IME composition (ime.go), the Fullscreen API
// (fullscreen.go), the PRIMARY selection (primary.go), favicons
// (favicon.go) and caret reporting for input-method placement. The
// page-level state lives in Page.plat; the hooks are called from
// handleInput (platInputPre/platInputPost) and after every rendering step
// (afterRender).

// transientActivation is how long a user gesture allows gated APIs
// (requestFullscreen), like Chrome's transient user activation.
const transientActivation = 5 * time.Second

type pagePlat struct {
	activation time.Time // last trusted mouse/key press (user activation)
	// inputSeq counts platform input events; actSeq is the one that last
	// notified user activation (activation.go: one notification per
	// input event)
	inputSeq, actSeq uint64

	ime imeState

	keymap int // editing key bindings: keymapOS, keymapMac, keymapPC (editkeys.go)

	// caret reporting (OnCaretRect), deduplicated
	caretKnown bool
	caretOK    bool
	caretRect  image.Rectangle
	ti         textInputTrack // OnTextInputState (textinput.go)

	// fullscreen
	fsEl       *dom.Node
	fsDoc      *docState
	fsOverDoc  *docState // document whose resolver carries the fullscreen override
	fsPrev     func(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle
	fsEscapeUp bool // swallow the release of the Escape that left fullscreen

	// favicon
	favDoc  *docState
	favVer  uint64
	favURL  string
	favSeq  int
	favSent bool // a non-nil icon was delivered for favDoc

	// PRIMARY selection
	prim     primaryWriter
	primLast string // last text written by this page
	primDown string // selection text when the left button went down
	middle   *middlePaste
}

// platInputPre runs before an input event is dispatched; true consumes
// the event.
func (p *Page) platInputPre(ev platform.Event) bool {
	st := &p.plat
	st.inputSeq++
	switch e := ev.(type) {
	case platform.CompositionEvent:
		p.handleComposition(e)
		return true
	case platform.TextEditEvent:
		p.handleTextEdit(e) // textinput.go
		return true
	case platform.LoginFillEvent:
		p.handleLoginFill(e) // textinput_login.go
		return true
	case platform.KeyEvent:
		if e.Login != 0 && !p.loginTextFits(e.Login) { // textinput_login.go
			return true
		}
		if !e.Down && e.Key == "Escape" && st.fsEscapeUp {
			st.fsEscapeUp = false
			return true
		}
		if p.imeKey(e) {
			return true
		}
		if e.Down && !isModifierKey(e.Key) {
			st.activation = time.Now()
		}
		if e.Down && e.Key == "Escape" && st.fsEl != nil {
			// Escape leaves element fullscreen and is not delivered to
			// the page (as in browsers)
			p.exitFullscreen(true)
			p.noteUserFullscreenExit()
			st.fsEscapeUp = true
			return true
		}
	case platform.MouseEvent:
		if e.Kind != platform.MouseDown {
			break
		}
		st.activation = time.Now()
		switch e.Button {
		case platform.ButtonLeft:
			if p.cfg.Primary != nil {
				st.primDown = p.selectionText()
			}
		case platform.ButtonMiddle:
			st.middle = p.middlePasteTarget(e)
		}
	}
	return false
}

// platInputPost runs after an input event was handled.
func (p *Page) platInputPost(ev platform.Event) {
	st := &p.plat
	switch e := ev.(type) {
	case platform.MouseEvent:
		switch {
		case e.Kind == platform.MouseUp && e.Button == platform.ButtonLeft && p.cfg.Primary != nil:
			s := p.selectionText()
			clicks := 0
			if kd := p.keyTarget(); kd != nil {
				clicks = kd.in.clickCount
			}
			if s != "" && (s != st.primDown || clicks >= 2) {
				p.writePrimary(s)
			}
		case e.Kind == platform.MouseDown && e.Button == platform.ButtonMiddle:
			mp := st.middle
			st.middle = nil
			if mp != nil {
				p.middlePaste(mp)
			}
		}
	case platform.KeyEvent:
		if e.Down && p.cfg.Primary != nil && (e.Mods.Shift() || p.accel(e.Mods) && (e.Key == "a" || e.Key == "A")) {
			if s := p.selectionText(); s != "" && s != st.primLast {
				p.writePrimary(s)
			}
		}
	}
}

func isModifierKey(k string) bool {
	switch k {
	case "Shift", "Control", "Alt", "AltGraph", "Meta", "CapsLock", "NumLock", "Super", "Hyper", "Fn", "Process", "Dead", "Compose":
		return true
	}
	return false
}

// afterRender runs after every rendering step: it keeps fullscreen and
// composition state consistent with the DOM, reports the caret rectangle
// and looks for a favicon.
func (p *Page) afterRender() {
	st := &p.plat
	if el := st.fsEl; el != nil {
		if d := st.fsDoc; d == nil || d.unloaded || d != p.cur || !el.IsConnected() || el.OwnerDocument != d.doc {
			p.exitFullscreen(true)
		}
	}
	if im := &st.ime; im.active {
		if d := im.ds; d == nil || d.unloaded || d.doc.Focused() != im.target || !im.target.IsConnected() {
			p.finishComposition("")
		}
	}
	p.reportTextInput() // textinput.go
	p.reportCaret()
	p.touchAfterRender() // touchsel.go: touch selection, overlay scroll indicators
	p.checkFavicon()
	p.a11yStep() // a11y.go
}

// reportCaret calls OnCaretRect when the caret rectangle of the focused
// editable element changed.
func (p *Page) reportCaret() {
	if p.cfg.OnCaretRect == nil {
		return
	}
	st := &p.plat
	if p.hidden {
		st.caretKnown = false // report afresh when shown again
		return
	}
	r, ok := p.caretDeviceRect()
	if st.caretKnown && ok == st.caretOK && (!ok || r == st.caretRect) {
		return
	}
	st.caretKnown, st.caretOK, st.caretRect = true, ok, r
	if !ok {
		r = image.Rectangle{}
	}
	p.cfg.OnCaretRect(r, ok)
}

// caretDeviceRect returns the caret of the focused editable element of
// the keyboard-focused document in device pixels of the page viewport.
func (p *Page) caretDeviceRect() (image.Rectangle, bool) {
	kd := p.keyTarget()
	if kd == nil || kd.unloaded {
		return image.Rectangle{}, false
	}
	f := kd.doc.Focused()
	if f == nil || !f.IsConnected() {
		return image.Rectangle{}, false
	}
	var rect struct{ x0, y0, x1, y1 float64 }
	switch {
	case f == kd.in.editNode && isTextControl(f):
		g, ok := kd.fieldGeometry(f)
		if !ok {
			return image.Rectangle{}, false
		}
		r := kd.syncEdit(f)
		idx := kd.in.caret
		dx := 0.0
		if im := &p.plat.ime; im.active && im.ds == kd && im.target == f {
			idx, _ = kd.in.selection()
			dx = g.measure(im.text[:im.cursor])
		}
		cr := kd.caretRect(f, g, r, idx)
		rect.x0, rect.y0, rect.x1, rect.y1 = cr.Min.X+dx, cr.Min.Y, cr.Max.X+dx, cr.Max.Y
	case f.IsContentEditable():
		t := kd.layoutTree()
		if t == nil {
			return image.Rectangle{}, false
		}
		bb, ok := t.BorderBox(f)
		if !ok {
			return image.Rectangle{}, false
		}
		h := bb.H()
		if cs := kd.res.Style(f); cs != nil && cs.FontSize > 0 {
			h = math.Min(h, cs.FontSize*1.25)
		}
		// TODO: contenteditable has no caret; use the element's top-left
		rect.x0, rect.y0, rect.x1, rect.y1 = bb.Min.X, bb.Min.Y, bb.Min.X+1, bb.Min.Y+h
	default:
		return image.Rectangle{}, false
	}
	// document → viewport of kd → viewport of each ancestor
	ox, oy := -kd.scrollX, -kd.scrollY
	for d := kd; d.parent != nil; d = d.parent {
		cr, ok := d.parent.frameContentRect(d.frameEl)
		if !ok {
			return image.Rectangle{}, false
		}
		ox += cr.Min.X - d.parent.scrollX
		oy += cr.Min.Y - d.parent.scrollY
	}
	dpr := p.dpr
	out := image.Rect(
		int(math.Floor((rect.x0+ox)*dpr)), int(math.Floor((rect.y0+oy)*dpr)),
		int(math.Ceil((rect.x1+ox)*dpr)), int(math.Ceil((rect.y1+oy)*dpr)))
	if out.Dx() < 1 {
		out.Max.X = out.Min.X + 1
	}
	if out.Dy() < 1 {
		out.Max.Y = out.Min.Y + 1
	}
	return out, true
}
