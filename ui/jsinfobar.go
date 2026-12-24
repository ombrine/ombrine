package ui

import (
	"strings"
	"time"

	"browser/a11y"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// The "This page needs JavaScript" bar. When the current tab's page has
// its scripts blocked and looks empty without them (engine
// Page.JavaScriptNeeded: an application shell, a "please enable
// JavaScript" page; engine/jsoff.go), a bar drawn by the browser under
// the toolbar offers:
//
//   - "Allow for this site": allows scripts and remembers it (the same
//     site override the JavaScript button's pin saves), then reloads;
//     "Allow in this tab" in private windows and for local files, which
//     never save;
//   - "Just this time": allows scripts for the site in this tab (the
//     JavaScript button's temporary choice), then reloads;
//   - a close button: hides the bar for this page (its URL without the
//     fragment, so a fragment change or a reload, e.g. a page's
//     <meta http-equiv=refresh>, does not bring it back).
//
// It is chrome (an overlay over the top of the page area, like the find
// bar), never part of the page's DOM, so the page can neither style,
// remove nor click it. As a page can imitate an overlay, the bar names
// the site its "Allow" applies to in browser-drawn text, and its two
// allow buttons ignore input for permInputDelay after the bar appears or
// moves (a click aimed at the page as the bar shows up, e.g. when a
// late image makes the engine decide the page is empty, does nothing). The engine wakes the UI through
// Config.OnScriptsBlocked (jsConfigure), and the state is read again from
// the page when painting, so a stale notification cannot show it.
//
// Both actions go through jsInfobarAllow, the one coupling point with the
// JavaScript button (jsbutton.go): a change to the button's model (trust
// tiers) changes that function only.

// The bar looks like the session infobar (sessionbar.go): the same
// height, button shape and close button.
const (
	jsBarH      = sessionBarH
	jsBarBtnH   = sessionBarH - 10
	jsBarCloseW = 22.0
	// jsBarNarrow: below this window width the buttons get short labels
	jsBarNarrow = 560.0
)

// jsBarState is the bar's interaction state (UI goroutine).
type jsBarState struct {
	hidden map[*tab]string // tab -> page URL (no fragment) whose bar the user closed
	hover  string          // button under the mouse
	press  string          // button pressed (activates on release over it)

	shown time.Time // when the bar was painted where it is now (input delay)
	box   geom.Rect // where it was painted
	doc   string    // for which page (jsBarDoc)
	tab   *tab      // in which tab
}

// jsBarDoc is the part of a page URL a closed bar is remembered for: the
// URL without its fragment.
func jsBarDoc(u string) string {
	if i := strings.IndexByte(u, '#'); i >= 0 {
		return u[:i]
	}
	return u
}

// jsBarEarly reports whether the bar's allow buttons still ignore input:
// it was not painted yet, or appeared, moved or changed page less than
// permInputDelay ago.
func (b *Browser) jsBarEarly() bool {
	return b.jsbar.shown.IsZero() || time.Since(b.jsbar.shown) < permInputDelay
}

// jsBarShown reports whether the bar shows for the current tab.
func (b *Browser) jsBarShown() bool {
	if !b.jsShown() || !b.chromeShown() {
		return false
	}
	t := b.cur()
	if t == nil || t.page == nil || !jsNeededOf(t) {
		return false
	}
	if u, ok := b.jsbar.hidden[t]; ok && u == jsBarDoc(t.url) {
		return false
	}
	v := b.jsViewOf(t)
	return v.usable && !v.on
}

// jsNeededOf reads the engine's empty-shell verdict for t's page (tests
// replace it).
var jsNeededOf = func(t *tab) bool { return t.page.JavaScriptNeeded() }

// jsBarRect is the bar: the full width of the window, right under the
// chrome.
func (b *Browser) jsBarRect() (geom.Rect, bool) {
	if !b.jsBarShown() {
		return geom.Rect{}, false
	}
	return geom.RectXYWH(0, b.chromeUIH(), b.uiW(), jsBarH), true
}

// jsBarMessage is the bar's message, naming the site first so that it
// stays visible when the text is cut.
func (b *Browser) jsBarMessage() string {
	v := b.jsViewOf(b.cur())
	switch v.key {
	case "":
		return i18n.T("jsinfobar.page_needs", "This page needs JavaScript")
	case "file:":
		return i18n.T("jsinfobar.file_needs", "This local file needs JavaScript")
	}
	return i18n.T("jsinfobar.site_needs", "{site} needs JavaScript to show this page", "site", v.key)
}

// jsBarLabels returns the texts of the bar's two action buttons.
func (b *Browser) jsBarLabels() (always, once string) {
	v := b.jsViewOf(b.cur())
	if !v.canSave {
		return i18n.T("jsinfobar.allow_tab", "Allow in this tab"), ""
	}
	return i18n.T("jsinfobar.allow_site", "Allow for this site"), i18n.T("jsinfobar.once", "Just this time")
}

// jsBarButtonLabels returns the labels painted on the bar's buttons for
// a bar r.W() wide: jsBarLabels, shortened in a narrow window so that the
// message keeps room for "needs JavaScript".
func (b *Browser) jsBarButtonLabels(w float64) (always, once string) {
	always, once = b.jsBarLabels()
	if w >= jsBarNarrow {
		return always, once
	}
	if once == "" {
		return i18n.T("jsinfobar.allow_tab_short", "Allow in tab"), ""
	}
	return i18n.T("jsinfobar.allow_site_short", "Allow site"), i18n.T("jsinfobar.once_short", "Once")
}

// jsBarFitMessage returns the longest form of the bar's message that fits
// in w chrome px (the site, then "needs JavaScript"), "" when none does:
// a word is never cut.
func (b *Browser) jsBarFitMessage(p *painter, w float64) string {
	full := b.jsBarMessage()
	cands := []string{full}
	if k := b.jsViewOf(b.cur()).key; k != "" && k != "file:" {
		cands = append(cands, i18n.T("jsinfobar.site_needs_short", "{site} needs JavaScript", "site", k))
	}
	cands = append(cands, i18n.T("jsinfobar.needs_short", "Needs JavaScript"))
	for _, s := range cands {
		if p.measure(s) <= w {
			return s
		}
	}
	return ""
}

// jsBarParts lays out the bar: the close button at the right, the action
// buttons left of it, the message in what remains.
func (b *Browser) jsBarParts(p *painter, r geom.Rect) (msg, always, once, closeR geom.Rect) {
	cy := r.Min.Y + (r.H()-jsBarBtnH)/2
	closeR = geom.RectXYWH(r.Max.X-8-jsBarCloseW, r.Min.Y+(r.H()-jsBarCloseW)/2, jsBarCloseW, jsBarCloseW)
	x := closeR.Min.X - 10
	la, lo := b.jsBarButtonLabels(r.W())
	if lo != "" {
		w := p.measure(lo) + 2*sessionBtnPad
		once = geom.RectXYWH(x-w, cy, w, jsBarBtnH)
		x = once.Min.X - 8
	}
	w := p.measure(la) + 2*sessionBtnPad
	always = geom.RectXYWH(x-w, cy, w, jsBarBtnH)
	msg = geom.RectXYWH(r.Min.X+38, r.Min.Y, always.Min.X-10-(r.Min.X+38), r.H())
	return
}

// jsBarHit returns the bar button at pt ("always", "once", "close"; ""
// elsewhere).
func (b *Browser) jsBarHit(pt geom.Point) string {
	r, ok := b.jsBarRect()
	if !ok || !r.Contains(pt) {
		return ""
	}
	_, always, once, closeR := b.jsBarParts(b.painter(nil), r)
	switch {
	case always.Contains(pt):
		return "always"
	case !once.Empty() && once.Contains(pt):
		return "once"
	case closeR.Contains(pt):
		return "close"
	}
	return ""
}

// jsBarMouse handles the mouse over the bar (browseMouse). True if
// consumed.
func (b *Browser) jsBarMouse(e platform.MouseEvent) bool {
	r, ok := b.jsBarRect()
	if !ok {
		if b.jsbar.hover != "" || b.jsbar.press != "" {
			b.jsbar.hover, b.jsbar.press = "", ""
		}
		return false
	}
	pt := b.devPt(e.X, e.Y)
	in := r.Contains(pt) && e.Kind != platform.MouseLeave
	h := ""
	if in {
		h = b.jsBarHit(pt)
	}
	if h != b.jsbar.hover {
		b.jsbar.hover = h
		b.fxDirty()
	}
	if !in {
		if e.Kind == platform.MouseUp {
			b.jsbar.press = ""
		}
		return false
	}
	switch e.Kind {
	case platform.MouseDown:
		if e.Button == platform.ButtonLeft {
			b.jsbar.press = h
			if h != "close" && b.jsBarEarly() {
				b.jsbar.press = "" // the input delay
			}
		}
	case platform.MouseUp:
		pressed := b.jsbar.press
		b.jsbar.press = ""
		if pressed != "" && pressed == h && e.Button == platform.ButtonLeft {
			b.jsBarAction(h)
		}
	}
	return true
}

// jsBarAction runs a bar button (also from the accessibility tree).
func (b *Browser) jsBarAction(name string) {
	t := b.cur()
	if t == nil {
		return
	}
	if (name == "always" || name == "once") && b.jsBarEarly() {
		return // the input delay (keyboard and accessibility activation too)
	}
	switch name {
	case "always":
		v := b.jsViewOf(t)
		b.jsInfobarAllow(t, v.canSave)
	case "once":
		b.jsInfobarAllow(t, false)
	case "close":
		if b.jsbar.hidden == nil {
			b.jsbar.hidden = map[*tab]string{}
		}
		for k := range b.jsbar.hidden {
			if !b.hasTab(k) {
				delete(b.jsbar.hidden, k) // closed tabs
			}
		}
		b.jsbar.hidden[t] = jsBarDoc(t.url)
	default:
		return
	}
	b.jsbar.hover, b.jsbar.press = "", ""
	b.dirtyCh = true
	b.fxDirty()
}

// jsInfobarAllow allows JavaScript for t's site and reloads, through
// the JavaScript button's tier model (jstier.go): remembered as the
// site's override when save (profile.PrefStore.SetSiteJSTier, what the
// pin saves), else for this tab only (jsSetTier, the popup's choice).
func (b *Browser) jsInfobarAllow(t *tab, save bool) {
	v := b.jsViewOf(t)
	if !v.usable || !b.jsShown() || v.on {
		return
	}
	if save && v.canSave && b.prof.Prefs().SetSiteJSTier(v.key, profile.JSAllowed) == nil {
		b.jsHintDone()
		if v = b.jsViewOf(t); v.tier != profile.JSAllowed {
			b.jsSetTier(t, profile.JSAllowed) // a tab choice still overrides it
			return
		}
		t.js.del(v.key)
		b.userAction(t).Reload()
		return
	}
	b.jsSetTier(t, profile.JSAllowed)
}

// paintJSBar draws the bar (paintBrowse).
func (b *Browser) paintJSBar(p *painter) {
	r, ok := b.jsBarRect()
	if !ok {
		b.jsbar.shown = time.Time{} // the next showing starts the input delay
		return
	}
	t := b.cur()
	if doc := jsBarDoc(t.url); b.jsbar.shown.IsZero() || r != b.jsbar.box || doc != b.jsbar.doc || t != b.jsbar.tab {
		b.jsbar.shown, b.jsbar.box, b.jsbar.doc, b.jsbar.tab = time.Now(), r, doc, t
	}
	p.rect(r, colToolbar)
	p.rect(geom.RectXYWH(r.Min.X, r.Max.Y-1, r.W(), 1), colBorder)
	msgR, always, once, closeR := b.jsBarParts(p, r)
	// an "i" in a circle
	cx, cy := r.Min.X+20, r.Min.Y+r.H()/2
	p.round(geom.RectXYWH(cx-8, cy-8, 16, 16), 8, colFocus)
	p.rect(geom.RectXYWH(cx-1, cy-1, 2, 6), colOnAccent)
	p.rect(geom.RectXYWH(cx-1, cy-5, 2, 2), colOnAccent)
	if msg := b.jsBarFitMessage(p, msgR.W()); msg != "" {
		p.text(msg, msgR.Min.X, p.baseline(msgR.Min.Y, msgR.H()), msgR.W(), colText)
	}
	la, lo := b.jsBarButtonLabels(r.W())
	p.round(always, 4, colFocus)
	if b.jsbar.hover == "always" {
		p.round(always, 4, colHover)
	}
	p.text(la, always.Min.X+sessionBtnPad, p.baseline(always.Min.Y, always.H()), 0, colOnAccent)
	if lo != "" {
		p.round(once, 4, colField)
		p.strokeRound(once.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		if b.jsbar.hover == "once" {
			p.round(once, 4, colHover)
		}
		p.text(lo, once.Min.X+sessionBtnPad, p.baseline(once.Min.Y, once.H()), 0, colLink)
	}
	if b.jsbar.hover == "close" {
		p.round(closeR, jsBarCloseW/2, colHover)
	}
	p.cross(closeR.Min.X+closeR.W()/2, closeR.Min.Y+closeR.H()/2, 4, 1.4, colTextDim)
	// keyboard focus (focus.go: the bar is an overlay, so it draws its own)
	switch b.acc.kfocus {
	case "jsbaralways":
		paintOuterFocusRing(p, always)
	case "jsbaronce":
		if !once.Empty() {
			paintOuterFocusRing(p, once)
		}
	case "jsbarclose":
		p.strokeRound(closeR.Inset(-1, -1, -1, -1), jsBarCloseW/2+1, 2, colFocus)
	}
}

// Accessibility tree ids of the bar.
const (
	axJSBar       a11y.NodeID = 70
	axJSBarAlways a11y.NodeID = 71
	axJSBarOnce   a11y.NodeID = 72
	axJSBarClose  a11y.NodeID = 73
)

// jsBarAXNodes adds the bar to the chrome tree (buildChrome). Its
// buttons activate through chromeActivate ("jsbar" + action).
func (b *Browser) jsBarAXNodes(btn axBtnFunc, kids []a11y.NodeID, rest []a11y.Node) ([]a11y.NodeID, []a11y.Node) {
	r, ok := b.jsBarRect()
	if !ok {
		return kids, rest
	}
	bar := a11y.Node{ID: axJSBar, Parent: axWindow, Role: a11y.RoleToolbar, Name: b.jsBarMessage(),
		NameFrom: a11y.NameFromAttribute, States: a11y.StateShowing | a11y.StateHorizontal, Bounds: b.dev(r)}
	_, always, once, closeR := b.jsBarParts(b.painter(nil), r)
	la, lo := b.jsBarLabels() // the full labels, also in a narrow window
	nodes := []a11y.Node{btn(axJSBarAlways, "jsbaralways", la, true, always)}
	if lo != "" {
		nodes = append(nodes, btn(axJSBarOnce, "jsbaronce", lo, true, once))
	}
	nodes = append(nodes, btn(axJSBarClose, "jsbarclose", i18n.T("common.close", "Close"), true, closeR))
	for i := range nodes {
		nodes[i].Parent = axJSBar
		bar.Children = append(bar.Children, nodes[i].ID)
	}
	return append(kids, axJSBar), append(append(rest, bar), nodes...)
}
