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
	"browser/platform"
	"browser/profile"
)

// JavaScript in the toolbar (a NoScript-like model). The GUI's profile
// blocks scripts by default (cmd/browser openProfile,
// profile.PrefStore.SetJavaScriptDefault); two buttons right of the
// shield change that per site:
//
//   - the JavaScript button shows the current tab's state (blocked,
//     allowed for this tab only, allowed and saved) with a badge counting
//     the scripts that did not run. A click flips JavaScript for the site
//     in this tab ("temporary": kept until the tab closes, also across a
//     discard, never written to disk) and reloads the page.
//   - the pin, enabled while the tab's choice differs from the saved one,
//     saves it as the site's profile override (Allow or Block): the same
//     override the site information popup and about:settings write, so
//     all three agree. A click on a pressed pin forgets the override (the
//     page keeps its state as a temporary choice). Private windows never
//     save: their pin is disabled.
//
// The top-level page's site decides for the whole page, frames and
// third-party scripts included (engine/sitesettings.go); the key is
// profile.SiteKey, or "file:" for local files (temporary only). Internal
// pages never run web scripts: the button is disabled there. A one-time
// hint near the button explains it the first time a page has scripts off.

const jsBtnW = 30.0 // toolbar width of each of the JavaScript, pin and theme buttons

// tabJS holds a tab's temporary JavaScript choices (site key ->
// allowed). Read by its engine page's loop through lookup.
type tabJS struct {
	mu    sync.Mutex
	allow map[string]bool
}

