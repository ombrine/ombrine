package ui

import (
	"net/url"
	"slices"
	"strings"
	"time"

	"browser/a11y"
	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// The slow-3D bar. When the engine sees that a page's software WebGL is
// clearly struggling (engine/gpuhint.go: median frame interval over
// 50 ms for 4 s while the tab is visible; at most once per site per
// session, only in "Ask per site" mode, never on load), it calls
// Config.OnGPUHint and this bar, drawn by the browser under the toolbar
// like the JavaScript bar (jsinfobar.go), asks "This page's 3D graphics
// are slow. Use the GPU for <site>?":
//
//   - "Allow": stores the site's "Use GPU for 3D graphics" permission
//     (engine.SetGPUPermission; session-only in private windows, whose
//     permission prefs are in memory); the engine reloads the site's
//     WebGL tabs.
//   - "Don't ask again for this site": stores the refusal (block), which
//     also keeps the hint away in later sessions.
//   - the close button: hides the bar (the engine does not hint the site
//     again this session).
//
// It is never modal, takes no keys unless focused, ignores clicks on its
// buttons for permInputDelay after it appears or moves, names the site
// in browser-drawn text, and disappears when the tab leaves the site or
// the site gets a decision elsewhere. Not shown while the JavaScript bar
// is (they share the place). Text mode has no hook, hence no hint.

// The same bar also carries the hardware video prompt (hwvinfobar.go):
// each request has a kind; a tab shows one request at a time, the GPU
// hint first, and keeps the other queued until the first is answered or
// no longer applies.

// barKind is what a site bar request asks.
type barKind int

const (
	barGPU     barKind = iota // slow 3D: use the GPU (this file)
	barHWVideo                // video needs hardware decoding (hwvinfobar.go)
	barSpellDL                // a note without buttons but Close: a spelling dictionary downloads (spellcheck.go)
)

// gpuBarReq is one pending bar request.
type gpuBarReq struct {
	kind barKind
	site string   // the site the permission would be stored for
	top  string   // hardware video: the top-level site the request belongs to
	msg  []string // a note's text, longest form first (barSpellDL)
}

// barNoteKey is the key of a note bar for a tab's URL: its site, or the
// URL itself (internal pages); the note stays until closed or the tab
// leaves it.
func barNoteKey(raw string) string {
	if s := gpuSiteOfURL(raw); s != "" {
		return s
	}
	return raw
}

// isNote reports a bar that only informs (Close is its one button).
func (r gpuBarReq) isNote() bool { return r.kind == barSpellDL }

// gpuBarState is the bar's state (UI goroutine).
type gpuBarState struct {
	pending map[*tab][]gpuBarReq // tab -> requests (at most one per kind), the first valid one shown
	hover   string
	press   string
	shown   time.Time
	box     geom.Rect
	tab     *tab
}

// gpuConfigure wires the hint of t's page.
func (b *Browser) gpuConfigure(t *tab, cfg *engine.Config) {
	cfg.OnGPUHint = func(h engine.GPUHint) {
		t.postUser(func(b *Browser) { b.gpuGotHint(t, h) })
	}
}

// gpuGotHint records the engine's hint for t.
func (b *Browser) gpuGotHint(t *tab, h engine.GPUHint) {
	if !b.hasTab(t) || h.Site == "" {
		return
	}
	b.siteBarAdd(t, gpuBarReq{kind: barGPU, site: h.Site})
}

// siteBarAdd queues a bar request for t (replacing one of the same kind).
func (b *Browser) siteBarAdd(t *tab, r gpuBarReq) {
	if b.gpubar.pending == nil {
		b.gpubar.pending = map[*tab][]gpuBarReq{}
	}
	for k := range b.gpubar.pending {
		if !b.hasTab(k) {
			delete(b.gpubar.pending, k)
		}
	}
	l := b.gpubar.pending[t]
	l = slices.DeleteFunc(l, func(x gpuBarReq) bool { return x.kind == r.kind })
	l = append(l, r)
	slices.SortStableFunc(l, func(x, y gpuBarReq) int { return int(x.kind) - int(y.kind) })
	b.gpubar.pending[t] = l
	b.dirtyCh = true
	b.fxDirty()
}

// gpuSiteOfURL is the GPU permission key of a page URL.
func gpuSiteOfURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return profile.SiteKey(u)
}

// gpuGlobalPrefs is the store of the global GPU setting for t's pages.
func (b *Browser) gpuGlobalPrefs(t *tab) *profile.PrefStore {
	if b.prof == nil {
		return nil
	}
	return b.tabProfile(t).Prefs()
}

// gpuBarSite returns the site the bar shows for the current tab ("": no
// bar).
func (b *Browser) gpuBarSite() string {
	r, _ := b.gpuBarCur()
	return r.site
}

