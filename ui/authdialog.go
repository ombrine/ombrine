package ui

import (
	"image"
	"image/draw"
	"strings"
	"time"

	"browser/engine"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// HTTP authentication dialog (Basic, Digest; engine/httpauth.go decides
// when to ask and rate-limits, netload/httpauth_fetch.go never asks for
// cross-origin subresources or frames of other sites).
//
// It is tab-modal, in the JavaScript dialog slot (dialog.go): the page
// gets no input while it is open. A page can paint anything in its own
// area, including a copy of a sign-in box for another site, so the
// dialog is not drawn there: like the passkey prompt (passkey.go) it is
// a chrome panel (browse.go overlay) that
//   - hangs from the address bar, with an arrow at the site icon, and
//     starts above the page boundary, over the toolbar, where page
//     content can never draw (TestAuthDialogAnchored); without a toolbar
//     (popup or app windows) it falls back to the top of the page area,
//     and fullscreen is left first;
//   - dims and freezes the page under it (the frame when it opened), so
//     an animation cannot imitate or move it.
// It shows
//   - the origin that asks, prominently, in an address-bar pill (site
//     glyph, the address bar's ASCII form: punycode stays punycode), cut
//     on the left so the end of the host always shows; for a proxy the
//     title says it is the proxy;
//   - the realm, in quotes and marked as text from the site (it is
//     server-provided and may claim anything), cleaned of control and
//     bidi characters;
//   - a warning when the connection is not encrypted (Basic: the password
//     itself is readable on the network);
//   - username and password fields (filled from the password manager when
//     a login is saved for the origin).
//
// Enter and clicks on "Sign in" are ignored for permInputDelay after the
// dialog appears (and again whenever it moves or comes back from behind a
// JavaScript dialog), so a key aimed at the page cannot submit it. A JavaScript
// dialog takes the slot first; prompts wait in the dialog's queue
// (dialogState.next) and show in turn.

type authDlg struct {
	req     engine.AuthRequest
	result  chan engine.AuthResult // buffered: answered once
	fields  [2][]rune              // username, password
	caret   [2]int
	focus   int // 0 username, 1 password
	shown   time.Time
	pressed string
	frozen  *image.RGBA // dimmed page area when the dialog opened
	box     geom.Rect   // last painted panel (a move restarts the input delay)
	bold    text.Face
}

const (
	authDlgW     = 440.0
	authFieldH   = 28.0
	authLabelW   = 82.0
	authInputMax = 1024
	// the origin line: larger and bold
	authOriginScale = 1.15
	authPillH       = 32.0 // the origin pill (address-bar style)
)

// authConfigure adds the HTTP authentication prompt to a tab's engine
// config.
func (b *Browser) authConfigure(t *tab, cfg *engine.Config) {
	cfg.OnAuthPrompt = b.authHandler(t)
}

// authHandler returns tab t's Config.OnAuthPrompt: it runs on a network
// goroutine, hands the dialog to the UI goroutine and waits for the
// answer or for the request to go away.
func (b *Browser) authHandler(t *tab) func(engine.AuthRequest) engine.AuthResult {
	return func(r engine.AuthRequest) engine.AuthResult {
		a := &authDlg{req: r, result: make(chan engine.AuthResult, 1)}
		a.fields[0] = []rune(cleanDialogText(r.Username, true))
		a.fields[1] = []rune(r.Password)
		for i := range a.fields {
			if len(a.fields[i]) > authInputMax {
				a.fields[i] = a.fields[i][:authInputMax]
			}
			a.caret[i] = len(a.fields[i])
		}
		if len(a.fields[0]) > 0 {
			a.focus = 1
		}
		d := &dialogState{req: engine.DialogRequest{Kind: "auth", Origin: r.Origin, Message: authDescription(r)},
			reply: make(chan engine.DialogResult, 1), auth: a}
		d.onAnswer = func(res engine.DialogResult) {
			out := engine.AuthResult{}
			if res.OK && !res.Abort {
				out = engine.AuthResult{OK: true, Username: string(a.fields[0]), Password: string(a.fields[1])}
			}
			select {
			case a.result <- out:
			default:
			}
		}
		h := t.owner()
		if h == nil {
			return engine.AuthResult{} // the tab is closing or between windows
		}
		show := func() { // (showDialog cancels it if t has left h meanwhile)
			if h.fullscreen && t == h.cur() {
				h.escapeFullscreen() // the panel hangs from the toolbar
			}
			h.showDialog(t, d)
			h.fx.dirty = true
		}
		select {
		case h.ui <- show:
		case <-r.Closed:
			return engine.AuthResult{}
		}
		select {
		case res := <-a.result:
			return res
		case <-r.Closed:
			if w := t.owner(); w != nil {
				w.post(func() { w.dropDialog(t, d) })
			}
			return engine.AuthResult{}
		}
	}
}

// authDescription is the dialog's text for assistive technology and
// automation views of the dialog slot.
func authDescription(r engine.AuthRequest) string {
	s := i18n.T("authdialog.desc_site", "Sign in to {origin}", "origin", permOriginText(r.Origin))
	if r.Proxy {
		s = i18n.T("authdialog.desc_proxy", "The proxy {origin} requires a username and password", "origin", permOriginText(r.Origin))
	}
	if realm := engine.AuthRealmText(r.Realm); realm != "" {
		s = i18n.T("authdialog.desc_realm", "{desc}. Message from the site: “{realm}”", "desc", s, "realm", realm)
	}
	return s
}

// dropDialog removes d from t's dialog slot or queue without an answer
// (its request went away).
func (b *Browser) dropDialog(t *tab, d *dialogState) {
	if t.dialog == nil {
		return
	}
	if t.dialog == d {
		b.answerDialog(t, engine.DialogResult{Abort: true})
		return
	}
	for q := t.dialog; q.next != nil; q = q.next {
		if q.next == d {
			q.next = d.next
			return
		}
	}
}

func (a *authDlg) early() bool { return a.shown.IsZero() || time.Since(a.shown) < permInputDelay }

// authDialogKey handles a key for t's auth dialog; false lets browser
// shortcuts through.
func (b *Browser) authDialogKey(t *tab, e platform.KeyEvent) bool {
	a := t.dialog.auth
	ctrl := accelMods(e.Mods)
	if !e.Down {
		return !ctrl
	}
	f := a.focus
	switch {
	case e.Key == "Enter":
		if e.Repeat || a.early() {
			return true
		}
		if f == 0 && len(a.fields[1]) == 0 {
			a.focus = 1
			break
		}
		b.acceptDialog(t)
		return true
	case e.Key == "Escape":
		b.cancelDialog(t)
		return true
	case e.Key == "Tab":
		a.focus = 1 - a.focus
	case e.Key == "Backspace":
		if a.caret[f] > 0 {
			a.fields[f] = append(a.fields[f][:a.caret[f]-1], a.fields[f][a.caret[f]:]...)
			a.caret[f]--
		}
	case e.Key == "Delete":
		if a.caret[f] < len(a.fields[f]) {
			a.fields[f] = append(a.fields[f][:a.caret[f]], a.fields[f][a.caret[f]+1:]...)
		}
	case e.Key == "ArrowLeft":
		a.caret[f] = max(0, a.caret[f]-1)
	case e.Key == "ArrowRight":
		a.caret[f] = min(len(a.fields[f]), a.caret[f]+1)
	case e.Key == "Home":
		a.caret[f] = 0
	case e.Key == "End":
		a.caret[f] = len(a.fields[f])
	case ctrl && strings.EqualFold(e.Key, "v"):
		if b.clip != nil {
			if s, err := b.clip.ReadClipboard(); err == nil {
				a.insert(cleanDialogText(s, true))
			}
		}
	case ctrl && strings.EqualFold(e.Key, "a"):
		a.caret[f] = len(a.fields[f])
	case e.Text != "" && !ctrl && !e.Mods.Alt():
		a.insert(cleanDialogText(e.Text, true))
	default:
		return !ctrl
	}
	b.dirtyPg, b.fx.dirty = true, true
	return true
}

func (a *authDlg) insert(s string) {
	f := a.focus
	r := []rune(s)
	if len(a.fields[f])+len(r) > authInputMax {
		return
	}
	n := append(append(append([]rune{}, a.fields[f][:a.caret[f]]...), r...), a.fields[f][a.caret[f]:]...)
	a.fields[f] = n
	a.caret[f] += len(r)
}

// authDialogMouse handles a mouse event over the page area while t's
// auth dialog is shown.
func (b *Browser) authDialogMouse(t *tab, e platform.MouseEvent) {
	a := t.dialog.auth
	pt := geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)
	l := b.authLayout(b.painter(nil), t.dialog)
	hit := ""
	switch {
	case l.ok.Contains(pt):
		hit = "ok"
	case l.cancel.Contains(pt):
		hit = "cancel"
	case l.user.Contains(pt):
		hit = "user"
	case l.pass.Contains(pt):
		hit = "pass"
	}
	switch e.Kind {
	case platform.MouseDown:
		if e.Button != platform.ButtonLeft {
			return
		}
		if hit == "ok" && a.early() {
			a.pressed = ""
			return
		}
		a.pressed = hit
		switch hit {
		case "user":
			a.focus = 0
		case "pass":
			a.focus = 1
		}
		b.dirtyPg, b.fx.dirty = true, true
	case platform.MouseUp:
		pressed := a.pressed
		a.pressed = ""
		if e.Button != platform.ButtonLeft || pressed == "" || pressed != hit {
			return
		}
		switch hit {
		case "ok":
			if !a.early() {
				b.acceptDialog(t)
			}
		case "cancel":
			b.cancelDialog(t)
		}
	}
}