func (j *tabJS) get(key string) (on, ok bool) {
	if key == "" {
		return false, false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	on, ok = j.allow[key]
	return
}

func (j *tabJS) set(key string, on bool) {
	if key == "" {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.allow == nil {
		j.allow = map[string]bool{}
	}
	if _, had := j.allow[key]; had || len(j.allow) < profile.MaxSiteOverrides {
		j.allow[key] = on
	}
}

func (j *tabJS) del(key string) {
	j.mu.Lock()
	delete(j.allow, key)
	j.mu.Unlock()
}

// lookup is engine.Config.SiteJavaScript.
func (j *tabJS) lookup(top *url.URL) (bool, bool) { return j.get(jsKey(top)) }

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
	cfg.SiteJavaScript = t.js.lookup
	cfg.OnScriptsBlocked = func(int) { t.post(func(b *Browser) { b.dirtyCh = true }) }
}

// jsView is the JavaScript state of a tab, as the buttons show it.
type jsView struct {
	usable     bool   // the page has a site: the button acts
	key        string // jsKey of the page
	on         bool   // scripts run (the tab's choice, else the saved one)
	saved      bool   // the saved choice (site override, else the global default)
	temp       bool   // the tab's choice differs from the saved one
	remembered bool   // the site has an override in the profile
	scripts    int    // scripts that did not run on the current page
	canSave    bool   // the pin may save or forget (not private, a real site)
}

func (b *Browser) jsViewOf(t *tab) jsView {
	var v jsView
	if t == nil || b.prof == nil {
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
	ps := b.prof.Prefs()
	v.saved = ps.For(u).JavaScript
	if ss, ok := ps.Site(v.key); ok && v.key != "file:" {
		v.remembered = ss.JavaScript != profile.ToggleDefault
	}
	v.on = v.saved
	if on, ok := t.js.get(v.key); ok {
		v.on = on
		v.temp = on != v.saved
	}
	if !v.on && t.page != nil {
		if blocked, n, known := t.page.JavaScriptState(); blocked && known {
			v.scripts = n
		}
	}
	v.canSave = !b.cfg.Private && v.key != "file:"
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
// of the shield.
func (b *Browser) jsButtonRect(name string) geom.Rect {
	ar := b.addressRect()
	x := ar.Max.X + starW + b.shieldSpace()
	i := 0
	switch name {
	case "jspin":
		i = 1
	case "theme":
		if b.jsShown() {
			i = 2
		}
	}
	return geom.RectXYWH(x+float64(i)*jsBtnW, tabH+(toolH-30)/2, jsBtnW-2, 30)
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
		b.jsToggle(b.cur())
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

// jsToggle flips JavaScript for the tab's site in this tab and reloads.
func (b *Browser) jsToggle(t *tab) {
	v := b.jsViewOf(t)
	if !v.usable || !b.jsShown() {
		return
	}
	on := !v.on
	if on == v.saved {
		t.js.del(v.key) // back to the saved choice
	} else {
		t.js.set(v.key, on)
	}
	b.jsHintDone()
	b.userAction(t).Reload()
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
		tg := profile.ToggleBlock
		if v.on {
			tg = profile.ToggleAllow
		}
		if ps.UpdateSite(v.key, func(s *profile.SiteSettings) { s.JavaScript = tg }) == nil {
			t.js.del(v.key)
		}
		return
	}
	ps.UpdateSite(v.key, func(s *profile.SiteSettings) { s.JavaScript = profile.ToggleDefault })
	u, _ := url.Parse(t.url)
	if ps.For(u).JavaScript != v.on {
		t.js.set(v.key, v.on) // unchanged until the tab closes
	}
}

// jsTooltip is the tooltip and accessible description of a button.
func (b *Browser) jsTooltip(name string) string {
	v := b.jsViewOf(b.cur())
	switch name {
	case "js":
		switch {
		case !v.usable:
			return "JavaScript: browser pages don't run web scripts"
		case v.on && v.temp:
			return "JavaScript allowed on this site in this tab. Click to block"
		case v.on:
			return "JavaScript allowed on this site. Click to block it in this tab"
		case v.temp:
			return "JavaScript blocked on this site in this tab. Click to allow"
		case v.scripts == 1:
			return "JavaScript blocked: 1 script did not run. Click to allow it in this tab"
		case v.scripts > 1:
			return "JavaScript blocked: " + strconv.Itoa(v.scripts) + " scripts did not run. Click to allow them in this tab"
		}
		return "JavaScript blocked on this site. Click to allow it in this tab"
	case "jspin":
		switch {
		case !v.usable:
			return "Remember the JavaScript choice"
		case !v.canSave && b.cfg.Private:
			return "Choices are not remembered in private windows"
		case !v.canSave:
			return "Choices for local files are not remembered"
		case v.temp && v.on:
			return "Always allow JavaScript on " + v.key
		case v.temp:
			return "Always block JavaScript on " + v.key
		case v.remembered && v.on:
			return "JavaScript always allowed on " + v.key + ". Click to forget"
		case v.remembered:
			return "JavaScript always blocked on " + v.key + ". Click to forget"
		}
		return "Remember the JavaScript choice (nothing to remember yet)"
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
		st := "blocked"
		switch {
		case !v.usable:
			st = "not available"
		case v.on && v.temp:
			st = "allowed in this tab"
		case v.on:
			st = "allowed"
		case v.temp:
			st = "blocked in this tab"
		}
		return "JavaScript: " + st
	case "jspin":
		return "Remember JavaScript choice for this site"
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
	if v.usable && b.hoverBtn == "js" {
		p.round(r.Inset(1, 1, 1, 1), 14, colHover)
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	paintJSGlyph(p, cx, cy, v)
	if v.usable && !v.on && v.scripts > 0 {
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
// "JS" tile while blocked, an outlined accent tile while allowed for
// this tab only, a filled accent tile while allowed by the saved choice.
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
	case v.temp:
		// dashed outline: for this tab only
		var path gfx.Path
		in := tile.Inset(0.75, 0.75, 0.75, 0.75)
		path.RoundRect(in.Min.X, in.Min.Y, in.W(), in.H(), gfx.UniformRadii(3))
		p.c.Stroke(&path, gfx.StrokeStyle{Width: 1.4, Dash: []float64{3, 2}}, colFocus)
		p.text(label, cx-tw/2, base, 0, colFocus)
	default:
		p.round(tile, 3, colFocus)
		p.text(label, cx-tw/2, base, 0, colOnAccent)
	}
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
const jsHintText = "JavaScript is off. Click to enable it for a site; pin to remember."

// jsUIState is the overlay state (Browser.jsui).
type jsUIState struct {
	shown    image.Rectangle // device rectangle of the overlay drawn last
	shownKey string
	hintOff  bool      // hint dismissed in this run (or read as seen)
	hintRead bool      // the profile's "seen" flag was read
	hintRect geom.Rect // chrome px, while the hint shows
	hintX    geom.Rect // its close button
}

// hintsKey is the profile extra section of one-time UI hints.
const hintsKey = "uiHints"

// mainPrefs is the regular profile's store (a private window's shares
// the run's regular profile for UI hints and the theme).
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
	if t == nil || t.loading {
		return false
	}
	v := b.jsViewOf(t)
	return v.usable && !v.on && !v.temp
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

// paintJSOverlay draws the tooltip of a hovered JavaScript, pin or theme
// button, or the first-run hint, below the toolbar, when it changed or
// dirty (device px) overlaps it; it erases the old one first. Returns
// the device rectangle drawn.
func (b *Browser) paintJSOverlay(dirty image.Rectangle) image.Rectangle {
	st := &b.jsui
	text, hint := "", false
	var anchor geom.Rect
	switch {
	case !b.chromeShown() || b.popupOpen():
	case b.hoverBtn == "js" || b.hoverBtn == "jspin" || b.hoverBtn == "theme":
		text, anchor = b.jsTooltip(b.hoverBtn), b.jsButtonRect(b.hoverBtn)
	case b.jsHintWanted():
		text, anchor, hint = jsHintText, b.jsButtonRect("js"), true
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
		out = b.paintPageRect(st.shown.Sub(image.Pt(0, b.ch)))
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
	tw := math.Min(p.measure(text), b.uiW()-40)
	w := tw + 16
	if hint {
		w += 22 // close button
	}
	h := 26.0
	x := math.Max(4, math.Min(anchor.Max.X-w, b.uiW()-w-4))
	if !hint {
		x = math.Max(4, math.Min(anchor.Min.X+anchor.W()/2-w/2, b.uiW()-w-4))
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
		js.Role = a11y.RoleToggleButton
		js.States |= a11y.StatePressable
		if v.on {
			js.States |= a11y.StatePressed
		}
		js.Description = b.jsTooltip("js")
		pin := btn(axJSPin, "jspin", b.jsName("jspin"), v.usable && v.pinEnabled(), b.jsButtonRect("jspin"))
		pin.Role = a11y.RoleToggleButton
		pin.States |= a11y.StatePressable
		if v.remembered && !v.temp {
			pin.States |= a11y.StatePressed
		}
		pin.Description = b.jsTooltip("jspin")
		out = append(out, js, pin)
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
