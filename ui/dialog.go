package ui

import (
	"strings"
	"time"
	"unicode"

	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// JavaScript dialogs (alert, confirm, prompt).
//
// The engine calls Config.OnJSDialog on the page's event loop, which
// stays blocked until the user answers (as in browsers). The dialog is a
// tab-modal overlay drawn over the page area: it belongs to its tab
// (switching tabs keeps it), page input is not delivered while it is
// open, and the browser chrome keeps working. Closing the tab, or a
// navigation the user starts in it (address bar, Back/Forward, Reload,
// Stop), dismisses it with Abort: the engine terminates the script and
// suppresses its further dialogs, so a page cannot hold the tab with a
// dialog loop. From the second dialog of a page on, the dialog offers
// "Prevent this page from creating additional dialogs". The title names
// the page's host ("<host> says"); the message is page text, shown with
// control and bidi formatting characters removed.

type dialogState struct {
	req      engine.DialogRequest
	reply    chan engine.DialogResult // buffered: the answer is sent once
	title    string
	input    []rune // prompt text
	caret    int
	suppress bool
	focus    string // keyboard-focused control: "input", "check", "cancel", "ok"
	pressed  string // control under a pressed mouse button

	// Browser dialogs (a11yprefs.go: caret browsing) reuse the dialog:
	// their own checkbox and OK labels, and onAnswer instead of a page
	// waiting on reply.
	checkText string // "" = dialogCheckText
	okText    string // "" = "OK"
	onAnswer  func(engine.DialogResult)

	// auth: an HTTP authentication prompt (authdialog.go). Prompts do not
	// block the page's event loop: they wait in next, the queue behind
	// the shown dialog, and give the slot to a JavaScript dialog.
	auth *authDlg
	next *dialogState
	// pk: a passkey prompt (passkey.go), drawn and handled there.
	pk *pkDlg
}

// maxQueuedDialogs bounds the prompts waiting behind a tab's dialog
// (engine/httpauth.go already limits each page to a few).
const maxQueuedDialogs = 8

const (
	dialogW        = 460.0
	dialogMaxLines = 12
	dialogMaxRunes = 2000
	dialogInputMax = 4096
	dialogLineH    = 18.0
	dialogPad      = 20.0
	dialogBtnW     = 80.0
	dialogBtnH     = 30.0
)

// dialogHandler returns the Config.OnJSDialog callback of tab t. It runs
// on the page goroutine: it hands the dialog to the UI goroutine and waits
// for the answer or for the page to close.
func (b *Browser) dialogHandler(t *tab) func(engine.DialogRequest) engine.DialogResult {
	return func(req engine.DialogRequest) engine.DialogResult {
		d := &dialogState{req: req, reply: make(chan engine.DialogResult, 1)}
		d.title = i18n.T("dialog.page_says", "This page says")
		if o := noticeHost(req.Origin); o != "" {
			d.title = i18n.T("dialog.site_says", "{site} says", "site", o)
		}
		if req.Kind == "beforeunload" {
			unloadDialog(d) // beforeunload.go: "Leave site?"
		}
		if req.Kind == "prompt" {
			d.input = []rune(cleanDialogText(req.Default, true))
			if len(d.input) > dialogInputMax {
				d.input = d.input[:dialogInputMax]
			}
			d.caret = len(d.input)
		}
		h := t.owner() // the window that shows the tab now (windows.go)
		select {
		case h.ui <- func() { h.showDialog(t, d) }: // never dropped (b.post may drop)
		case <-req.Closed:
			return engine.DialogResult{Abort: true}
		}
		select {
		case r := <-d.reply:
			return r
		case <-req.Closed:
			return engine.DialogResult{Abort: true}
		}
	}
}

func (b *Browser) showDialog(t *tab, d *dialogState) {
	if !b.hasTab(t) {
		for ; d != nil; d = d.next {
			d.reply <- engine.DialogResult{Abort: true}
			if d.onAnswer != nil {
				d.onAnswer(engine.DialogResult{Abort: true})
			}
		}
		return
	}
	if cur := t.dialog; cur != nil {
		switch {
		case d.auth != nil, d.pk != nil, cur.pk != nil:
			// a sign-in or passkey prompt waits its turn (authdialog.go,
			// passkey.go); so does a page's alert/confirm/prompt behind
			// a passkey prompt: the page must never replace (or abort)
			// the browser's prompt with its own dialog
			q, n := cur, 1
			for q.next != nil {
				q, n = q.next, n+1
			}
			if n > maxQueuedDialogs {
				d.reply <- engine.DialogResult{Abort: true}
				if d.onAnswer != nil { // JavaScript dialogs have none
					d.onAnswer(engine.DialogResult{Abort: true})
				}
				return
			}
			q.next = d
			return
		case cur.auth != nil:
			// a JavaScript dialog blocks its page: it goes first, the
			// prompt waits (and protects its input again when back)
			cur.auth.shown, cur.auth.frozen = time.Time{}, nil
			d.next, t.dialog = cur, nil
		default: // cannot happen (one event loop per page)
			rest := cur.next
			cur.next = nil
			b.answerDialog(t, engine.DialogResult{Abort: true})
			d.next = rest
		}
	}
	t.dialog = d
	b.showUnloadTab(t, d) // beforeunload.go: a background tab comes to the front
	if b.cur() == t {
		if (d.pk != nil || d.auth != nil) && b.fullscreen {
			b.escapeFullscreen()
		}
		b.acc.kfocus = ""
		b.dirtyCh = true
		b.dirtyPg = true
		if b.pressBtn == "page" {
			b.pressBtn = ""
		}
	}
}

// answerDialog answers t's dialog, if any.
func (b *Browser) answerDialog(t *tab, r engine.DialogResult) {
	if t == nil || t.dialog == nil {
		return
	}
	d := t.dialog
	t.dialog = nil
	d.reply <- r
	if b.cur() == t {
		b.dirtyPg = true
	}
	if d.onAnswer != nil {
		d.onAnswer(r)
	}
	if n := d.next; n != nil && t.dialog == nil {
		d.next = nil
		b.showDialog(t, n) // the next waiting prompt
	}
}

func (b *Browser) acceptDialog(t *tab) {
	d := t.dialog
	r := engine.DialogResult{OK: true, Suppress: d.suppress}
	if d.req.Kind == "prompt" {
		r.Value = string(d.input)
	}
	b.answerDialog(t, r)
}

func (b *Browser) cancelDialog(t *tab) {
	b.answerDialog(t, engine.DialogResult{Suppress: t.dialog.suppress})
}

func (d *dialogState) controls() []string {
	var out []string
	if d.req.Kind == "prompt" {
		out = append(out, "input")
	}
	if d.req.OfferSuppress {
		out = append(out, "check")
	}
	if d.req.Kind != "alert" {
		out = append(out, "cancel")
	}
	return append(out, "ok")
}

func (d *dialogState) curFocus() string {
	cs := d.controls()
	for _, c := range cs {
		if c == d.focus {
			return c
		}
	}
	if d.req.Kind == "prompt" {
		return "input"
	}
	return "ok"
}

// dialogKey handles a key while t's dialog is shown; false lets browser
// shortcuts (Ctrl+W, Ctrl+T, Ctrl+L, tab switching) through.
func (b *Browser) dialogKey(t *tab, e platform.KeyEvent) bool {
	d := t.dialog
	if d.auth != nil {
		return b.authDialogKey(t, e) // authdialog.go
	}
	if d.pk != nil {
		return b.pkDialogKey(t, e) // passkey.go
	}
	ctrl := accelMods(e.Mods)
	if !e.Down {
		return !ctrl
	}
	f := d.curFocus()
	switch {
	case e.Key == "Tab" && !ctrl && !e.Mods.Alt() && !e.Mods.Meta():
		cs := d.controls()
		i := indexOf(cs, f)
		step := 1
		if e.Mods.Shift() {
			step = -1
		}
		d.focus = cs[(i+step+len(cs))%len(cs)]
	case e.Key == "Enter":
		if f == "cancel" {
			b.cancelDialog(t)
		} else {
			b.acceptDialog(t)
		}
	case e.Key == "Escape":
		b.cancelDialog(t)
	case (e.Key == " " || e.Code == "Space") && !ctrl && !e.Mods.Alt() && f != "input":
		switch f {
		case "check":
			d.suppress = !d.suppress
		case "cancel":
			b.cancelDialog(t)
		case "ok":
			b.acceptDialog(t)
		}
	case d.req.Kind != "prompt" || f != "input":
		return false
	case e.Key == "Backspace":
		if d.caret > 0 {
			d.input = append(d.input[:d.caret-1], d.input[d.caret:]...)
			d.caret--
		}
	case e.Key == "Delete":
		if d.caret < len(d.input) {
			d.input = append(d.input[:d.caret], d.input[d.caret+1:]...)
		}
	case e.Key == "ArrowLeft":
		d.caret = max(0, d.caret-1)
	case e.Key == "ArrowRight":
		d.caret = min(len(d.input), d.caret+1)
	case e.Key == "Home":
		d.caret = 0
	case e.Key == "End":
		d.caret = len(d.input)
	case ctrl && strings.EqualFold(e.Key, "v"):
		if b.clip != nil {
			if s, err := b.clip.ReadClipboard(); err == nil {
				b.dialogInsert(d, cleanDialogText(s, true))
			}
		}
	case e.Text != "" && !ctrl && !e.Mods.Alt():
		b.dialogInsert(d, cleanDialogText(e.Text, true))
	default:
		return !ctrl
	}
	b.dirtyPg = true
	return true
}

func (b *Browser) dialogInsert(d *dialogState, s string) {
	r := []rune(s)
	if len(d.input)+len(r) > dialogInputMax {
		return
	}
	n := append(append(append([]rune{}, d.input[:d.caret]...), r...), d.input[d.caret:]...)
	d.input = n
	d.caret += len(r)
}

// dialogMouse handles a mouse event over the page area while t's dialog
// is shown (nothing reaches the page).
func (b *Browser) dialogMouse(t *tab, e platform.MouseEvent) {
	d := t.dialog
	if d.auth != nil {
		b.authDialogMouse(t, e) // authdialog.go
		return
	}
	if d.pk != nil {
		b.pkDialogMouse(t, e) // passkey.go
		return
	}
	x, y := float64(e.X)/b.scale, float64(e.Y)/b.scale
	l := b.dialogLayout(b.painter(nil), d)
	hit := ""
	pt := geom.Pt(x, y)
	switch {
	case l.ok.Contains(pt):
		hit = "ok"
	case !l.cancel.Empty() && l.cancel.Contains(pt):
		hit = "cancel"
	case !l.check.Empty() && l.check.Contains(pt):
		hit = "check"
	case !l.input.Empty() && l.input.Contains(pt):
		hit = "input"
	}
	switch e.Kind {
	case platform.MouseDown:
		if e.Button == platform.ButtonLeft {
			d.pressed = hit
			if hit == "input" && d.focus != "input" {
				d.focus = "input"
				b.dirtyPg = true
			}
		}
	case platform.MouseUp:
		pressed := d.pressed
		d.pressed = ""
		if e.Button != platform.ButtonLeft || pressed == "" || pressed != hit {
			return
		}
		switch hit {
		case "ok":
			b.acceptDialog(t)
		case "cancel":
			b.cancelDialog(t)
		case "check":
			d.suppress = !d.suppress
			b.dirtyPg = true
		}
	}
}

type dialogLayout struct {
	box, input, check, ok, cancel geom.Rect
	lines                         []string
	checkLines                    []string // the checkbox label, wrapped
}

// dialogLayout lays the dialog out in chrome px (window coordinates).
func (b *Browser) dialogLayout(p *painter, d *dialogState) dialogLayout {
	var l dialogLayout
	w := min(dialogW, b.uiW()-24)
	x0 := (b.uiW() - w) / 2
	y0 := float64(b.ch)/b.scale + 12
	inner := w - 2*dialogPad
	l.lines = wrapDialogText(p, cleanDialogText(d.req.Message, false), inner)
	y := y0 + dialogPad + dialogLineH + 8 // title
	y += float64(len(l.lines)) * dialogLineH
	if d.req.Kind == "prompt" {
		y += 8
		l.input = geom.RectXYWH(x0+dialogPad, y, inner, 28)
		y += 28
	}
	if d.req.OfferSuppress {
		y += 10
		l.checkLines = wrapLines(p, d.checkLabel(), inner-22, 3) // fitlayout.go
		ch := 20 + 18*float64(len(l.checkLines)-1)
		l.check = geom.RectXYWH(x0+dialogPad, y, inner, ch)
		y += ch
	}
	y += 14
	ok, cancel := d.buttonLabels()
	labels := []string{ok}
	if d.req.Kind != "alert" {
		labels = append(labels, cancel)
	}
	bs, y := dialogButtons(p, labels, x0+dialogPad, x0+w-dialogPad, y)
	l.ok = bs[0]
	if len(bs) > 1 {
		l.cancel = bs[1]
	}
	y += dialogPad
	l.box = geom.Rect{Min: geom.Pt(x0, y0), Max: geom.Pt(x0+w, y)}
	return l
}

// checkLabel is the label of the dialog's checkbox.
func (d *dialogState) checkLabel() string {
	if d.checkText != "" {
		return d.checkText
	}
	return i18n.T("dialog.suppress", "Prevent this page from creating additional dialogs")
}

// buttonLabels are the dialog's OK and Cancel labels.
func (d *dialogState) buttonLabels() (ok, cancel string) {
	ok = i18n.T("common.ok", "OK")
	if d.okText != "" {
		ok = d.okText
	}
	return ok, i18n.T("common.cancel", "Cancel")
}

// dialogButtons lays out the buttons of a dialog (labels[0], the primary,
// on the right) between left and right from y: each at least dialogBtnW
// wide and wider for a long label, stacked when they do not fit side by
// side (fitlayout.go). It returns their rectangles and the y below them.
func dialogButtons(p *painter, labels []string, left, right, y float64) ([]geom.Rect, float64) {
	return btnRow(p, labels, dialogBtnW, dialogBtnH, 12, 10, 8, left, right, y)
}

// paintDialog draws t's dialog over the page area of the window buffer.
func (b *Browser) paintDialog(t *tab) {
	d := t.dialog
	if d.auth != nil {
		b.paintAuthDialog(t) // authdialog.go
		return
	}
	if d.pk != nil {
		b.paintPKDialog(t) // passkey.go
		return
	}
	p := b.painter(b.buf)
	area := geom.Rect{Min: geom.Pt(0, float64(b.ch)/b.scale), Max: geom.Pt(b.uiW(), b.uiH())}
	p.rect(area, colScrim)
	l := b.dialogLayout(p, d)
	p.round(l.box.Inset(-1, -1, -1, -1), 9, colDialogShadow)
	p.round(l.box, 8, colField)
	x := l.box.Min.X + dialogPad
	inner := l.box.W() - 2*dialogPad
	y := l.box.Min.Y + dialogPad
	title := d.title
	if d.req.Kind != "beforeunload" {
		if o := noticeHost(d.req.Origin); o != "" {
			suffix := i18n.T("dialog.site_says", "{site} says", "site", "")
			avail := inner - p.measure(suffix)
			if avail < 60 {
				avail = 60
			}
			title = i18n.T("dialog.site_says", "{site} says", "site", elideHostLeft(p, o, avail))
		}
	}
	p.text(title, x, p.baseline(y, dialogLineH), inner, colText)
	y += dialogLineH + 8
	for _, s := range l.lines {
		p.text(s, x, p.baseline(y, dialogLineH), inner, colTextDim)
		y += dialogLineH
	}
	curF := d.curFocus()
	if !l.input.Empty() {
		p.round(l.input, 4, colField)
		if curF == "input" {
			p.strokeRound(l.input.Inset(1, 1, 1, 1), 4, 2, colFocus)
		} else {
			p.strokeRound(l.input.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		p.c.Save()
		p.c.ClipRect(l.input.Inset(4, 2, 4, 2))
		s := string(d.input)
		cx := p.measure(string(d.input[:d.caret]))
		off := max(0, cx-(l.input.W()-20))
		tx := l.input.Min.X + 8 - off
		base := p.baseline(l.input.Min.Y, l.input.H())
		p.text(s, tx, base, 0, colText)
		if curF == "input" {
			p.rect(geom.RectXYWH(tx+cx, l.input.Min.Y+6, 1.2, l.input.H()-12), colText)
		}
		p.c.Restore()
	}
	if !l.check.Empty() {
		box := geom.RectXYWH(l.check.Min.X, l.check.Min.Y+3, 14, 14)
		p.strokeRound(box, 2, 1.2, colIcon)
		if d.suppress {
			p.round(box.Inset(3, 3, 3, 3), 1, colFocus)
		}
		if curF == "check" {
			p.strokeRound(box.Inset(-3, -3, -3, -3), 4, 2, colFocus)
		}
		for i, s := range l.checkLines {
			p.text(s, box.Max.X+8, p.baseline(l.check.Min.Y+18*float64(i), 20), l.check.W()-22, colText)
		}
	}
	button := func(r geom.Rect, label string, primary, focused bool) {
		bg, fg := colField, colFocus
		if primary {
			bg, fg = colFocus, colField
		}
		p.round(r, 4, bg)
		if !primary {
			p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		if focused {
			paintOuterFocusRing(p, r)
		}
		lw := p.measure(label)
		p.text(label, r.Min.X+(r.W()-lw)/2, p.baseline(r.Min.Y, r.H()), r.W(), fg)
	}
	ok, cancel := d.buttonLabels()
	button(l.ok, ok, true, curF == "ok")
	if !l.cancel.Empty() {
		button(l.cancel, cancel, false, curF == "cancel")
	}
}

// cleanDialogText removes control characters (newlines too if
// singleLine) and bidi formatting characters from page text, and keeps
// at most dialogMaxRunes runes.
func cleanDialogText(s string, singleLine bool) string {
	var sb strings.Builder
	n := 0
	for _, r := range s {
		if n >= dialogMaxRunes {
			sb.WriteRune('…')
			break
		}
		switch {
		case r == '\n' && !singleLine:
		case r == '\t' || r == '\n' || r == '\r':
			r = ' '
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r), r == '\u200e', r == '\u200f', r == '\u061c':
			continue
		}
		sb.WriteRune(r)
		n++
	}
	return sb.String()
}

// wrapDialogText breaks s into lines at most w wide (at most
// dialogMaxLines; the last line of a longer text ends with "…").
func wrapDialogText(p *painter, s string, w float64) []string {
	var out []string
	for _, para := range strings.Split(s, "\n") {
		line := ""
		for _, word := range strings.Fields(para) {
			cand := word
			if line != "" {
				cand = line + " " + word
			}
			if p.measure(cand) <= w || line == "" && p.measure(word) <= w {
				line = cand
				continue
			}
			if line != "" {
				out = append(out, line)
				if len(out) > dialogMaxLines {
					break
				}
			}
			// a word wider than the line is broken by runes
			r := []rune(word)
			for len(r) > 0 && p.measure(string(r)) > w {
				k := len(r)
				for k > 1 && p.measure(string(r[:k])) > w {
					k = k * 3 / 4
				}
				out = append(out, string(r[:k]))
				r = r[k:]
				if len(out) > dialogMaxLines {
					break
				}
			}
			line = string(r)
		}
		if len(out) > dialogMaxLines {
			break
		}
		out = append(out, line)
	}
	if len(out) > dialogMaxLines {
		out = out[:dialogMaxLines]
		out[dialogMaxLines-1] += " …"
	}
	return out
}