// gpuBarCur returns the request the bar shows for the current tab,
// dropping those that no longer apply.
func (b *Browser) gpuBarCur() (gpuBarReq, bool) {
	t := b.cur()
	if t == nil || len(b.gpubar.pending) == 0 || !b.chromeShown() || b.jsBarShown() || t.print != nil || t.dialog != nil {
		return gpuBarReq{}, false
	}
	l := b.gpubar.pending[t]
	for len(l) > 0 && !b.siteBarValid(t, l[0]) {
		l = l[1:] // left the site, or decided elsewhere
	}
	if len(l) == 0 {
		delete(b.gpubar.pending, t)
		return gpuBarReq{}, false
	}
	b.gpubar.pending[t] = l
	return l[0], true
}

// siteBarValid reports whether request r still applies to t.
func (b *Browser) siteBarValid(t *tab, r gpuBarReq) bool {
	if r.site == "" {
		return false
	}
	if r.kind == barHWVideo {
		return b.hwvBarValid(t, r) // hwvinfobar.go
	}
	if r.isNote() {
		return barNoteKey(t.url) == r.site
	}
	return gpuSiteOfURL(t.url) == r.site &&
		engine.EffectiveGPUMode(b.gpuGlobalPrefs(t)) == engine.GPUModeAsk &&
		engine.GPUPermission(b.permPrefs(t), r.site) == profile.ToggleDefault
}

// gpuBarDone drops t's shown request (answered or closed).
func (b *Browser) gpuBarDone(t *tab) {
	if l := b.gpubar.pending[t]; len(l) > 1 {
		b.gpubar.pending[t] = l[1:]
	} else {
		delete(b.gpubar.pending, t)
	}
}

// gpuBarRect is the bar: the full width of the window, under the chrome.
func (b *Browser) gpuBarRect() (geom.Rect, bool) {
	if b.gpuBarSite() == "" {
		return geom.Rect{}, false
	}
	return geom.RectXYWH(0, b.chromeUIH(), b.uiW(), jsBarH), true
}

// barMessages are the forms of r's message, longest first.
func barMessages(r gpuBarReq) []string {
	if r.isNote() {
		return r.msg
	}
	if r.kind == barHWVideo {
		return hwvBarMessages(asciiOnly(r.site)) // hwvinfobar.go
	}
	return gpuBarMessages(asciiOnly(r.site))
}

// gpuBarMessages are the forms of the message, longest first.
func gpuBarMessages(site string) []string {
	return []string{
		i18n.T("gpuinfobar.msg_site", "This page's 3D graphics are slow. Use the GPU for {site}?", "site", site),
		i18n.T("gpuinfobar.msg_this_site", "This page's 3D graphics are slow. Use the GPU for this site?"),
		i18n.T("gpuinfobar.msg_short", "3D graphics are slow. Use the GPU?"),
	}
}

// gpuBarLabels are the action buttons' labels (short in a narrow window).
func gpuBarLabels(w float64) (allow, never string) {
	allow = i18n.T("common.allow", "Allow")
	if w < jsBarNarrow {
		return allow, i18n.T("gpuinfobar.dont_ask", "Don't ask again")
	}
	return allow, i18n.T("gpuinfobar.dont_ask_site", "Don't ask again for this site")
}

// gpuBarParts lays out the bar like the JavaScript bar.
func (b *Browser) gpuBarParts(p *painter, r geom.Rect) (msg, allow, never, closeR geom.Rect) {
	cy := r.Min.Y + (r.H()-jsBarBtnH)/2
	closeR = geom.RectXYWH(r.Max.X-8-jsBarCloseW, r.Min.Y+(r.H()-jsBarCloseW)/2, jsBarCloseW, jsBarCloseW)
	if req, _ := b.gpuBarCur(); req.isNote() {
		// no Allow / Don't ask buttons (empty rectangles)
		msg = geom.RectXYWH(r.Min.X+38, r.Min.Y, closeR.Min.X-10-(r.Min.X+38), r.H())
		return
	}
	la, ln := gpuBarLabels(r.W())
	x := closeR.Min.X - 10
	// long labels in a narrow window: tighter buttons, clear of the icon
	pad := sessionBtnPad
	if x-p.measure(ln)-p.measure(la)-4*pad-8 < r.Min.X+38 {
		pad = 6
	}
	w := p.measure(ln) + 2*pad
	never = geom.RectXYWH(x-w, cy, w, jsBarBtnH)
	x = never.Min.X - 8
	w = p.measure(la) + 2*pad
	allow = geom.RectXYWH(x-w, cy, w, jsBarBtnH)
	msg = geom.RectXYWH(r.Min.X+38, r.Min.Y, allow.Min.X-10-(r.Min.X+38), r.H())
	return
}

