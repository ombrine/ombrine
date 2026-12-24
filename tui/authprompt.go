package tui

import (
	"browser/engine"
	"browser/internal/i18n"
	"browser/tui/vt"
)

// HTTP authentication prompt in text mode (engine Config.OnAuthPrompt;
// engine/httpauth.go rate-limits and decides when to ask). It is a modal
// box like the JavaScript dialogs (dialog.go): the origin that asks
// first, in the ASCII form the status line uses, the server-provided
// realm in quotes marked as the site's text, a warning when the
// connection is not encrypted, then the username and password fields
// (the password masked). Tab or Enter moves to the password, Enter
// there signs in, Esc cancels. Prompts that arrive while another dialog
// is open wait their turn (authQueue).

type authFields struct {
	tab   *tabState
	req   engine.AuthRequest
	user  lineEditor
	pass  lineEditor
	focus int // 0 username, 1 password
}

// maxAuthQueue bounds the prompts waiting behind an open dialog.
const maxAuthQueue = 8

// authPromptRequest is the engine's OnAuthPrompt: it runs on a network
// goroutine and blocks until the user answers or the request goes away.
func (a *app) authPromptRequest(t *tabState, r engine.AuthRequest) engine.AuthResult {
	af := &authFields{tab: t, req: r, user: newLineEditor(cleanLine(r.Username)), pass: newLineEditor(r.Password)}
	if len(af.user.buf) > 0 {
		af.focus = 1
	}
	d := &jsDialog{kind: "auth", title: i18n.T("tui.auth.title", "Sign in"), origin: originText(r.Origin), auth: af,
		reply: make(chan engine.DialogResult, 1)}
	if r.Proxy {
		d.title = i18n.T("tui.auth.title_proxy", "Sign in to the proxy")
	}
	a.post(func() { a.showAuthDialog(d) })
	select {
	case res := <-d.reply:
		if !res.OK {
			return engine.AuthResult{}
		}
		return engine.AuthResult{OK: true, Username: af.user.String(), Password: af.pass.String()}
	case <-r.Closed:
		a.post(func() { a.dropAuthDialog(d) })
		return engine.AuthResult{}
	}
}

func (a *app) showAuthDialog(d *jsDialog) {
	if a.tabIndex(d.auth.tab) < 0 || len(a.authQueue) >= maxAuthQueue {
		d.reply <- engine.DialogResult{} // the tab was closed, or a storm
		return
	}
	a.authQueue = append(a.authQueue, d)
	if d.auth.tab != a.tabState {
		a.setStatus(i18n.T("tui.auth.tab_asks", "tab {n} asks you to sign in", "n", a.tabIndex(d.auth.tab)+1), false)
	}
	a.nextAuthDialog()
}

// dropAuthDialog removes a prompt whose request went away.
func (a *app) dropAuthDialog(d *jsDialog) {
	if a.dialog == d {
		a.closeDialog(engine.DialogResult{})
		return
	}
	for i, q := range a.authQueue {
		if q == d {
			a.authQueue = append(a.authQueue[:i], a.authQueue[i+1:]...)
			return
		}
	}
}

// nextAuthDialog shows the current tab's next waiting prompt once no
// dialog is open; prompts of closed tabs are cancelled.
func (a *app) nextAuthDialog() {
	if a.dialog != nil && a.mode == modeDialog {
		return
	}
	keep := a.authQueue[:0]
	var show *jsDialog
	for _, d := range a.authQueue {
		switch {
		case a.tabIndex(d.auth.tab) < 0:
			d.reply <- engine.DialogResult{}
		case show == nil && d.auth.tab == a.tabState:
			show = d
		default:
			keep = append(keep, d)
		}
	}
	a.authQueue = keep
	if show != nil {
		a.showDialog(show)
	}
}