type authLayoutT struct {
	box, user, pass, ok, cancel geom.Rect
	labelW                      float64    // the label column, left of the fields
	pill                        geom.Rect  // origin, address-bar style
	arrow                       geom.Point // tip of the arrow (anchored only)
	anchored                    bool
	origin                      string
	realm, warn, failed         []string
}

// panel is the panel's whole rectangle (box and arrow) in chrome px.
func (l authLayoutT) panel() geom.Rect {
	r := l.box
	if l.anchored {
		r.Min.Y = l.arrow.Y
	}
	return r
}

// authLayout lays out d's auth dialog in chrome px.
func (b *Browser) authLayout(p *painter, d *dialogState) authLayoutT {
	a := d.auth
	var l authLayoutT
	w := min(authDlgW, b.uiW()-24)
	x0 := (b.uiW() - w) / 2
	y0 := float64(b.ch)/b.scale + 12
	if b.chromeShown() {
		// hang from the address bar like the passkey prompt (pkLayout):
		// the top is above the page boundary, over the toolbar
		ar := b.addressRect()
		ic := b.siteIconRect()
		cx := ic.Min.X + ic.W()/2
		x0 = clampF(cx-28, 8, max(8, b.uiW()-w-8))
		y0 = ar.Max.Y + 2
		l.anchored = true
		l.arrow = geom.Pt(clampF(cx, x0+16, x0+w-16), y0-pkArrowH)
	}
	inner := w - 2*dialogPad
	size := p.size
	p.size = size * authOriginScale // measured as painted
	l.origin = permOriginLine(p, a.req.Origin, inner-44, "")
	p.size = size
	if realm := engine.AuthRealmText(a.req.Realm); realm != "" {
		l.realm = wrapDialogText(p, i18n.T("authdialog.realm", "Message from the site: “{realm}”", "realm", realm), inner)
		if len(l.realm) > 3 {
			l.realm = append(l.realm[:2], l.realm[2]+" …")
		}
	}
	if a.req.Insecure {
		msg := i18n.T("authdialog.warn_http", "Your connection to this site is not private.")
		if a.req.Scheme == "Basic" {
			msg = i18n.T("authdialog.warn_plain", "Your connection to this site is not private: the password will be sent unencrypted.")
		}
		l.warn = wrapDialogText(p, msg, inner)
	}
	if a.req.Failed {
		l.failed = wrapDialogText(p, i18n.T("authdialog.failed", "The username or password was not accepted. Try again."), inner)
	}
	y := y0 + dialogPad + dialogLineH + 6 // title
	l.pill = geom.RectXYWH(x0+dialogPad, y, inner, authPillH)
	y += authPillH + 10
	y += float64(len(l.realm)) * dialogLineH
	if len(l.warn) > 0 {
		y += 6 + float64(len(l.warn))*dialogLineH
	}
	if len(l.failed) > 0 {
		y += 6 + float64(len(l.failed))*dialogLineH
	}
	y += 12
	// the label column grows with the labels (fitlayout.go), keeping
	// the fields at least half the width
	user, pass := authFieldLabels()
	l.labelW = labelColW(p, []string{user, pass}, authLabelW, 12, inner/2)
	fx := x0 + dialogPad + l.labelW
	l.user = geom.RectXYWH(fx, y, inner-l.labelW, authFieldH)
	y += authFieldH + 8
	l.pass = geom.RectXYWH(fx, y, inner-l.labelW, authFieldH)
	y += authFieldH + 16
	ok, cancel := authButtonLabels()
	bs, y := dialogButtons(p, []string{ok, cancel}, x0+dialogPad, x0+w-dialogPad, y)
	l.ok, l.cancel = bs[0], bs[1]
	y += dialogPad
	l.box = geom.Rect{Min: geom.Pt(x0, y0), Max: geom.Pt(x0+w, y)}
	return l
}