// gpuBarHit returns the button at pt ("allow", "never", "close"; "").
func (b *Browser) gpuBarHit(pt geom.Point) string {
	r, ok := b.gpuBarRect()
	if !ok || !r.Contains(pt) {
		return ""
	}
	_, allow, never, closeR := b.gpuBarParts(b.painter(nil), r)
	switch {
	case allow.Contains(pt):
		return "allow"
	case never.Contains(pt):
		return "never"
	case closeR.Contains(pt):
		return "close"
	}
	return ""
}

func (b *Browser) gpuBarEarly() bool {
	return b.gpubar.shown.IsZero() || time.Since(b.gpubar.shown) < permInputDelay
}

// gpuBarMouse handles the mouse over the bar (browseMouse).
func (b *Browser) gpuBarMouse(e platform.MouseEvent) bool {
	r, ok := b.gpuBarRect()
	if !ok {
		b.gpubar.hover, b.gpubar.press = "", ""
		return false
	}
	pt := b.devPt(e.X, e.Y)
	in := r.Contains(pt) && e.Kind != platform.MouseLeave
	h := ""
	if in {
		h = b.gpuBarHit(pt)
	}
	if h != b.gpubar.hover {
		b.gpubar.hover = h
		b.fxDirty()
	}
	if !in {
		if e.Kind == platform.MouseUp {
			b.gpubar.press = ""
		}
		return false
	}
	switch e.Kind {
	case platform.MouseDown:
		if e.Button == platform.ButtonLeft {
			b.gpubar.press = h
			if h != "close" && b.gpuBarEarly() {
				b.gpubar.press = ""
			}
		}
	case platform.MouseUp:
		pressed := b.gpubar.press
		b.gpubar.press = ""
		if pressed != "" && pressed == h && e.Button == platform.ButtonLeft {
			b.gpuBarAction(h)
		}
	}
	return true
}

// gpuBarAction runs a bar button (also from the keyboard and the
// accessibility tree).
func (b *Browser) gpuBarAction(name string) {
	t := b.cur()
	r, ok := b.gpuBarCur()
	site := r.site
	if t == nil || !ok {
		return
	}
	if (name == "allow" || name == "never") && (b.gpuBarEarly() || r.isNote()) {
		return
	}
	set := engine.SetGPUPermission // the engine reloads the site's WebGL tabs
	if r.kind == barHWVideo {
		set = engine.SetHWVideoPermission // the engine reloads the tabs whose video was refused
	}
	switch name {
	case "allow":
		_ = set(b.permPrefs(t), site, profile.ToggleAllow)
	case "never":
		_ = set(b.permPrefs(t), site, profile.ToggleBlock)
	case "close":
	default:
		return
	}
	b.gpuBarDone(t)
	b.gpubar.hover, b.gpubar.press = "", ""
	b.dirtyCh = true
	b.fxDirty()
}

// gpuBarFitMessage returns the longest form of r's message that fits in w.
func gpuBarFitMessage(p *painter, r gpuBarReq, w float64) string {
	for _, s := range barMessages(r) {
		if p.measure(s) <= w {
			return s
		}
	}
	return ""
}

