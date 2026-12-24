package ui

import (
	"errors"
	"sync"

	"browser/a11y"
	"browser/internal/geom"
	"browser/internal/i18n"
)

// The "profile in use" bar. When cmd/browser finds the profile held by
// another instance that does not take a hand-off (closing, hung or
// crashed) and the lock wait runs out, the run uses a temporary private
// profile (Config.ProfileInUse names the directory). The first window
// then shows the session bar (sessionbar.go, kind
// sessionBarProfileInUse): "Your profile is in use by another Ombrine
// window. This is a temporary private session: nothing will be saved."
//
//   - "Try again" calls Config.RetryProfile off the UI goroutine (it
//     waits briefly for the lock). On success every window closes and Run
//     returns ErrReopenProfile: the caller runs again on the profile
//     (nothing of the temporary session is kept, as on Android). On
//     failure the bar says the profile is still in use.
//   - "Continue in a temporary session" and the close button hide the
//     bar.

// ErrReopenProfile is returned by Run after a successful "Try again" on
// the profile-in-use bar: the caller holds the profile now and runs the
// browser again on it.
var ErrReopenProfile = errors.New("ui: the profile is free: run again on it")

var reopenApps sync.Map // *app -> true: Run returns ErrReopenProfile

func reopenRequested(a *app) bool {
	if a == nil {
		return false
	}
	_, ok := reopenApps.LoadAndDelete(a)
	return ok
}

// accessibility id of the bar's second button
const axSessBarBtn2 a11y.NodeID = 63

// showProfileInUse shows the bar in the first window of a run on a
// temporary profile that stands in for a locked one.
func (b *Browser) showProfileInUse() {
	if b.cfg.ProfileInUse == "" || b.cfg.RetryProfile == nil || b.cfg.AgentStdio != nil {
		return
	}
	b.sbar = &sessionBar{kind: sessionBarProfileInUse}
	b.updateChromeHeight()
	b.resizePage()
}

func profileInUseText(sb *sessionBar) (msg, button string) {
	button = i18n.T("common.retry", "Try again")
	switch {
	case sb.busy:
		msg = i18n.T("profilelock.opening", "Opening your profile…")
	case sb.failed:
		msg = i18n.T("profilelock.still_in_use", "Your profile is still in use. Close the other Ombrine window, then try again.")
	default:
		msg = i18n.T("profilelock.in_use", "Your profile is in use by another Ombrine window. This is a temporary private session: nothing will be saved.")
	}
	return msg, button
}

func profileInUseTemporary() string {
	return i18n.T("profilelock.continue_temporary", "Continue in a temporary session")
}

// sessionBarSecond is the "Continue in a temporary session" button,
// left of the close button.
func (b *Browser) sessionBarSecond(p *painter) geom.Rect {
	r := b.sessionBarRect()
	clsX := r.Max.X - 8 - 22
	w := p.measure(profileInUseTemporary()) + 2*sessionBtnPad
	return geom.RectXYWH(clsX-10-w, r.Min.Y+5, w, r.H()-10)
}

// paintSessionBarSecond draws the second button (outlined, as the
// secondary buttons of the other bars).
func (b *Browser) paintSessionBarSecond(p *painter) {
	r := b.sessionBarSecond(p)
	label := profileInUseTemporary()
	p.round(r, 4, colField)
	p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
	if b.sbar.hover == "sessbarbtn2" {
		p.round(r, 4, colHover)
	}
	p.text(label, r.Min.X+sessionBtnPad, p.baseline(r.Min.Y, r.H()), r.W(), colLink)
}

// profileInUseAction runs a button of the bar.
func (b *Browser) profileInUseAction(name string) {
	sb := b.sbar
	switch name {
	case "sessbarclose", "sessbarbtn2":
		b.hideSessionBar()
	case "sessbarbtn":
		if sb.busy || b.cfg.RetryProfile == nil {
			return
		}
		sb.busy, sb.failed = true, false
		b.dirtyCh = true
		retry := b.cfg.RetryProfile
		go func() {
			ok := retry()
			b.postUser(func() {
				if b.sbar == sb {
					sb.busy, sb.failed = false, !ok
					b.dirtyCh = true
				}
				if ok && b.app != nil {
					reopenApps.Store(b.app, true)
					b.app.quitAll()
				}
			})
		}()
	}
}