// paintAuthDialog draws the page layer under t's auth dialog: the page as
// it was when the dialog opened, dimmed. The panel itself is a chrome
// overlay (paintAuthPanel).
func (b *Browser) paintAuthDialog(t *tab) {
	a := t.dialog.auth
	dev := image.Rect(0, b.ch, b.w, b.h).Intersect(b.buf.Rect)
	if a.frozen != nil && a.frozen.Rect == dev {
		draw.Draw(b.buf, dev, a.frozen, dev.Min, draw.Src)
		return
	}
	b.paintPage()
	p := b.painter(b.buf)
	p.rect(geom.Rect{Min: geom.Pt(0, float64(b.ch)/b.scale), Max: geom.Pt(b.uiW(), b.uiH())}, colScrim)
	a.frozen = image.NewRGBA(dev)
	draw.Draw(a.frozen, dev, b.buf, dev.Min, draw.Src)
}

// authPanelRect is the open sign-in panel's rectangle (overlayRects).
func (b *Browser) authPanelRect() (geom.Rect, bool) {
	t := b.cur()
	if t == nil || t.dialog == nil || t.dialog.auth == nil {
		return geom.Rect{}, false
	}
	return b.authLayout(b.painter(nil), t.dialog).panel(), true
}

// authPanelMouse sends mouse events over the panel to it, also where it
// covers the toolbar (browseMouse). True if consumed.
func (b *Browser) authPanelMouse(e platform.MouseEvent) bool {
	r, ok := b.authPanelRect()
	if !ok || !r.Contains(geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)) {
		return false
	}
	b.authDialogMouse(b.cur(), e)
	return true
}

