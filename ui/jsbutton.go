package ui

import (
	"encoding/json"
	"image"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"browser/a11y"
	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// JavaScript in the toolbar (a NoScript-like model). Scripts run by
// default (since 2026-12-23) unless the user chose another global tier
// in about:settings; two buttons right of the shield change that per
// site:
//
//   - the JavaScript button shows the current tab's trust tier (blocked:
//     a struck tile; first-party only: a half-filled tile; allowed: a
//     filled tile; dashed while the tier is for this tab only) with a
//     badge counting the scripts that did not run. A click (or
//     Ctrl+Shift+S) opens the tier popup (jstier.go): choosing a tier
//     applies it to the site in this tab ("temporary": kept until the
//     tab closes, also across a discard, never written to disk) and
//     reloads the page.
//   - the pin, enabled while the tab's choice differs from the saved one,
//     saves it as the site's profile override (Allow, First-party only or
//     Block): the same override the site information popup and
//     about:settings write, so all three agree. A click on a pressed pin
//     forgets the override (the page keeps its state as a temporary
//     choice). Private windows never save: their pin is disabled.
//
// The top-level page's site decides for the whole page, frames and
// third-party scripts included (engine/sitesettings.go); the key is
// profile.SiteKey, or "file:" for local files (temporary only). Internal
// pages never run web scripts: the button is disabled there. A one-time
// hint near the button explains it the first time a page has scripts off.

const jsBtnW = 30.0 // toolbar width of each of the JavaScript, pin and theme buttons

// tabJS holds a tab's temporary JavaScript choices (site key -> tier).
// Read by its engine page's loop through lookup.
type tabJS struct {
	mu   sync.Mutex
	tier map[string]profile.JSTier
}

func (j *tabJS) get(key string) (tier profile.JSTier, ok bool) {
	if key == "" {
		return profile.JSBlocked, false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	tier, ok = j.tier[key]
	return
}

func (j *tabJS) set(key string, tier profile.JSTier) {
	if key == "" {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.tier == nil {
		j.tier = map[string]profile.JSTier{}
	}
	if _, had := j.tier[key]; had || len(j.tier) < profile.MaxSiteOverrides {
		j.tier[key] = tier
	}
}

func (j *tabJS) del(key string) {
	j.mu.Lock()
	delete(j.tier, key)
	j.mu.Unlock()
}

// lookup is engine.Config.SiteJSTier.
func (j *tabJS) lookup(top *url.URL) (profile.JSTier, bool) { return j.get(jsKey(top)) }

// jsKey is the key of a page's JavaScript choice: its site key, "file:"
// for local files, "" when the page has none (internal, data: pages).
func jsKey(u *url.URL) string {
	if k := profile.SiteKey(u); k != "" {
		return k
	}
	if u != nil && strings.EqualFold(u.Scheme, "file") {
		return "file:"
	}
	return ""
}

// jsConfigure wires a tab's engine page (browser.go newEnginePage).
func (b *Browser) jsConfigure(t *tab, cfg *engine.Config) {
	cfg.SiteJSTier = t.js.lookup
	cfg.OnScriptsBlocked = func(int) { t.post(func(b *Browser) { b.dirtyCh = true }) }
}

// jsView is the JavaScript state of a tab, as the buttons show it.
type jsView struct {
	usable     bool           // the page has a site: the button acts
	key        string         // jsKey of the page
	tier       profile.JSTier // the tab's choice, else the saved one
	saved      profile.JSTier // the saved choice (site override, else the global default)
	on         bool           // some scripts run: tier is not blocked
	temp       bool           // the tab's choice differs from the saved one
	remembered bool           // the site has an override in the profile
	scripts    int            // scripts that did not run on the current page
	canSave    bool           // the pin may save or forget (not private, a real site)
}

func (b *Browser) jsViewOf(t *tab) jsView {
	var v jsView
	prof := b.tabProfile(t)
	if t == nil || prof == nil {
		return v
	}
	u, err := url.Parse(t.url)
	if err != nil {
		return v
	}
	v.key = jsKey(u)
	if v.key == "" {
		return v
	}
	v.usable = true
	ps := prof.Prefs()
	v.saved = ps.For(u).JSTier
	if ss, ok := ps.Site(v.key); ok && v.key != "file:" {
		v.remembered = ss.JavaScript != profile.ToggleDefault
	}
	v.tier = v.saved
	if tier, ok := t.js.get(v.key); ok {
		v.tier = tier
		v.temp = tier != v.saved
	}
	v.on = v.tier != profile.JSBlocked
	if v.tier != profile.JSAllowed && t.page != nil {
		// the count of the page as loaded (not one made under another tier)
		if tier, n, known := t.page.JavaScriptTier(); known && tier == v.tier {
			v.scripts = n
		}
	}
	v.canSave = !b.isTabPrivate(t) && v.key != "file:"
	return v
}

// pinEnabled reports whether the pin acts: save a temporary choice, or
// forget a saved one.
func (v jsView) pinEnabled() bool {
	return v.canSave && (v.temp || v.remembered)
}

// jsShown reports whether the JavaScript buttons are in the toolbar (not
// when scripting is off for the whole run: -js=false).
func (b *Browser) jsShown() bool { return b.cfg.Scripting && b.prof != nil }

// jsSpace is the toolbar width of the JavaScript, pin and theme buttons.
func (b *Browser) jsSpace() float64 {
	if b.jsShown() {
		return 3 * jsBtnW
	}
	return jsBtnW // the theme button alone
}

// jsButtonRect returns the rectangle of "js", "jspin" or "theme", right
// of the shield (toolbar_layout.go; empty while not in the toolbar).
func (b *Browser) jsButtonRect(name string) geom.Rect {
	switch name {
	case "js":
		return b.toolbarItemRect(tbJS)
	case "jspin":
		return b.toolbarItemRect(tbPin)
	case "theme":
		return b.toolbarItemRect(tbTheme)
	}
	return geom.Rect{}
}

// jsButtonAt returns the button at a chrome point ("" if none).
func (b *Browser) jsButtonAt(pt geom.Point) string {
	if !b.chromeShown() {
		return ""
	}
	names := []string{"theme"}
	if b.jsShown() {
		names = []string{"js", "jspin", "theme"}
	}
	for _, n := range names {
		if b.jsButtonRect(n).Contains(pt) {
			return n
		}
	}
	return ""
}

// jsActivate runs a click (or Enter on the focused button) on one of the
// buttons; false if name is not one of them.
func (b *Browser) jsActivate(name string) bool {
	switch name {
	case "js":
		b.jsOpenPopup(b.acc.kfocus == "js") // jstier.go: the tier popup
	case "jspin":
		b.jsPin(b.cur())
	case "theme":
		b.togglePopup(popupTheme) // themebutton.go
	default:
		return false
	}
	b.dirtyCh = true
	return true
}

// jsPin saves the tab's choice as the site's override, or forgets the
// saved override (the page keeps its state for this tab).
func (b *Browser) jsPin(t *tab) {
	v := b.jsViewOf(t)
	if !v.usable || !v.pinEnabled() {
		return
	}
	ps := b.prof.Prefs()
	b.jsHintDone()
	if v.temp {
		if ps.SetSiteJSTier(v.key, v.tier) == nil {
			t.js.del(v.key)
		}
		return
	}
	ps.UpdateSite(v.key, func(s *profile.SiteSettings) { s.JavaScript = profile.ToggleDefault })
	u, _ := url.Parse(t.url)
	if ps.For(u).JSTier != v.tier {
		t.js.set(v.key, v.tier) // unchanged until the tab closes
	}
}

// jsTooltip is the tooltip and accessible description of a button.
func (b *Browser) jsTooltip(name string) string {
	v := b.jsViewOf(b.cur())
	switch name {
	case "js":
		if !v.usable {
			return i18n.T("jsbutton.internal", "JavaScript: browser pages don't run web scripts")
		}
		state, key := jsTierName(v.tier), accelLabel(true, jsShortcutKey) // jstier.go
		switch {
		case v.temp && v.scripts > 0:
			return i18n.T("jsbutton.tip_tab_n", "JavaScript {state} on this site in this tab: {n, plural, one {# script} other {# scripts}} did not run. Click to choose ({key})", "state", state, "n", v.scripts, "key", key)
		case v.temp:
			return i18n.T("jsbutton.tip_tab", "JavaScript {state} on this site in this tab. Click to choose ({key})", "state", state, "key", key)
		case v.scripts > 0:
			return i18n.T("jsbutton.tip_n", "JavaScript {state} on this site: {n, plural, one {# script} other {# scripts}} did not run. Click to choose ({key})", "state", state, "n", v.scripts, "key", key)
		}
		return i18n.T("jsbutton.tip", "JavaScript {state} on this site. Click to choose ({key})", "state", state, "key", key)
	case "jspin":
		switch {
		case !v.usable:
			return i18n.T("jsbutton.pin_remember", "Remember the JavaScript choice")
		case !v.canSave && b.isTabPrivate(b.cur()):
			return i18n.T("jsbutton.pin_private", "Choices are not remembered in private windows")
		case !v.canSave:
			return i18n.T("jsbutton.pin_files", "Choices for local files are not remembered")
		case v.temp && v.tier == profile.JSAllowed:
			return i18n.T("jsbutton.pin_allow", "Always allow JavaScript on {site}", "site", v.key)
		case v.temp && v.tier == profile.JSFirstParty:
			return i18n.T("jsbutton.pin_first_party", "Always allow only first-party JavaScript on {site}", "site", v.key)
		case v.temp:
			return i18n.T("jsbutton.pin_block", "Always block JavaScript on {site}", "site", v.key)
		case v.remembered:
			return i18n.T("jsbutton.pin_forget", "JavaScript always {state} on {site}. Click to forget", "state", jsTierName(v.tier), "site", v.key)
		}
		return i18n.T("jsbutton.pin_nothing", "Remember the JavaScript choice (nothing to remember yet)")
	case "theme":
		return b.themeTooltip() // themebutton.go
	}
	return ""
}

// jsName is the accessible name of a button.
func (b *Browser) jsName(name string) string {
	v := b.jsViewOf(b.cur())
	switch name {
	case "js":
		switch {
		case !v.usable:
			return i18n.T("jsbutton.name_unavailable", "JavaScript: not available")
		case v.temp:
			return i18n.T("jsbutton.name_tab", "JavaScript: {state} in this tab", "state", jsTierName(v.tier)) // jstier.go
		}
		return i18n.T("jsbutton.name", "JavaScript: {state}", "state", jsTierName(v.tier))
	case "jspin":
		return i18n.T("jsbutton.pin_name", "Remember JavaScript choice for this site")
	}
	return b.themeName()
}

// --- painting ---

// paintJSButtons draws the JavaScript, pin and theme buttons (paintChrome).
func (b *Browser) paintJSButtons(p *painter) {
	if !b.chromeShown() {
		return
	}
	b.paintThemeButton(p) // themebutton.go
	if !b.jsShown() {
		return
	}
	v := b.jsViewOf(b.cur())
	// JavaScript button
	r := b.jsButtonRect("js")
	if v.usable && (b.hoverBtn == "js" || b.pop.kind == popupJS) {
		p.round(r.Inset(1, 1, 1, 1), 14, colHover)
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	paintJSGlyph(p, cx, cy, v)
	if v.usable && v.tier != profile.JSAllowed && v.scripts > 0 {
		label := strconv.Itoa(v.scripts)
		if v.scripts > 99 {
			label = "99+"
		}
		old := p.size
		p.size = 9.5
		tw := p.measure(label)
		bw := max(tw+6, 13)
		br := geom.RectXYWH(r.Max.X-bw+2, r.Max.Y-13, bw, 12)
		p.round(br.Inset(-1, -1, -1, -1), 7, colToolbar)
		p.round(br, 6, colBadge)
		p.text(label, br.Min.X+(bw-tw)/2, br.Max.Y-3, 0, colOnBadge)
		p.size = old
	}
	// pin
	r = b.jsButtonRect("jspin")
	if r.Empty() {
		return // hidden by the user (toolbar_custom.go)
	}
	en := v.usable && v.pinEnabled()
	if en && b.hoverBtn == "jspin" {
		p.round(r.Inset(1, 1, 1, 1), 14, colHover)
	}
	col := colIconOff
	switch {
	case en && v.remembered && !v.temp:
		col = colFocus
	case en:
		col = colIcon
	}
	paintPinGlyph(p, r.Min.X+r.W()/2, r.Min.Y+r.H()/2, v.remembered && !v.temp && v.canSave, col)
}

// paintJSGlyph draws the JavaScript state centred at cx, cy: a struck
// "JS" tile while blocked, a half-filled accent tile while first-party
// only, a dashed accent tile with a corner dot while allowed for this tab
// only (first-party only for this tab: dashed and dotted too), a filled
// accent tile while allowed by the saved choice.
func paintJSGlyph(p *painter, cx, cy float64, v jsView) {
	tile := geom.RectXYWH(cx-9, cy-8, 18, 16)
	old := p.size
	defer func() { p.size = old }()
	p.size = 9.5
	label := "JS"
	tw := p.measure(label)
	base := tile.Min.Y + 11.5
	switch {
	case !v.usable:
		p.strokeRound(tile.Inset(0.75, 0.75, 0.75, 0.75), 3, 1.3, colIconOff)
		p.text(label, cx-tw/2, base, 0, colIconOff)
	case !v.on:
		col := colIcon
		if v.temp {
			col = colWarn // blocked here although the site is allowed
		}
		p.strokeRound(tile.Inset(0.75, 0.75, 0.75, 0.75), 3, 1.3, col)
		p.text(label, cx-tw/2, base, 0, col)
		p.line(tile.Min.X-1, tile.Max.Y+1, tile.Max.X+1, tile.Min.Y-1, 2.6, colToolbar)
		p.line(tile.Min.X-1, tile.Max.Y+1, tile.Max.X+1, tile.Min.Y-1, 1.4, col)
	case v.tier == profile.JSFirstParty:
		paintJSFirstParty(p, tile, base, v.temp) // jstier.go
	case v.temp:
		// dashed outline: for this tab only
		var path gfx.Path
		in := tile.Inset(0.75, 0.75, 0.75, 0.75)
		path.RoundRect(in.Min.X, in.Min.Y, in.W(), in.H(), gfx.UniformRadii(3))
		p.c.Stroke(&path, gfx.StrokeStyle{Width: 1.4, Dash: jsTempDash}, colFocus)
		p.text(label, cx-tw/2, base, 0, colFocus)
		paintJSTempDot(p, tile)
	default:
		p.round(tile, 3, colFocus)
		p.text(label, cx-tw/2, base, 0, colOnAccent)
	}
}

// jsTempDash is the outline dash of a choice for this tab only.
var jsTempDash = []float64{4, 2.5}

// paintJSTempDot marks a choice for this tab only with a dot on the
// tile's top right corner: the dashed outline alone is hard to tell from
// a solid one on 1x displays.
func paintJSTempDot(p *painter, tile geom.Rect) {
	d := geom.RectXYWH(tile.Max.X-3.5, tile.Min.Y-2.5, 6, 6)
	p.round(d.Inset(-1.2, -1.2, -1.2, -1.2), 4.2, colToolbar)
	p.round(d, 3, colFocus)
}

// paintPinGlyph draws a 16px push pin centred at cx, cy (filled when
// pressed).
func paintPinGlyph(p *painter, cx, cy float64, filled bool, col gfx.Paint) {
	// head, collar and needle, tilted like Chromium's pin icon
	var head gfx.Path
	head.MoveTo(cx-3.5, cy-7)
	head.LineTo(cx+3.5, cy-7)
	head.LineTo(cx+2.5, cy-1.5)
	head.LineTo(cx+5, cy+1.5)
	head.LineTo(cx-5, cy+1.5)
	head.LineTo(cx-2.5, cy-1.5)
	head.Close()
	if filled {
		p.c.Fill(&head, gfx.NonZero, col)
	} else {
		p.c.Stroke(&head, gfx.StrokeStyle{Width: 1.4, Join: gfx.RoundJoin}, col)
	}
	p.line(cx, cy+1.5, cx, cy+8, 1.5, col)
}

// --- tooltip and first-run hint ---

// jsHintText is the one-time hint shown near the JavaScript button.
func jsHintText() string {
	return i18n.T("jsbutton.hint", "JavaScript is off. Click to choose what runs on a site; pin to remember.")
}

// jsUIState is the overlay state (Browser.jsui).
type jsUIState struct {
	shown    image.Rectangle // device rectangle of the overlay drawn last
	shownKey string
	hintOff  bool      // hint dismissed in this run (or read as seen)
	hintRead bool      // the profile's "seen" flag was read
	hintRect geom.Rect // chrome px, while the hint shows
	hintX    geom.Rect // its close button
	opener   *tab      // the tab opening tabs now (jstier.go jsFromOpener)
}

// hintsKey is the profile extra section of one-time UI hints.
const hintsKey = "uiHints"

// mainPrefs is the regular profile's store: chrome controls that change
// a global setting (theme, Force dark, bookmarks bar, toolbar, side tabs,
// spelling, print options, cookie-banner lists, caret browsing, UI hints)
// write it from a private window too, and the private windows' profile
// follows it (profile.LinkRegular). Per-site choices (site information,
// JavaScript pins, per-site zoom, permissions) stay in b.prof.
func (b *Browser) mainPrefs() *profile.PrefStore {
	if b.app != nil && b.app.prof != nil {
		return b.app.prof.Prefs()
	}
	if b.prof != nil {
		return b.prof.Prefs()
	}
	return nil
}

// jsHintWanted reports whether the first-run hint shows now: the current
// page has scripts off and the hint was never dismissed.
func (b *Browser) jsHintWanted() bool {
	st := &b.jsui
	if st.hintOff || !b.jsShown() || !b.chromeShown() || b.popupOpen() {
		return false
	}
	if !st.hintRead {
		st.hintRead = true
		if ps := b.mainPrefs(); ps != nil {
			var m map[string]bool
			if json.Unmarshal(ps.Extra(hintsKey), &m) == nil && m["jsButton"] {
				st.hintOff = true
				return false
			}
		}
	}
	t := b.cur()
	if t == nil || t.loading || showsPDFViewer(t) {
		return false // the PDF viewer runs no web scripts: nothing to teach
	}
	v := b.jsViewOf(t)
	return v.usable && v.tier == profile.JSBlocked && !v.temp
}

// showsPDFViewer reports whether t shows the built-in PDF viewer (the
// engine's ShowsPDFViewer, when it has one).
func showsPDFViewer(t *tab) bool {
	if t == nil || t.page == nil {
		return false
	}
	v, ok := any(t.page).(interface{ ShowsPDFViewer() bool })
	return ok && v.ShowsPDFViewer()
}

// chromeModal reports whether a modal overlay covers the page (print
// preview, the save dialog, a page dialog): tooltips and the first-run
// hint stay away from it.
func (b *Browser) chromeModal() bool {
	if b.dl.save != nil {
		return true
	}
	t := b.cur()
	return t != nil && (t.print != nil || t.dialog != nil)
}

// jsHintDone dismisses the hint for good (the user used the buttons or
// closed it).
func (b *Browser) jsHintDone() {
	st := &b.jsui
	if st.hintOff {
		return
	}
	st.hintOff, st.hintRead = true, true
	b.dirtyCh = true
	ps := b.mainPrefs()
	if ps == nil {
		return
	}
	var m map[string]bool
	if json.Unmarshal(ps.Extra(hintsKey), &m) != nil || m == nil {
		m = map[string]bool{}
	}
	if len(m) < 64 {
		m["jsButton"] = true
	}
	if data, err := json.Marshal(m); err == nil {
		go ps.SetExtra(hintsKey, data) // a disk write: off the UI goroutine
	}
}

// tipEdgeInset keeps tooltips off the window's right edge, where the
// page's scrollbar is (chrome px).
const tipEdgeInset = 14.0

// chromeOverlayOpen reports whether a chrome bubble, menu or overlay
// (other than b.pop, checked separately) is covering the top of the page.
func (b *Browser) chromeOverlayOpen() bool {
	return b.fx.edit != nil || b.fx.menu != nil || b.dl.open || b.pw.bubble != nil || b.tx.search != nil || b.tx.editor != nil
}

// paintJSOverlay draws the tooltip of a hovered JavaScript, pin or theme
// button, or the first-run hint, below the toolbar, when it changed or
// dirty (device px) overlaps it; it erases the old one first. Returns
// the device rectangle drawn.
func (b *Browser) paintJSOverlay(dirty image.Rectangle) image.Rectangle {
	st := &b.jsui
	text, hint := "", false
	var anchor geom.Rect
	switch {
	case !b.chromeShown() || b.popupOpen() || b.chromeModal() || b.chromeOverlayOpen():
	case b.hoverBtn == "js" || b.hoverBtn == "jspin" || b.hoverBtn == "theme":
		text, anchor = b.jsTooltip(b.hoverBtn), b.jsButtonRect(b.hoverBtn)
	case b.toolbarTipReady(&text, &anchor): // toolbar_layout.go: the other buttons
	case b.jsHintWanted():
		text, anchor, hint = jsHintText(), b.jsButtonRect("js"), true
	}
	key := ""
	if text != "" {
		key = text + "|" + strconv.Itoa(int(anchor.Min.X)) + "|" + strconv.Itoa(b.ch)
	}
	if key == st.shownKey && (st.shown.Empty() || !dirty.Overlaps(st.shown)) {
		return image.Rectangle{}
	}
	var out image.Rectangle
	if !st.shown.Empty() && key != st.shownKey {
		out = b.paintPageRect(st.shown.Sub(b.pageOrigin())) // vtabs.go
	}
	st.shown, st.shownKey, st.hintRect, st.hintX = image.Rectangle{}, key, geom.Rect{}, geom.Rect{}
	if text == "" {
		return out
	}
	p := b.painter(b.buf)
	old := p.size
	p.size = 12
	defer func() { p.size = old }()
	top := float64(b.ch)/b.scale + 6
	// keep clear of the page's scrollbar at the right edge, and of the
	// assistant panel (its header is right under the toolbar)
	right := b.uiW() - tipEdgeInset
	if b.assistW() > 0 {
		right = b.assistRect().Min.X - tipEdgeInset
	}
	tw := math.Max(0, math.Min(p.measure(text), right-44))
	w := tw + 16
	if hint {
		w += 22 // close button
	}
	h := 26.0
	x := math.Max(4, math.Min(anchor.Max.X-w, right-w))
	if !hint {
		x = math.Max(4, math.Min(anchor.Min.X+anchor.W()/2-w/2, right-w))
	}
	if hint && tw < 120 {
		// no room for the hint left of the panel: it waits
		st.shown, st.shownKey = image.Rectangle{}, ""
		return out
	}
	r := geom.RectXYWH(x, top, w, h)
	if hint {
		// a pointer toward the button
		var tip gfx.Path
		ax := math.Max(r.Min.X+8, math.Min(anchor.Min.X+anchor.W()/2, r.Max.X-8))
		tip.MoveTo(ax-6, r.Min.Y+0.5)
		tip.LineTo(ax, r.Min.Y-5)
		tip.LineTo(ax+6, r.Min.Y+0.5)
		tip.Close()
		p.round(r, 6, colFocus)
		p.c.Fill(&tip, gfx.NonZero, colFocus)
		p.text(text, r.Min.X+8, p.baseline(r.Min.Y, h), tw, colOnAccent)
		xr := geom.RectXYWH(r.Max.X-22, r.Min.Y+3, 20, 20)
		p.cross(xr.Min.X+10, xr.Min.Y+10, 4, 1.4, colOnAccent)
		st.hintRect, st.hintX = r, xr
		r = r.Inset(-6, 0, 0, 0) // the pointer
	} else {
		p.round(r, 4, colToast)
		p.text(text, r.Min.X+8, p.baseline(r.Min.Y, h), tw, colToastText)
	}
	dev := image.Rect(int(math.Floor((r.Min.X-1)*b.scale)), int(math.Floor((r.Min.Y-1)*b.scale)),
		int(math.Ceil((r.Max.X+1)*b.scale)), int(math.Ceil((r.Max.Y+1)*b.scale))).Intersect(image.Rect(0, b.ch, b.w, b.h))
	st.shown = dev
	return out.Union(dev)
}

// jsHintMouse handles a click on the first-run hint (it covers the page):
// the close button, or the hint itself, dismisses it for good. It also
// drops the toolbar hover when the pointer moves into the page.
func (b *Browser) jsHintMouse(e platform.MouseEvent) bool {
	st := &b.jsui
	if (e.Y >= b.ch || e.Kind == platform.MouseLeave) && b.hoverBtn != "" && b.pressBtn == "" {
		// the pointer left the toolbar: no button stays hovered (and no
		// tooltip stays up)
		b.hoverBtn, b.dirtyCh = "", true
	}
	if st.hintRect.Empty() || st.hintOff {
		return false
	}
	pt := geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)
	if !st.hintRect.Contains(pt) {
		return false
	}
	if e.Kind == platform.MouseUp && e.Button == platform.ButtonLeft {
		b.jsHintDone()
	}
	return true
}

// jsAX returns the accessibility nodes of the buttons (a11y.go).
func (b *Browser) jsAX(btn func(id a11y.NodeID, item, name string, enabled bool, r geom.Rect) a11y.Node) []a11y.Node {
	var out []a11y.Node
	if b.jsShown() {
		v := b.jsViewOf(b.cur())
		js := btn(axJS, "js", b.jsName("js"), v.usable, b.jsButtonRect("js"))
		js.HasPopup = "menu" // the tier popup (jstier.go)
		js.States |= a11y.StateHasPopup
		if b.pop.kind == popupJS {
			js.States |= a11y.StateExpanded
		} else {
			js.States |= a11y.StateCollapsed
		}
		js.Description = b.jsTooltip("js")
		js.KeyShortcuts = accelLabel(true, jsShortcutKey) // jstier.go
		pin := btn(axJSPin, "jspin", b.jsName("jspin"), v.usable && v.pinEnabled(), b.jsButtonRect("jspin"))
		pin.Role = a11y.RoleToggleButton
		pin.States |= a11y.StatePressable
		if v.remembered && !v.temp {
			pin.States |= a11y.StatePressed
		}
		pin.Description = b.jsTooltip("jspin")
		out = append(out, js)
		if !b.jsButtonRect("jspin").Empty() { // not hidden (toolbar_custom.go)
			out = append(out, pin)
		}
	}
	if b.jsButtonRect("theme").Empty() {
		return out // hidden or collapsed into the menu
	}
	th := btn(axTheme, "theme", b.themeName(), true, b.jsButtonRect("theme"))
	th.HasPopup = "menu"
	th.States |= a11y.StateHasPopup
	if b.pop.kind == popupTheme {
		th.States |= a11y.StateExpanded
	} else {
		th.States |= a11y.StateCollapsed
	}
	th.Description = b.themeTooltip()
	return append(out, th)
}

// a11y node ids of the buttons (a11y.go's fixed ids)
const (
	axJS    a11y.NodeID = 24
	axJSPin a11y.NodeID = 25
	axTheme a11y.NodeID = 26
)
