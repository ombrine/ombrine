package ui

import (
	"errors"
	"image"
	"image/draw"
	"net/url"
	"strings"
	"sync"
	"time"

	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile/vault"
)

// Passkey prompts (engine/passkey.go asks through
// engine.Config.OnPasskeyRequest): create a passkey, choose the passkey
// to sign in with, unlock the vault, or a notice ("no passkey for this
// site"). They take the tab's JavaScript dialog slot (dialog.go), so the
// page gets no input while one is open, but they are not drawn inside the
// page area: a page can paint anything there, including a copy of a
// prompt asking for the primary password. Like Chromium's WebAuthn
// dialog the prompt is a chrome panel (browse.go overlay):
//
//   - it hangs from the address bar, with an arrow pointing at the site
//     icon, and starts above the page boundary, over the toolbar, where
//     page content can never draw (pkLayout; TestPasskeyDialogAnchored);
//   - the requesting origin is shown in an address-bar pill (field
//     colour, border, site glyph, the address bar's ASCII host form);
//   - the page under it is dimmed and frozen: the frame at the moment the
//     prompt opened is kept (pkDlg.frozen) and later frames are not shown,
//     so an animation cannot imitate or move the prompt;
//   - fullscreen is left first, so the toolbar is there to anchor to;
//     without a toolbar (popup or app windows) the panel falls back to
//     the top of the page area.
//
//   - The site is the RP ID, shown prominently in the address bar's ASCII
//     form and cut on the left so its end always shows. User and display
//     names come from the page: shown cleaned of control and bidi
//     characters and quoted.
//   - Enter and clicks on the primary button are ignored for
//     permInputDelay after the prompt appears, so a click or key aimed at
//     the page cannot confirm it (user presence must be intended).
//   - User verification is the primary password: typed into a masked
//     field, checked off the UI goroutine (PBKDF2), retried on a wrong
//     password; the engine bounds the attempts. The password never stays
//     in the dialog after the answer.
//   - The prompt closes when the engine withdraws the request (timeout,
//     the page aborted, the document went away).

type pkDlg struct {
	req     engine.PasskeyRequest
	decide  func(engine.PasskeyDecision)
	pw      []rune
	caret   int
	choice  int
	first   int    // first account row shown
	failed  string // error line after a wrong password
	shown   time.Time
	pressed string
	done    chan struct{}
	once    sync.Once
	frozen  *image.RGBA // dimmed page area when the prompt opened
	box     geom.Rect   // last painted panel (a move restarts the input delay)
}

const (
	pkDlgW     = 460.0
	pkRowH     = 40.0
	pkMaxRows  = 5
	pkFieldH   = 28.0
	pkInputMax = 1024
	pkArrowH   = 8.0  // the arrow from the panel up to the site icon
	pkPillH    = 30.0 // the origin pill (address-bar style)
)

// passkeyConfigure adds the passkey prompt to a tab's engine config.
func (b *Browser) passkeyConfigure(t *tab, cfg *engine.Config) {
	cfg.OnPasskeyRequest = func(r engine.PasskeyRequest, decide func(engine.PasskeyDecision)) {
		t.postUser(func(b *Browser) { b.pkShow(t, r, decide, "", 0) })
	}
}

func pkCancelled(r engine.PasskeyRequest) bool {
	if r.Cancel == nil {
		return false
	}
	select {
	case <-r.Cancel:
		return true
	default:
		return false
	}
}

// pkShow shows request r in t's dialog slot.
func (b *Browser) pkShow(t *tab, r engine.PasskeyRequest, decide func(engine.PasskeyDecision), failed string, choice int) {
	if !b.hasTab(t) || pkCancelled(r) {
		decide(engine.PasskeyDecision{})
		return
	}
	a := &pkDlg{req: r, decide: decide, failed: failed, done: make(chan struct{})}
	if choice >= 0 && choice < len(r.Accounts) {
		a.choice = choice
		a.first = max(0, choice-pkMaxRows+1)
	}
	d := &dialogState{req: engine.DialogRequest{Kind: "passkey", Origin: r.Origin, Message: pkDescription(r)},
		reply: make(chan engine.DialogResult, 1), pk: a}
	d.onAnswer = func(res engine.DialogResult) { b.pkAnswered(t, a, res) }
	if b.fullscreen && t == b.cur() {
		b.escapeFullscreen() // the panel hangs from the toolbar
	}
	b.showDialog(t, d)
	b.fx.dirty = true
	if r.Cancel != nil {
		go func() {
			select {
			case <-r.Cancel:
				t.postUser(func(b *Browser) { b.dropDialog(t, d) })
			case <-a.done:
			}
		}()
	}
}

