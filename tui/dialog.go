package tui

import (
	"strings"
	"time"

	"browser/engine"
	"browser/internal/i18n"
	"browser/tui/vt"
)

// jsDialog is a modal box: a page's alert/confirm/prompt, or a TUI
// message (kind "info").
type jsDialog struct {
	kind   string
	title  string
	origin string // page dialogs: the origin's display form (title row style)
	msg    string
	ed     lineEditor
	reply  chan engine.DialogResult // nil: a TUI message
	shown  time.Time
	auth   *authFields // an HTTP authentication prompt (authprompt.go)
}

// dialogInputDelay: keys other than Esc, Ctrl-C and Ctrl-Q are ignored for
// this long after a page's dialog opens, so that keys typed for the page
// (or a key the page asked the user to press) cannot answer it (T-6;
// Chromium's InputEventActivationProtector, 500 ms).
var dialogInputDelay = 500 * time.Millisecond

// dialogHint is shown on the frame of a page's dialogs: the ways out
// that the page cannot take away (T-2).
func dialogHint() string {
	return i18n.T("tui.dialog.hint", " Esc: cancel  Ctrl-C: block dialogs  Ctrl-Q: quit ")
}

// jsDialogRequest is the engine's OnJSDialog: it runs on the page's
// goroutine and blocks until the user answers (or the page closes).
func (a *app) jsDialogRequest(t *tabState, r engine.DialogRequest) engine.DialogResult {
	if t.noDialogs.Load() {
		return engine.DialogResult{}
	}
	d := &jsDialog{kind: r.Kind, msg: r.Message, ed: newLineEditor(r.Default), reply: make(chan engine.DialogResult, 1)}
	if r.Origin != "" && r.Origin != "null" {
		d.origin = originText(r.Origin)
	}
	d.title = i18n.T("tui.dialog.page_says", "This page says")
	a.post(func() {
		switch {
		case t == a.tabState:
			a.showDialog(d)
		case a.tabIndex(t) < 0: // the tab was closed
			d.reply <- engine.DialogResult{}
		default:
			// a background tab: shown when it becomes current (one at a
			// time: the older one is dismissed)
			if old := t.waiting; old != nil && old.reply != nil {
				old.reply <- engine.DialogResult{}
			}
			t.waiting = d
			a.setStatus(i18n.T("tui.dialog.tab_has", "tab {n} has a dialog", "n", a.tabIndex(t)+1), false)
		}
	})
	select {
	case res := <-d.reply:
		return res
	case <-r.Closed:
		return engine.DialogResult{}
	}
}

func (a *app) showDialog(d *jsDialog) {
	if old := a.dialog; old != nil && old.reply != nil {
		if old.auth != nil && d.auth == nil {
			// a sign-in prompt waits behind a page's dialog
			a.authQueue = append([]*jsDialog{old}, a.authQueue...)
		} else {
			// one at a time: the older one is dismissed
			old.reply <- engine.DialogResult{}
		}
	}
	if a.mode == modeEdit {
		a.endEdit()
	}
	a.popup, a.area, a.prompt = nil, nil, nil
	d.shown = time.Now()
	a.dialog = d
	a.mode = modeDialog
}

func (a *app) closeDialog(res engine.DialogResult) {
	d := a.dialog
	a.dialog, a.mode = nil, modeNormal
	if d != nil && d.reply != nil {
		d.reply <- res
	}
	a.nextAuthDialog() // authprompt.go
}

func (a *app) dialogEvent(ev vt.Event) {
	d := a.dialog
	if d == nil {
		a.mode = modeNormal
		return
	}
	if ev.Kind == vt.EvMouse {
		return
	}
	ctrl := ev.Kind == vt.EvKey && ev.Key == vt.KeyRune && ev.Mod&vt.ModCtrl != 0
	if ctrl && ev.Rune == 'q' {
		// quit: works whatever the page does
		if d.reply != nil {
			a.noDialogs.Store(true)
		}
		a.closeDialog(engine.DialogResult{})
		a.quit = true
		return
	}
	if ctrl && ev.Rune == 'c' {
		// a page opening dialog after dialog cannot lock the user in:
		// Chromium's "prevent this page from creating additional
		// dialogs", until the user navigates (not when the page loads
		// its next document itself)
		if d.reply != nil {
			a.noDialogs.Store(true)
		}
		a.closeDialog(engine.DialogResult{})
		a.setStatus(i18n.T("tui.dialog.blocked", "dialogs from this page are blocked until you navigate"), false)
		return
	}
	if d.reply != nil && time.Since(d.shown) < dialogInputDelay && !(ev.Kind == vt.EvKey && ev.Key == vt.KeyEscape) {
		return // too soon after the dialog opened (Esc, which cancels, is fine)
	}
	if d.auth != nil {
		a.authEvent(ev) // authprompt.go
		return
	}
	if d.kind == "prompt" {
		if ev.Kind == vt.EvKey {
			switch ev.Key {
			case vt.KeyEnter:
				a.closeDialog(engine.DialogResult{OK: true, Value: d.ed.String()})
				return
			case vt.KeyEscape:
				a.closeDialog(engine.DialogResult{})
				return
			}
		}
		d.ed.key(ev)
		return
	}
	if ev.Kind != vt.EvKey {
		return
	}
	switch {
	case ev.Key == vt.KeyEnter, ev.Key == vt.KeyRune && (ev.Rune == 'y' || ev.Rune == 'Y'):
		a.closeDialog(engine.DialogResult{OK: true})
	case ev.Key == vt.KeyEscape, ev.Key == vt.KeyRune && (ev.Rune == 'n' || ev.Rune == 'N' || ev.Rune == 'c'):
		a.closeDialog(engine.DialogResult{})
	case ev.Key == vt.KeyRune && ev.Rune == 'q' && d.kind == "info":
		a.closeDialog(engine.DialogResult{})
	}
}

// wrapText splits s into lines of at most w cells (words wrapped, long
// words cut), at most maxLines lines.
func wrapText(s string, w, maxLines int) []string {
	w = max(1, w)
	var out []string
	for _, para := range strings.Split(s, "\n") {
		line, lw := []rune{}, 0
		flush := func() {
			out = append(out, string(line))
			line, lw = line[:0:0], 0
		}
		for _, word := range strings.Fields(para) {
			ww := textWidth(word)
			if lw > 0 && lw+1+ww > w {
				flush()
			}
			if lw > 0 {
				line = append(line, ' ')
				lw++
			}
			for _, r := range word {
				rw := max(1, vt.RuneWidth(r))
				if lw > 0 && lw+rw > w {
					flush()
				}
				line = append(line, r)
				lw += rw
			}
			if len(out) >= maxLines {
				return out[:maxLines]
			}
		}
		flush()
		if len(out) >= maxLines {
			return out[:maxLines]
		}
	}
	return out
}