// paintGPUBar draws the bar (paintBrowse).
func (b *Browser) paintGPUBar(p *painter) {
	r, ok := b.gpuBarRect()
	if !ok {
		b.gpubar.shown = time.Time{}
		return
	}
	t := b.cur()
	if b.gpubar.shown.IsZero() || r != b.gpubar.box || t != b.gpubar.tab {
		b.gpubar.shown, b.gpubar.box, b.gpubar.tab = time.Now(), r, t
	}
	req, _ := b.gpuBarCur()
	p.rect(r, colToolbar)
	p.rect(geom.RectXYWH(r.Min.X, r.Max.Y-1, r.W(), 1), colBorder)
	msgR, allow, never, closeR := b.gpuBarParts(p, r)
	// an "i" in a circle, as the JavaScript bar
	cx, cy := r.Min.X+20, r.Min.Y+r.H()/2
	p.round(geom.RectXYWH(cx-8, cy-8, 16, 16), 8, colFocus)
	p.rect(geom.RectXYWH(cx-1, cy-1, 2, 6), colOnAccent)
	p.rect(geom.RectXYWH(cx-1, cy-5, 2, 2), colOnAccent)
	if msg := gpuBarFitMessage(p, req, msgR.W()); msg != "" {
		p.text(msg, msgR.Min.X, p.baseline(msgR.Min.Y, msgR.H()), msgR.W(), colText)
	}
	if !req.isNote() { // a note has Close only
		la, ln := gpuBarLabels(r.W())
		p.round(allow, 4, colFocus)
		if b.gpubar.hover == "allow" {
			p.round(allow, 4, colHover)
		}
		p.text(la, allow.Min.X+(allow.W()-p.measure(la))/2, p.baseline(allow.Min.Y, allow.H()), allow.W(), colOnAccent)
		p.round(never, 4, colField)
		p.strokeRound(never.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		if b.gpubar.hover == "never" {
			p.round(never, 4, colHover)
		}
		p.text(ln, never.Min.X+(never.W()-p.measure(ln))/2, p.baseline(never.Min.Y, never.H()), never.W(), colLink)
	}
	if b.gpubar.hover == "close" {
		p.round(closeR, jsBarCloseW/2, colHover)
	}
	p.cross(closeR.Min.X+closeR.W()/2, closeR.Min.Y+closeR.H()/2, 4, 1.4, colTextDim)
	switch b.acc.kfocus {
	case "gpubarallow":
		if !req.isNote() {
			paintOuterFocusRing(p, allow)
		}
	case "gpubarnever":
		if !req.isNote() {
			paintOuterFocusRing(p, never)
		}
	case "gpubarclose":
		p.strokeRound(closeR.Inset(-1, -1, -1, -1), jsBarCloseW/2+1, 2, colFocus)
	}
}

// gpuBarItems are the bar's keyboard focus items (focus.go infobarItems).
func (b *Browser) gpuBarItems() []string {
	r, ok := b.gpuBarCur()
	if !ok || r.site == "" {
		return nil
	}
	if r.isNote() {
		return []string{"gpubarclose"}
	}
	return []string{"gpubarallow", "gpubarnever", "gpubarclose"}
}

// isGPUBarItem reports a bar focus item.
func isGPUBarItem(name string) bool { return strings.HasPrefix(name, "gpubar") }

// Accessibility tree ids of the bar.
const (
	axGPUBar      a11y.NodeID = 74
	axGPUBarAllow a11y.NodeID = 75
	axGPUBarNever a11y.NodeID = 76
	axGPUBarClose a11y.NodeID = 77
)

// gpuBarAXNodes adds the bar to the chrome tree (buildChrome); its
// buttons activate through chromeActivate ("gpubar" + action).
func (b *Browser) gpuBarAXNodes(btn axBtnFunc, kids []a11y.NodeID, rest []a11y.Node) ([]a11y.NodeID, []a11y.Node) {
	r, ok := b.gpuBarRect()
	if !ok {
		return kids, rest
	}
	req, _ := b.gpuBarCur()
	bar := a11y.Node{ID: axGPUBar, Parent: axWindow, Role: a11y.RoleToolbar, Name: barMessages(req)[0], // distinct per kind
		NameFrom: a11y.NameFromAttribute, States: a11y.StateShowing | a11y.StateHorizontal, Bounds: b.dev(r)}
	_, allow, never, closeR := b.gpuBarParts(b.painter(nil), r)
	la, ln := gpuBarLabels(jsBarNarrow) // the full labels
	nodes := []a11y.Node{
		btn(axGPUBarAllow, "gpubarallow", la, true, allow),
		btn(axGPUBarNever, "gpubarnever", ln, true, never),
		btn(axGPUBarClose, "gpubarclose", i18n.T("common.close", "Close"), true, closeR),
	}
	if req.isNote() {
		nodes = nodes[2:] // Close only
	}
	for i := range nodes {
		nodes[i].Parent = axGPUBar
		bar.Children = append(bar.Children, nodes[i].ID)
	}
	return append(kids, axGPUBar), append(append(rest, bar), nodes...)
}

// gpuSitePermItem is the site-info popup's "Use GPU for 3D graphics"
// switch (siteinfo.go): shown in "Ask per site" mode when the site has a
// decision or the page uses WebGL. On allows (the engine reloads the
// site's WebGL tabs); off stores "don't use" (no hint either). ok false:
// no row.
func (b *Browser) gpuSitePermItem() (popItem, bool) {
	t := b.pop.tab
	if t == nil || !b.hasTab(t) {
		return popItem{}, false
	}
	site := gpuSiteOfURL(b.pop.url)
	if site == "" || engine.EffectiveGPUMode(b.gpuGlobalPrefs(t)) != engine.GPUModeAsk {
		return popItem{}, false
	}
	ps := b.permPrefs(t)
	v := engine.GPUPermission(ps, site)
	if v == profile.ToggleDefault && (t.page == nil || !t.page.UsesWebGL()) {
		return popItem{}, false
	}
	on := v == profile.ToggleAllow
	hint := i18n.T("gpuinfobar.hint_off", "Off (software)")
	next := profile.ToggleAllow
	if on {
		hint, next = i18n.T("gpuinfobar.hint_allowed", "Allowed"), profile.ToggleBlock
	}
	return popItem{kind: itemToggle, id: "perm-gpu", label: i18n.T("gpuinfobar.use_gpu", "Use GPU for 3D graphics"), on: on, hint: hint,
		act: func() {
			_ = engine.SetGPUPermission(ps, site, next)
			b.pop.dirty, b.dirtyCh = true, true
		}}, true
}