// pkAnswered handles the dialog's answer.
func (b *Browser) pkAnswered(t *tab, a *pkDlg, res engine.DialogResult) {
	a.once.Do(func() { close(a.done) })
	r := a.req
	pw := string(a.pw)
	for i := range a.pw {
		a.pw[i] = 0
	}
	a.pw = nil
	if res.Abort || !res.OK {
		a.decide(engine.PasskeyDecision{})
		return
	}
	acct := ""
	if len(r.Accounts) > 0 {
		acct = r.Accounts[a.choice].ID
	}
	if !r.Password || r.Kind == engine.PasskeyNotice || r.CheckPassword == nil {
		a.decide(engine.PasskeyDecision{OK: true, Account: acct})
		return
	}
	choice := a.choice
	go func() {
		err := r.CheckPassword(pw)
		t.postUser(func(b *Browser) {
			switch {
			case err == nil:
				a.decide(engine.PasskeyDecision{OK: true, Account: acct})
			case errors.Is(err, vault.ErrWrongPassword):
				b.pkShow(t, r, a.decide, i18n.T("passkey.wrong_password", "Wrong primary password. Try again."), choice)
			default:
				a.decide(engine.PasskeyDecision{})
			}
		})
	}()
}

// pkDescription is the dialog's text for assistive technology and
// automation views of the dialog slot.
func pkDescription(r engine.PasskeyRequest) string {
	site := asciiOnly(r.RPID)
	switch r.Kind {
	case engine.PasskeyCreate:
		return i18n.T("passkey.desc_create", "Create a passkey for {site} as “{user}”", "site", site, "user", cleanDialogText(r.UserName, true))
	case engine.PasskeyGet:
		return i18n.T("passkey.desc_get", "Sign in to {site} with a passkey", "site", site)
	case engine.PasskeyUnlock:
		return i18n.T("passkey.desc_unlock", "Unlock your passkeys to sign in to {site}", "site", site)
	case engine.PasskeyPrimary:
		return cleanDialogText(r.Title, true)
	}
	return cleanDialogText(r.Message, false)
}

func pkTitle(r engine.PasskeyRequest) (title, ok string) {
	if r.Kind == engine.PasskeyPrimary && r.Title != "" && r.OKLabel != "" {
		return cleanDialogText(r.Title, true), cleanDialogText(r.OKLabel, true)
	}
	switch r.Kind {
	case engine.PasskeyCreate:
		return i18n.T("passkey.title_create", "Create a passkey"), i18n.T("passkey.create", "Create")
	case engine.PasskeyGet:
		return i18n.T("passkey.title_get", "Sign in with a passkey"), i18n.T("passkey.sign_in", "Sign in")
	case engine.PasskeyUnlock:
		return i18n.T("passkey.title_unlock", "Unlock your passkeys"), i18n.T("passkey.unlock", "Unlock")
	}
	return i18n.T("passkey.title", "Passkeys"), i18n.T("common.ok", "OK")
}

// pkMessage is the body text above the accounts and the password field.
func pkMessage(r engine.PasskeyRequest) string {
	var s string
	switch r.Kind {
	case engine.PasskeyCreate:
		name := cleanDialogText(r.UserName, true)
		if name == "" {
			name = cleanDialogText(r.DisplayName, true)
		}
		s = i18n.T("passkey.msg_create", "This site wants to create a passkey for the account “{account}”. It is saved in this browser, encrypted with your saved passwords.", "account", name)
	case engine.PasskeyGet:
		if len(r.Accounts) > 1 {
			s = i18n.T("passkey.msg_choose", "Choose the account to sign in with:")
		} else {
			s = i18n.T("passkey.msg_get", "Sign in with your passkey for this account:")
		}
	case engine.PasskeyUnlock:
		s = i18n.T("passkey.msg_unlock", "Your passkeys are locked with your saved passwords. Enter your primary password to use them.")
	default:
		return cleanDialogText(r.Message, false)
	}
	if u, err := url.Parse(r.Origin); err == nil && (r.Kind == engine.PasskeyCreate || r.Kind == engine.PasskeyGet) &&
		r.RPID != "" && !strings.EqualFold(u.Hostname(), r.RPID) {
		s += " " + i18n.T("passkey.belongs_to", "The passkey belongs to {site}.", "site", asciiOnly(r.RPID))
	}
	if r.Password && r.Kind != engine.PasskeyUnlock {
		s += " " + i18n.T("passkey.confirm_password", "Enter your primary password to confirm it is you.")
	}
	return s
}