// paintAuthPanel draws the current tab's sign-in panel (paintBrowse,
// after the chrome).
func (b *Browser) paintAuthPanel(p *painter) {
	t := b.cur()
	if t == nil || t.dialog == nil || t.dialog.auth == nil {
		return
	}
	d := t.dialog
	a := d.auth
	if a.bold == nil && b.fonts != nil {
		a.bold = b.fonts.Match([]string{"sans-serif"}, 700, text.StyleNormal, 100)
	}
	bold := p.bold
	if p.bold == nil {
		p.bold = a.bold
	}
	defer func() { p.bold = bold }()
	l := b.authLayout(p, d)
	if a.shown.IsZero() || l.box != a.box {
		a.shown = time.Now() // first shown or moved: the input delay starts again
		a.box = l.box
	}
	paintPanel(p, l.box)
	if l.anchored {
		// the arrow covers the panel's top border at its base
		base := l.box.Min.Y + 1.5
		var tri, edge gfx.Path
		tri.MoveTo(l.arrow.X-pkArrowH-1, base)
		tri.LineTo(l.arrow.X, l.arrow.Y)
		tri.LineTo(l.arrow.X+pkArrowH+1, base)
		tri.Close()
		p.c.Fill(&tri, gfx.NonZero, colPopup)
		edge.MoveTo(l.arrow.X-pkArrowH, l.box.Min.Y+0.5)
		edge.LineTo(l.arrow.X, l.arrow.Y+0.5)
		edge.LineTo(l.arrow.X+pkArrowH, l.box.Min.Y+0.5)
		p.c.Stroke(&edge, gfx.StrokeStyle{Width: 1, Join: gfx.RoundJoin}, colPopupLine)
	}
	x := l.box.Min.X + dialogPad
	inner := l.box.W() - 2*dialogPad
	y := l.box.Min.Y + dialogPad
	title := i18n.T("authdialog.title", "Sign in")
	if a.req.Proxy {
		title = i18n.T("authdialog.title_proxy", "Sign in to the proxy")
	}
	p.boldText(title, x, p.baseline(y, dialogLineH), inner, colText)
	// the origin as the address bar shows it
	pr := l.pill
	p.round(pr, pr.H()/2, colField)
	p.strokeRound(pr.Inset(0.5, 0.5, 0.5, 0.5), pr.H()/2, 1, colBorder)
	kind := siteKindOf(a.req.Origin)
	gcol := colIcon
	if kind == siteInsecure {
		gcol = colWarn
	}
	b.paintSiteGlyph(p, kind, pr.Min.X+16, pr.Min.Y+pr.H()/2, gcol)
	size := p.size
	p.size = size * authOriginScale // the origin is what the user must check
	p.boldText(l.origin, pr.Min.X+32, p.baseline(pr.Min.Y, pr.H()), pr.W()-40, colText)
	p.size = size
	y = pr.Max.Y + 10
	for _, s := range l.realm {
		p.text(s, x, p.baseline(y, dialogLineH), inner, colTextDim)
		y += dialogLineH
	}
	if len(l.warn) > 0 {
		y += 6
		for _, s := range l.warn {
			p.text(s, x, p.baseline(y, dialogLineH), inner, colWarn)
			y += dialogLineH
		}
	}
	if len(l.failed) > 0 {
		y += 6
		for _, s := range l.failed {
			p.text(s, x, p.baseline(y, dialogLineH), inner, colError)
			y += dialogLineH
		}
	}
	field := func(r geom.Rect, label string, i int) {
		p.text(label, x, p.baseline(r.Min.Y, r.H()), l.labelW-8, colText)
		p.round(r, 4, colField)
		if a.focus == i {
			p.strokeRound(r.Inset(1, 1, 1, 1), 4, 2, colFocus)
		} else {
			p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		s := string(a.fields[i])
		before := string(a.fields[i][:a.caret[i]])
		if i == 1 {
			s = strings.Repeat("\u2022", len(a.fields[i]))
			before = strings.Repeat("\u2022", a.caret[i])
		}
		p.c.Save()
		p.c.ClipRect(r.Inset(4, 2, 4, 2))
		cx := p.measure(before)
		off := max(0, cx-(r.W()-20))
		tx := r.Min.X + 8 - off
		p.text(s, tx, p.baseline(r.Min.Y, r.H()), 0, colText)
		if a.focus == i {
			p.rect(geom.RectXYWH(tx+cx, r.Min.Y+6, 1.2, r.H()-12), colText)
		}
		p.c.Restore()
	}
	user, pass := authFieldLabels()
	field(l.user, user, 0)
	field(l.pass, pass, 1)
	button := func(r geom.Rect, label string, primary bool) {
		bg, fg := colField, colFocus
		if primary {
			bg, fg = colFocus, colField
		}
		p.round(r, 4, bg)
		if !primary {
			p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		lw := p.measure(label)
		p.text(label, r.Min.X+(r.W()-lw)/2, p.baseline(r.Min.Y, r.H()), r.W(), fg)
	}
	ok, cancel := authButtonLabels()
	button(l.ok, ok, true)
	button(l.cancel, cancel, false)
}

// authFieldLabels are the labels of the username and password fields.
func authFieldLabels() (user, pass string) {
	return i18n.T("authdialog.username", "Username"), i18n.T("authdialog.password", "Password")
}

// authButtonLabels are the labels of the sign-in and cancel buttons.
func authButtonLabels() (ok, cancel string) {
	return i18n.T("authdialog.sign_in", "Sign in"), i18n.T("common.cancel", "Cancel")
}

// boldText is text in the painter's bold face (regular if it has none).
func (p *painter) boldText(s string, x, y, maxW float64, paint gfx.Paint) {
	if p.bold == nil {
		p.text(s, x, y, maxW, paint)
		return
	}
	face := p.face
	p.face = p.bold
	p.text(s, x, y, maxW, paint)
	p.face = face
}
