package ui

import (
	"browser/a11y"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// The session infobar: a bar at the bottom of the chrome, above the page,
// shown at startup after the last session ended uncleanly
// (sessionrestore.go). In "restore" mode the restored tabs have not
// loaded and the bar offers to show the last active tab; in the other
// modes it offers to restore the session's tabs (discarded: only the
// active one loads). The × closes it.

type sessionBarKind int

const (
	sessionBarCrash        sessionBarKind = iota // tabs restored without loading
	sessionBarOffer                              // offer to restore the session
	sessionBarProfileInUse                       // the profile is held by another instance (profilelocked.go)
)

const (
	sessionBarH   = 34.0
	sessionBtnPad = 12.0
)

// sessionBar is the infobar's state (Browser.sbar; nil: hidden).
type sessionBar struct {
	kind   sessionBarKind
	st     profile.SessionState // sessionBarOffer: the session to restore
	target *tab                 // sessionBarCrash: the tab that was active
	ntp    *tab                 // sessionBarCrash: the new tab page shown in front
	hover  string
	press  string
	busy   bool // sessionBarProfileInUse: a retry is running
	failed bool // sessionBarProfileInUse: the last retry found the profile still in use
}

// showSessionBar shows the infobar.
func (b *Browser) showSessionBar(kind sessionBarKind, st profile.SessionState, target *tab) {
	sb := &sessionBar{kind: kind, st: st, target: target}
	if kind == sessionBarCrash {
		sb.ntp = b.cur()
	}
	b.sbar = sb
	b.updateChromeHeight()
	b.resizePage()
}

// hideSessionBar closes the infobar.
func (b *Browser) hideSessionBar() {
	if b.sbar == nil {
		return
	}
	b.sbar = nil
	if b.pressBtn == "sessbar" {
		b.pressBtn = ""
	}
	b.updateChromeHeight()
	b.resizePage()
}

func (b *Browser) sessionBarShown() bool { return b.sbar != nil }

// sessionBarUIH is the bar's share of the chrome height (chrome px).
func (b *Browser) sessionBarUIH() float64 {
	if b.sessionBarShown() {
		return sessionBarH
	}
	return 0
}

// sessionBarRect is the bar in chrome px: right above the page (and above
// the agent bar when that is shown).
func (b *Browser) sessionBarRect() geom.Rect {
	return geom.RectXYWH(0, b.chromeUIH()-b.agentBarUIH()-sessionBarH, b.uiW(), sessionBarH)
}

func (sb *sessionBar) text() (msg, button string) {
	if sb.kind == sessionBarProfileInUse {
		return profileInUseText(sb)
	}
	if sb.kind == sessionBarOffer {
		return i18n.T("sessionbar.crashed", "The browser did not shut down correctly."), i18n.T("sessionbar.restore", "Restore tabs")
	}
	return i18n.T("sessionbar.restored", "The browser did not shut down correctly. Your tabs were restored without loading them."), i18n.T("sessionbar.show_last", "Show last tab")
}

// sessionBarButtons returns the bar's button and close rectangles.
func (b *Browser) sessionBarButtons(p *painter) (btn, cls geom.Rect) {
	r := b.sessionBarRect()
	_, label := b.sbar.text()
	cls = geom.RectXYWH(r.Max.X-8-22, r.Min.Y+(r.H()-22)/2, 22, 22)
	right := cls.Min.X - 10
	if b.sbar.kind == sessionBarProfileInUse {
		right = b.sessionBarSecond(p).Min.X - 8 // profilelocked.go
	}
	bw := p.measure(label) + 2*sessionBtnPad
	btn = geom.RectXYWH(right-bw, r.Min.Y+5, bw, r.H()-10)
	return btn, cls
}

// paintSessionBar draws the bar (from paintChrome).
func (b *Browser) paintSessionBar(p *painter) {
	sb := b.sbar
	if sb == nil || !b.chromeShown() {
		return
	}
	r := b.sessionBarRect()
	p.rect(r, colToolbar)
	p.rect(geom.RectXYWH(r.Min.X, r.Min.Y, r.W(), 1), colBorder)
	p.rect(geom.RectXYWH(r.Min.X, r.Max.Y-1, r.W(), 1), colBorder)
	btn, cls := b.sessionBarButtons(p)
	// warning mark: a filled circle with "!"
	cx, cy := r.Min.X+20, r.Min.Y+r.H()/2
	p.round(geom.RectXYWH(cx-8, cy-8, 16, 16), 8, colWarn)
	p.rect(geom.RectXYWH(cx-1, cy-5, 2, 6), colOnAccent)
	p.rect(geom.RectXYWH(cx-1, cy+3, 2, 2), colOnAccent)
	msg, label := sb.text()
	tx := r.Min.X + 38
	p.text(msg, tx, p.baseline(r.Min.Y, r.H()), btn.Min.X-tx-10, colText)
	p.round(btn, 4, colFocus)
	if sb.hover == "sessbarbtn" {
		p.strokeRound(btn.Inset(-1.5, -1.5, -1.5, -1.5), 5, 2, colFocusRing)
	}
	p.text(label, btn.Min.X+sessionBtnPad, p.baseline(btn.Min.Y, btn.H()), btn.W(), colOnAccent)
	if sb.hover == "sessbarclose" {
		p.round(cls, 11, colHover)
	}
	p.cross(cls.Min.X+11, cls.Min.Y+11, 4, 1.4, colTextDim)
	if sb.kind == sessionBarProfileInUse {
		b.paintSessionBarSecond(p) // profilelocked.go
	}
}

// sessionBarHit returns the bar control at pt (chrome px).
func (b *Browser) sessionBarHit(pt geom.Point) string {
	btn, cls := b.sessionBarButtons(b.painter(nil))
	switch {
	case btn.Contains(pt):
		return "sessbarbtn"
	case cls.Contains(pt):
		return "sessbarclose"
	case b.sbar.kind == sessionBarProfileInUse && b.sessionBarSecond(b.painter(nil)).Contains(pt):
		return "sessbarbtn2"
	}
	return ""
}

// sessionBarAction runs a bar control (mouse or assistive technology).
func (b *Browser) sessionBarAction(name string) {
	sb := b.sbar
	if sb == nil {
		return
	}
	if sb.kind == sessionBarProfileInUse {
		b.profileInUseAction(name) // profilelocked.go
		return
	}
	switch name {
	case "sessbarclose":
		b.hideSessionBar()
	case "sessbarbtn":
		b.hideSessionBar()
		if sb.kind == sessionBarOffer {
			ws := append([]profile.SessionWindow(nil), sb.st.Windows...)
			for i := range ws {
				ws[i].Closed = nil // already in the window's list
			}
			// the blank new tab the window started with gives way to the
			// restored tabs (no orphan "New Tab" at the front)
			var blank *tab
			if len(b.tabs) == 1 && isNewTabURL(b.tabs[0].url) && !b.tabs[0].back {
				blank = b.tabs[0]
			}
			b.restoreWindows(ws, false)
			if j := b.tabIndex(blank); blank != nil && j >= 0 && len(b.tabs) > 1 {
				b.closeTab(j)
			}
			return
		}
		if i := b.tabIndex(sb.target); i >= 0 {
			b.switchTab(i) // loads it (discard.go)
			if n := sb.ntp; n != nil && n != sb.target && isNewTabURL(n.url) {
				if j := b.tabIndex(n); j >= 0 {
					b.closeTab(j)
				}
			}
		}
	}
}

// sessionBarMouse handles the mouse over the bar. True if consumed.
func (b *Browser) sessionBarMouse(e platform.MouseEvent) bool {
	sb := b.sbar
	if sb == nil || !b.chromeShown() {
		return false
	}
	pt := b.devPt(e.X, e.Y)
	in := b.sessionBarRect().Contains(pt) && e.Kind != platform.MouseLeave
	if b.pressBtn != "" && b.pressBtn != "sessbar" {
		in = false // a press that started elsewhere
	}
	hit := ""
	if in {
		hit = b.sessionBarHit(pt)
	}
	if hit != sb.hover {
		sb.hover = hit
		b.dirtyCh = true
	}
	if !in {
		if b.pressBtn == "sessbar" && e.Kind == platform.MouseUp {
			b.pressBtn, sb.press = "", ""
		}
		return false
	}
	if b.hoverBtn != "" {
		b.hoverBtn = ""
		b.dirtyCh = true
	}
	switch e.Kind {
	case platform.MouseDown:
		if e.Button == platform.ButtonLeft {
			b.pressBtn, sb.press = "sessbar", hit
		}
	case platform.MouseUp:
		pr := sb.press
		b.pressBtn, sb.press = "", ""
		if e.Button == platform.ButtonLeft && pr != "" && pr == hit {
			b.sessionBarAction(hit)
		}
	}
	b.updateCursor()
	return true
}

// Accessibility node IDs of the bar.
const (
	axSessBar      a11y.NodeID = 60
	axSessBarBtn   a11y.NodeID = 61
	axSessBarClose a11y.NodeID = 62
)

// sessionBarAXNodes adds the bar to the chrome tree (buildChrome).
func (b *Browser) sessionBarAXNodes(btn axBtnFunc, kids []a11y.NodeID, rest []a11y.Node) ([]a11y.NodeID, []a11y.Node) {
	sb := b.sbar
	if sb == nil || !b.chromeShown() {
		return kids, rest
	}
	msg, label := sb.text()
	r := b.sessionBarRect()
	bar := a11y.Node{ID: axSessBar, Parent: axWindow, Role: a11y.RoleToolbar, Name: msg,
		NameFrom: a11y.NameFromAttribute, States: a11y.StateShowing | a11y.StateHorizontal, Bounds: b.dev(r)}
	br, cr := b.sessionBarButtons(b.painter(nil))
	bn := btn(axSessBarBtn, "sessbarbtn", label, true, br)
	cn := btn(axSessBarClose, "sessbarclose", i18n.T("common.close", "Close"), true, cr)
	bn.Parent, cn.Parent = axSessBar, axSessBar
	bar.Children = []a11y.NodeID{axSessBarBtn, axSessBarClose}
	if sb.kind == sessionBarProfileInUse {
		sn := btn(axSessBarBtn2, "sessbarbtn2", profileInUseTemporary(), true, b.sessionBarSecond(b.painter(nil)))
		sn.Parent = axSessBar
		bar.Children = []a11y.NodeID{axSessBarBtn, axSessBarBtn2, axSessBarClose}
		return append(kids, axSessBar), append(rest, bar, bn, sn, cn)
	}
	return append(kids, axSessBar), append(rest, bar, bn, cn)
}