func (a *pkDlg) early() bool { return a.shown.IsZero() || time.Since(a.shown) < permInputDelay }

// pkDialogKey handles a key for t's passkey dialog; false lets browser
// shortcuts through.
func (b *Browser) pkDialogKey(t *tab, e platform.KeyEvent) bool {
	a := t.dialog.pk
	ctrl := accelMods(e.Mods)
	if !e.Down {
		return !ctrl
	}
	n := len(a.req.Accounts)
	switch {
	case e.Key == "Enter":
		if !e.Repeat && !a.early() && (!a.req.Password || len(a.pw) > 0) {
			b.acceptDialog(t)
		}
		return true
	case e.Key == "Escape":
		b.cancelDialog(t)
		return true
	case e.Key == "ArrowUp" && n > 1:
		a.choice = max(0, a.choice-1)
		a.first = min(a.first, a.choice)
	case e.Key == "ArrowDown" && n > 1:
		a.choice = min(n-1, a.choice+1)
		a.first = max(a.first, a.choice-pkMaxRows+1)
	case !a.req.Password:
		return !ctrl
	case e.Key == "Backspace":
		if a.caret > 0 {
			a.pw = append(a.pw[:a.caret-1], a.pw[a.caret:]...)
			a.caret--
		}
	case e.Key == "Delete":
		if a.caret < len(a.pw) {
			a.pw = append(a.pw[:a.caret], a.pw[a.caret+1:]...)
		}
	case e.Key == "ArrowLeft":
		a.caret = max(0, a.caret-1)
	case e.Key == "ArrowRight":
		a.caret = min(len(a.pw), a.caret+1)
	case e.Key == "Home":
		a.caret = 0
	case e.Key == "End":
		a.caret = len(a.pw)
	case ctrl && strings.EqualFold(e.Key, "v"):
		if b.clip != nil {
			if s, err := b.clip.ReadClipboard(); err == nil {
				a.insert(cleanDialogText(s, true))
			}
		}
	case e.Text != "" && !ctrl && !e.Mods.Alt():
		a.insert(cleanDialogText(e.Text, true))
	default:
		return !ctrl
	}
	b.dirtyPg, b.fx.dirty = true, true
	return true
}

func (a *pkDlg) insert(s string) {
	r := []rune(s)
	if len(a.pw)+len(r) > pkInputMax {
		return
	}
	a.pw = append(append(append([]rune{}, a.pw[:a.caret]...), r...), a.pw[a.caret:]...)
	a.caret += len(r)
}

// pkDialogMouse handles a mouse event over the page area while t's
// passkey dialog is shown.
func (b *Browser) pkDialogMouse(t *tab, e platform.MouseEvent) {
	a := t.dialog.pk
	pt := geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)
	l := b.pkLayout(b.painter(nil), t.dialog)
	hit := ""
	switch {
	case l.ok.Contains(pt):
		hit = "ok"
	case !l.cancel.Empty() && l.cancel.Contains(pt):
		hit = "cancel"
	}
	row := -1
	for i, r := range l.rows {
		if r.Contains(pt) {
			row = a.first + i
		}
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
		if row >= 0 && row < len(a.req.Accounts) && row != a.choice {
			a.choice = row
			b.dirtyPg, b.fx.dirty = true, true
		}
	case platform.MouseUp:
		pressed := a.pressed
		a.pressed = ""
		if e.Button != platform.ButtonLeft || pressed == "" || pressed != hit {
			return
		}
		switch hit {
		case "ok":
			if !a.early() && (!a.req.Password || len(a.pw) > 0) {
				b.acceptDialog(t)
			}
		case "cancel":
			b.cancelDialog(t)
		}
	}
}

type pkLayoutT struct {
	box, pass, ok, cancel geom.Rect
	pill                  geom.Rect  // origin, address-bar style
	arrow                 geom.Point // tip of the arrow (anchored only)
	anchored              bool
	rows                  []geom.Rect
	site                  string
	msg, failed           []string
}

// pkPanel returns the panel's whole rectangle (box and arrow) in chrome
// px, for overlayRects and hit tests.
func (l pkLayoutT) panel() geom.Rect {
	r := l.box
	if l.anchored {
		r.Min.Y = l.arrow.Y
	}
	return r
}