// authEvent handles a key for the prompt (after dialog.go's Esc, Ctrl-C,
// Ctrl-Q and input-delay handling).
func (a *app) authEvent(ev vt.Event) {
	af := a.dialog.auth
	if ev.Kind != vt.EvKey {
		return
	}
	switch ev.Key {
	case vt.KeyEscape:
		a.closeDialog(engine.DialogResult{})
		return
	case vt.KeyTab:
		af.focus = 1 - af.focus
		return
	case vt.KeyEnter:
		if af.focus == 0 {
			af.focus = 1
			return
		}
		a.closeDialog(engine.DialogResult{OK: true})
		return
	}
	if af.focus == 0 {
		af.user.key(ev)
	} else {
		af.pass.key(ev)
	}
}

func (a *app) drawAuthDialog() {
	d := a.dialog
	af := d.auth
	w := min(a.cols, max(30, min(a.cols-4, 70)))
	var lines []string
	head := d.origin
	if af.req.Proxy {
		head = i18n.T("tui.auth.proxy", "Proxy {host}", "host", head)
	}
	if realm := engine.AuthRealmText(af.req.Realm); realm != "" {
		lines = append(lines, wrapText(i18n.T("tui.auth.realm", "Message from the site: \"{realm}\"", "realm", realm), w-4, 3)...)
	}
	var warn []string
	if af.req.Insecure {
		msg := i18n.T("tui.auth.insecure", "Not a private connection.")
		if af.req.Scheme == "Basic" {
			msg = i18n.T("tui.auth.insecure_basic", "Not a private connection: the password is sent unencrypted.")
		}
		warn = wrapText(msg, w-4, 2)
	}
	if af.req.Failed {
		warn = append(warn, wrapText(i18n.T("tui.auth.failed", "The username or password was not accepted."), w-4, 2)...)
	}
	h := 1 + 1 + len(lines) + len(warn) + 1 + 2 + 1 + 1 + 1
	h = min(h, a.rows-1)
	x, y := (a.cols-w)/2, max(1, (a.rows-h)/2)
	a.box(x, y, w, h, d.title)
	if w > 12 {
		a.scr.Text(x+2, y+h-1, truncate(dialogHint(), w-4), 0, 0, vt.AttrDim)
	}
	row := y + 1
	put := func(s string, attr vt.Attr) {
		if row < y+h-1 {
			a.scr.Text(x+2, row, truncate(s, w-4), 0, 0, attr)
		}
		row++
	}
	put(elideLeft(head, w-4), vt.AttrBold)
	for _, l := range lines {
		put(l, vt.AttrDim)
	}
	for _, l := range warn {
		put(l, vt.AttrBold)
	}
	row++
	userLabel, passLabel := i18n.T("tui.auth.username", "Username"), i18n.T("tui.auth.password", "Password")
	lw := max(8, textWidth(userLabel), textWidth(passLabel)) + 2
	field := func(label string, ed *lineEditor, mask, focused bool) {
		if row >= y+h-2 {
			return
		}
		a.scr.Text(x+2, row, label, 0, 0, 0)
		fx := x + 2 + lw
		fw := max(1, w-4-lw)
		txt, cur := ed.view(fw, mask)
		for c := 0; c < fw; c++ {
			a.scr.Set(fx+c, row, vt.Cell{R: ' ', W: 1, Attr: vt.AttrUnderline})
		}
		a.scr.Text(fx, row, txt, 0, 0, vt.AttrUnderline)
		if focused {
			a.scr.ShowCursor(fx+min(cur, fw-1), row)
		}
		row++
	}
	field(userLabel, &af.user, false, af.focus == 0)
	field(passLabel, &af.pass, true, af.focus == 1)
	buttons := i18n.T("tui.auth.buttons", "[ Sign in (Enter) ]  [ Cancel (Esc) ]")
	a.scr.Text(x+max(1, (w-textWidth(buttons))/2), y+h-2, truncate(buttons, w-2), 0, 0, vt.AttrBold)
}