// pkLayout lays out d's passkey dialog in chrome px.
func (b *Browser) pkLayout(p *painter, d *dialogState) pkLayoutT {
	a := d.pk
	r := a.req
	var l pkLayoutT
	w := min(pkDlgW, b.uiW()-24)
	x0 := (b.uiW() - w) / 2
	y0 := float64(b.ch)/b.scale + 12
	if b.chromeShown() {
		// hang from the address bar: the arrow points at the site icon
		// and the panel's top is above the page boundary, over the
		// toolbar (the address bar ends 6px above it)
		ar := b.addressRect()
		ic := b.siteIconRect()
		cx := ic.Min.X + ic.W()/2
		x0 = clampF(cx-28, 8, max(8, b.uiW()-w-8))
		y0 = ar.Max.Y + 2
		l.anchored = true
		l.arrow = geom.Pt(clampF(cx, x0+16, x0+w-16), y0-pkArrowH)
	}
	inner := w - 2*dialogPad
	origin := r.Origin
	if origin == "" {
		origin = "https://" + r.RPID
	}
	l.site = permOriginLine(p, origin, inner-40, "")
	l.msg = wrapDialogText(p, pkMessage(r), inner)
	if len(l.msg) > dialogMaxLines {
		l.msg = l.msg[:dialogMaxLines]
	}
	if a.failed != "" {
		l.failed = wrapDialogText(p, a.failed, inner)
	}
	y := y0 + dialogPad + dialogLineH + 6 // title
	l.pill = geom.RectXYWH(x0+dialogPad, y, inner, pkPillH)
	y += pkPillH + 10
	y += float64(len(l.msg)) * dialogLineH
	if n := min(len(r.Accounts)-a.first, pkMaxRows); n > 0 {
		y += 8
		for i := 0; i < n; i++ {
			l.rows = append(l.rows, geom.RectXYWH(x0+dialogPad, y, inner, pkRowH))
			y += pkRowH
		}
	}
	if len(l.failed) > 0 {
		y += 6 + float64(len(l.failed))*dialogLineH
	}
	if r.Password {
		y += 10
		l.pass = geom.RectXYWH(x0+dialogPad, y, inner, pkFieldH)
		y += pkFieldH
	}
	y += 16
	_, okLabel := pkTitle(r)
	labels := []string{okLabel}
	if r.Kind != engine.PasskeyNotice {
		labels = append(labels, i18n.T("common.cancel", "Cancel"))
	}
	bs, y := dialogButtons(p, labels, x0+dialogPad, x0+w-dialogPad, y) // dialog.go
	l.ok = bs[0]
	if len(bs) > 1 {
		l.cancel = bs[1]
	}
	y += dialogPad
	l.box = geom.Rect{Min: geom.Pt(x0, y0), Max: geom.Pt(x0+w, y)}
	return l
}

// paintPKDialog draws the page layer under t's passkey prompt: the page
// as it was when the prompt opened, dimmed. The panel itself is a chrome
// overlay (paintPKPanel).
func (b *Browser) paintPKDialog(t *tab) {
	a := t.dialog.pk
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

// pkPanelRect is the open passkey panel's rectangle (overlayRects).
func (b *Browser) pkPanelRect() (geom.Rect, bool) {
	t := b.cur()
	if t == nil || t.dialog == nil || t.dialog.pk == nil {
		return geom.Rect{}, false
	}
	return b.pkLayout(b.painter(nil), t.dialog).panel(), true
}

// pkPanelMouse sends mouse events over the panel to it, also where it
// covers the toolbar (browseMouse). True if consumed.
func (b *Browser) pkPanelMouse(e platform.MouseEvent) bool {
	r, ok := b.pkPanelRect()
	if !ok || !r.Contains(geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)) {
		return false
	}
	b.pkDialogMouse(b.cur(), e)
	return true
}

// paintPKPanel draws the current tab's passkey panel (paintBrowse, after
// the chrome).
func (b *Browser) paintPKPanel(p *painter) {
	t := b.cur()
	if t == nil || t.dialog == nil || t.dialog.pk == nil {
		return
	}
	d := t.dialog
	a := d.pk
	r := a.req
	l := b.pkLayout(p, d)
	if a.shown.IsZero() || l.box != a.box {
		a.shown = time.Now() // first shown or moved: the input delay starts again
		a.box = l.box
	}
	paintPanel(p, l.box)
	if l.anchored {
		paintPanelArrow(p, l.box, l.arrow.X)
	}
	x := l.box.Min.X + dialogPad
	inner := l.box.W() - 2*dialogPad
	y := l.box.Min.Y + dialogPad
	title, okLabel := pkTitle(r)
	p.boldText(title, x, p.baseline(y, dialogLineH), inner, colText)
	// the origin as the address bar shows it
	pr := l.pill
	p.round(pr, pr.H()/2, colField)
	p.strokeRound(pr.Inset(0.5, 0.5, 0.5, 0.5), pr.H()/2, 1, colBorder)
	kind := siteKindOf(r.Origin)
	gcol := colIcon
	if kind == siteInsecure {
		gcol = colWarn
	}
	b.paintSiteGlyph(p, kind, pr.Min.X+16, pr.Min.Y+pr.H()/2, gcol)
	p.text(l.site, pr.Min.X+32, p.baseline(pr.Min.Y, pr.H()), pr.W()-40, colText)
	y = pr.Max.Y + 10
	for _, s := range l.msg {
		p.text(s, x, p.baseline(y, dialogLineH), inner, colTextDim)
		y += dialogLineH
	}
	for i, rr := range l.rows {
		k := a.first + i
		acc := r.Accounts[k]
		if k == a.choice && len(r.Accounts) > 1 {
			p.round(rr, 4, colSelRow)
		}
		name := cleanDialogText(acc.Name, true)
		p.text(name, rr.Min.X+10, rr.Min.Y+17, rr.W()-20, colText)
		if det := cleanDialogText(acc.Detail, true); det != "" && det != name {
			p.text(det, rr.Min.X+10, rr.Min.Y+34, rr.W()-20, colTextDim)
		}
	}
	if len(l.failed) > 0 {
		var fy float64
		if !l.pass.Empty() {
			fy = l.pass.Min.Y - 10 - float64(len(l.failed))*dialogLineH
		} else {
			fy = l.ok.Min.Y - 16 - float64(len(l.failed))*dialogLineH
		}
		for _, s := range l.failed {
			p.text(s, x, p.baseline(fy, dialogLineH), inner, colError)
			fy += dialogLineH
		}
	}
	if !l.pass.Empty() {
		f := l.pass
		p.round(f, 4, colField)
		p.strokeRound(f.Inset(1, 1, 1, 1), 4, 2, colFocus)
		p.c.Save()
		p.c.ClipRect(f.Inset(4, 2, 4, 2))
		if len(a.pw) == 0 {
			p.text(i18n.T("passkey.primary_password", "Primary password"), f.Min.X+8, p.baseline(f.Min.Y, f.H()), 0, colTextDim)
		}
		s := strings.Repeat("\u2022", len(a.pw))
		cx := p.measure(strings.Repeat("\u2022", a.caret))
		off := max(0, cx-(f.W()-20))
		tx := f.Min.X + 8 - off
		p.text(s, tx, p.baseline(f.Min.Y, f.H()), 0, colText)
		p.rect(geom.RectXYWH(tx+cx, f.Min.Y+6, 1.2, f.H()-12), colText)
		p.c.Restore()
	}
	button := func(rr geom.Rect, label string, primary bool) {
		bg, fg := colField, colFocus
		if primary {
			bg, fg = colFocus, colField
		}
		p.round(rr, 4, bg)
		if !primary {
			p.strokeRound(rr.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		lw := p.measure(label)
		p.text(label, rr.Min.X+(rr.W()-lw)/2, p.baseline(rr.Min.Y, rr.H()), rr.W(), fg)
	}
	button(l.ok, okLabel, true)
	if !l.cancel.Empty() {
		button(l.cancel, i18n.T("common.cancel", "Cancel"), false)
	}
}

// paintPanelArrow draws the arrow from the top of panel box (painted with
// paintPanel) up to tipX, pkArrowH above it: chrome panels anchored to
// a toolbar control (the passkey and primary-password prompt, the
// password bubble) point at it.
func paintPanelArrow(p *painter, box geom.Rect, tipX float64) {
	// the arrow covers the panel's top border at its base
	tipY := box.Min.Y - pkArrowH
	base := box.Min.Y + 1.5
	var tri, edge gfx.Path
	tri.MoveTo(tipX-pkArrowH-1, base)
	tri.LineTo(tipX, tipY)
	tri.LineTo(tipX+pkArrowH+1, base)
	tri.Close()
	p.c.Fill(&tri, gfx.NonZero, colPopup)
	edge.MoveTo(tipX-pkArrowH, box.Min.Y+0.5)
	edge.LineTo(tipX, tipY+0.5)
	edge.LineTo(tipX+pkArrowH, box.Min.Y+0.5)
	p.c.Stroke(&edge, gfx.StrokeStyle{Width: 1, Join: gfx.RoundJoin}, colPopupLine)
}
