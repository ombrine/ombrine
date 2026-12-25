package ui

import (
	"math"
	"net/url"
	"strings"

	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/profile"
)

// Site information: the icon at the left of the address bar (lock for
// https, warning for http, page for internal and file pages) opens a
// popup with the connection security and quick per-site toggles for
// JavaScript, images and content blocking (profile.PrefStore site
// overrides), plus a link to the site's settings. A toggle reloads the
// page, as in Chromium.

type siteKind int

const (
	siteNone     siteKind = iota // no URL: no icon
	siteSecure                   // https
	siteInsecure                 // http
	siteInternal                 // about: pages
	siteFile                     // file:
	siteOther                    // data:, blob:, ...
	// siteLocal: http to this computer (localhost, 127.0.0.0/8, ::1,
	// *.localhost), a secure context: no warning (siteinfo_privacy.go)
	siteLocal
	// siteError: the browser's error page for an https URL that did not
	// load (no padlock: the site delivered nothing); a TLS or certificate
	// failure is siteInsecure ("Not secure"), as in Chromium
	siteError
	// sitePending: the https URL of a navigation that has not committed
	// (engine.PageSecurity.Pending): nothing was delivered from it and
	// the previous document is still on screen, so no padlock (Chromium:
	// a pending entry has no SSL status); the site information is that
	// of the committed document (tabDocURL)
	sitePending
	// siteSecureUserCA: a secure https document (no error page, not
	// pending, no site warning) whose host's connection was verified only
	// through a certificate authority the user added (about:settings
	// "Trusted certificates" or -extra-ca: netload VerifiedByAddedRoot).
	// The padlock is drawn in colUserCA with a badge (tabSecurityKind)
	siteSecureUserCA
)

// addedRootsForTest, when set, answers verifiedByAddedRoot (tests).
var addedRootsForTest func(host string) bool

// verifiedByAddedRoot reports whether the last verified TLS connection
// to host in t's network state ended only in roots the user added.
func (b *Browser) verifiedByAddedRoot(t *tab, host string) bool {
	if addedRootsForTest != nil {
		return addedRootsForTest(host)
	}
	l := b.tabLoader(t) // containers.go
	return l != nil && host != "" && l.Net.VerifiedByAddedRoot(host)
}

// tabSecurityKind is the state of t's site icon: tabSiteKind, with
// siteSecureUserCA for a secure page verified by an added root. An
// error page, a pending navigation or a site with warnings never gets it.
func (b *Browser) tabSecurityKind(t *tab) siteKind {
	k := tabSiteKind(t)
	if k != siteSecure || b.siteDanger(t.url) { // siteinfo_threat.go
		return k
	}
	if u, err := url.Parse(t.url); err == nil && b.verifiedByAddedRoot(t, u.Hostname()) {
		return siteSecureUserCA
	}
	return k
}

// tabSec is the security state the engine reported for the URL it asked
// the address bar to show (engine.Config.OnSecurity; guarded by tab.mu).
type tabSec struct {
	url   string
	state engine.PageSecurity
}

// tabSiteKind is the site icon kind of t: its URL's scheme, except that
// an error page shown for an https URL never gets the padlock.
func tabSiteKind(t *tab) siteKind {
	if t == nil {
		return siteNone
	}
	return secSiteKind(t, t.url)
}

// secSiteKind is the kind of URL u shown in t (the URL a popup opened
// for: it may lag behind t.url, or be the committed document's URL while
// a navigation is pending).
func secSiteKind(t *tab, u string) siteKind {
	k := siteKindOf(u)
	if k != siteSecure || t == nil {
		return k
	}
	t.mu.Lock()
	sec := t.sec
	t.mu.Unlock()
	st := sec.state
	errPage, certErr := st.ErrorPage, st.CertError
	switch {
	case sec.url == u && st.Pending:
		return sitePending
	case st.Pending && u == st.Committed.URL:
		errPage, certErr = st.Committed.ErrorPage, st.Committed.CertError
	case sec.url != u:
		return k
	}
	if !errPage {
		return k
	}
	if certErr {
		return siteInsecure
	}
	return siteError
}

// tabPending reports whether t's address bar shows the URL of a pending
// navigation (engine.PageSecurity.Pending): the page on screen is still
// the committed document, so the indicators of the page (reader view,
// translation) are not shown for the pending URL.
func tabPending(t *tab) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sec.state.Pending && t.sec.url == t.url
}

// tabDocURL is the URL of the document t shows: t.url, or the committed
// document's while a pending URL is shown. The site information popup
// (security, per-site toggles, permissions) describes this document.
func tabDocURL(t *tab) string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sec.state.Pending && t.sec.url == t.url && t.sec.state.Committed.URL != "" {
		return t.sec.state.Committed.URL
	}
	return t.url
}

func siteKindOf(u string) siteKind {
	i := strings.IndexByte(u, ':')
	if u == "" || i <= 0 {
		return siteNone
	}
	switch strings.ToLower(u[:i]) {
	case "https":
		return siteSecure
	case "http":
		if httpIsLocal(u) {
			return siteLocal
		}
		return siteInsecure
	case "about":
		if strings.EqualFold(u, "about:blank") || u == newTabURL {
			return siteNone
		}
		return siteInternal
	case "file":
		return siteFile
	}
	return siteOther
}

// siteIconRect is the clickable site icon inside the address bar.
func (b *Browser) siteIconRect() geom.Rect {
	ar := b.addressRect()
	return geom.RectXYWH(ar.Min.X+4, ar.Min.Y+2, 24, ar.H()-4)
}

// siteIconShown reports whether the current tab has a site icon.
func (b *Browser) siteIconShown() bool {
	t := b.cur()
	return t != nil && siteKindOf(t.url) != siteNone
}

func toggleFor(v, global bool) profile.Toggle {
	switch {
	case v == global:
		return profile.ToggleDefault
	case v:
		return profile.ToggleAllow
	}
	return profile.ToggleBlock
}

func (b *Browser) siteInfoItems() []popItem {
	raw := b.pop.url
	kind := secSiteKind(b.pop.tab, raw) // an https error page: no "Connection is secure"
	u, _ := url.Parse(raw)
	head := clipRunes(raw, 200)
	if u != nil && u.Host != "" {
		// Do not right-clip hostnames before left-elision: a 201-253 char
		// host would lose its registrable domain suffix.
		head = u.Hostname()
	}
	items := []popItem{{kind: itemHeader, id: "host", label: head}} // id: left-elided (addr_elide.go)
	sec := popItem{kind: itemSecurity, icon: kind}
	switch kind {
	case siteSecure:
		sec.label = i18n.T("siteinfo.secure", "Connection is secure")
	case siteInsecure:
		sec.label = i18n.T("siteinfo.insecure", "Your connection to this site is not secure")
	case siteInternal:
		sec.label = i18n.T("siteinfo.internal", "You're viewing a secure browser page")
	case siteFile:
		sec.label = i18n.T("siteinfo.file", "You're viewing a local or shared file")
	case siteLocal:
		sec.label = i18n.T("siteinfo.local", "This site runs on your computer")
	case siteError:
		sec.label = i18n.T("siteinfo.error", "This page could not be loaded")
	case sitePending:
		sec.label = i18n.T("siteinfo.pending", "This page is still loading: its connection is not verified yet")
	default:
		sec.label = i18n.T("siteinfo.none", "This page has no address on the web")
	}
	warns := b.siteWarnings(u) // siteinfo_threat.go: listed or lookalike sites first
	if len(warns) > 0 {
		items = append(items, warns...)
		sec = demoteSecurity(sec)
	}
	items = append(items, sec)
	if kind == siteSecure && len(warns) == 0 && u != nil && b.verifiedByAddedRoot(b.pop.tab, u.Hostname()) {
		// a root from about:settings "Trusted certificates" or -extra-ca
		// (netload/trust.go): the icon of the address bar (tabSecurityKind)
		items = append(items, popItem{kind: itemSecurity, id: "userca", icon: siteSecureUserCA, label: i18n.T("siteinfo.user_ca", "Verified by a certificate you added")})
	}
	key := profile.SiteKey(u)
	prof := b.tabProfile(b.pop.tab)
	if key == "" || prof == nil {
		return items
	}
	ps := prof.Prefs()
	g, eff := ps.Get(), ps.For(u)
	if t := b.pop.tab; t != nil {
		if tier, ok := t.js.get(jsKey(u)); ok {
			eff.JSTier = tier // the tab's temporary choice (jsbutton.go)
			eff.JavaScript = tier != profile.JSBlocked
		}
	}
	state := func(on bool, yes, no string) string {
		if on {
			return yes
		}
		return no
	}
	js := popItem{kind: itemToggle, id: "js", label: "JavaScript", on: eff.JavaScript && b.cfg.Scripting,
		hint: jsTierLabel(eff.JSTier)} // jstier.go
	if !b.cfg.Scripting {
		js.disabled, js.hint = true, i18n.T("siteinfo.js_disabled", "Disabled for this browser (command line)")
	} else {
		// on: some scripts run (first-party only or allowed: jstier.go)
		js.act = func() { b.setSiteToggle("js", !eff.JavaScript, g.JSTier() != profile.JSBlocked) }
	}
	items = append(items, popItem{kind: itemSep}, js,
		popItem{kind: itemToggle, id: "images", label: i18n.T("siteinfo.images", "Images"), on: eff.Images, hint: state(eff.Images, i18n.T("siteinfo.allowed", "Allowed"), i18n.T("siteinfo.blocked", "Blocked")),
			act: func() { b.setSiteToggle("images", !eff.Images, g.Images) }},
		popItem{kind: itemToggle, id: "cb", label: i18n.T("siteinfo.content_blocking", "Content blocking"), on: eff.ContentBlocking,
			hint: state(eff.ContentBlocking, i18n.T("siteinfo.cb_on", "Trackers and ads are blocked"), i18n.T("siteinfo.cb_off", "Off for this site")),
			act:  func() { b.setSiteToggle("cb", !eff.ContentBlocking, g.ContentBlocking) }},
		b.siteCookieToggle(key), // siteinfo_privacy.go
	)
	items = append(items, b.sitePermItems()...) // permission.go: camera, microphone
	if it, ok := b.gpuSitePermItem(); ok {      // gpuinfobar.go: Use GPU for 3D graphics
		items = append(items, it)
	}
	if it, ok := b.hwvSitePermItem(); ok { // hwvinfobar.go: Hardware video
		items = append(items, it)
	}
	if it, ok := b.autoplaySiteItem(); ok { // autoplay.go: Autoplay
		items = append(items, it)
	}
	if it, ok := b.uaIDSiteItem(); ok { // uaidentity.go: Browser identity for this site
		items = append(items, it)
	}
	privTab := b.pop.tab != nil && b.pop.tab.priv
	items = append(items,
		popItem{kind: itemSep},
		popItem{kind: itemLink, id: "sitesettings", label: i18n.T("siteinfo.site_settings", "Site settings"), act: func() {
			b.closePopup()
			if privTab {
				b.openSettings("about:settings#sites")
			} else {
				b.openSettings("about:settings?site=" + url.QueryEscape(key) + "#sites")
			}
		}},
		popItem{kind: itemLink, id: "sitestyle", label: i18n.T("siteinfo.site_css", "Custom CSS for this site"), act: func() {
			b.closePopup()
			if privTab {
				b.openSettings("about:settings#site-styles")
			} else {
				b.openSettings("about:settings?style=" + url.QueryEscape(key) + "#site-styles")
			}
		}},
	)
	return items
}

// setSiteToggle stores a per-site override (the global default stores
// ToggleDefault) and reloads the page.
func (b *Browser) setSiteToggle(field string, v, global bool) {
	u, err := url.Parse(b.pop.url)
	key := profile.SiteKey(u)
	prof := b.tabProfile(b.pop.tab)
	if err != nil || key == "" || prof == nil {
		return
	}
	tg := toggleFor(v, global)
	if t := b.pop.tab; field == "js" && t != nil {
		t.js.del(jsKey(u)) // the saved choice replaces the tab's temporary one (jsbutton.go)
	}
	prof.Prefs().UpdateSite(key, func(s *profile.SiteSettings) {
		switch field {
		case "js":
			s.JavaScript = tg
		case "images":
			s.Images = tg
		case "cb":
			s.ContentBlocking = tg
		case "tpc": // siteinfo_privacy.go
			s.ThirdPartyCookies = tg
		}
	})
	if t := b.pop.tab; t != nil && b.hasTab(t) {
		b.userAction(t).Reload()
	}
	b.pop.dirty, b.dirtyCh = true, true
}

// paintSiteIcon draws the site icon at the left of the address bar.
func (b *Browser) paintSiteIcon(p *painter) {
	if !b.siteIconShown() {
		return
	}
	r := b.siteIconRect()
	if b.hoverBtn == "siteinfo" || b.pop.kind == popupSiteInfo {
		p.round(r, r.H()/2, colHover)
	}
	kind := b.tabSecurityKind(b.cur()) // an https error page: no padlock
	col := colIcon
	switch {
	case kind == siteInsecure || b.siteDanger(b.cur().url): // siteinfo_threat.go: a listed or lookalike site
		kind, col = siteInsecure, colWarn
	case kind == siteSecureUserCA:
		col = colUserCA
	}
	b.paintSiteGlyph(p, kind, r.Min.X+r.W()/2, r.Min.Y+r.H()/2, col)
}

// paintSiteGlyph draws a 14px site icon centred at cx,cy.
func (b *Browser) paintSiteGlyph(p *painter, kind siteKind, cx, cy float64, col gfx.Paint) {
	switch kind {
	case siteSecureUserCA:
		// the padlock with a dot at its top right: told apart from the
		// ordinary padlock by shape as well as by colour (colour blindness)
		b.paintSiteGlyph(p, siteSecure, cx, cy, col)
		p.round(geom.RectXYWH(cx+5.2, cy-7.8, 4.6, 4.6), 2.3, col)
	case siteSecure:
		// padlock: shackle arc and body
		var sh gfx.Path
		sh.Arc(cx, cy-2, 3.6, math.Pi, 2*math.Pi, false)
		sh.LineTo(cx+3.6, cy)
		sh.MoveTo(cx-3.6, cy)
		sh.LineTo(cx-3.6, cy-2)
		p.c.Stroke(&sh, gfx.StrokeStyle{Width: 1.6, Cap: gfx.RoundCap}, col)
		p.round(geom.RectXYWH(cx-5.5, cy-0.5, 11, 8), 1.5, col)
	case siteInsecure:
		// warning triangle with "!"
		var tri gfx.Path
		tri.MoveTo(cx, cy-7)
		tri.LineTo(cx+7.5, cy+6)
		tri.LineTo(cx-7.5, cy+6)
		tri.Close()
		p.c.Stroke(&tri, gfx.StrokeStyle{Width: 1.5, Join: gfx.RoundJoin}, col)
		p.line(cx, cy-2.5, cx, cy+1.5, 1.6, col)
		p.rect(geom.RectXYWH(cx-0.8, cy+3, 1.6, 1.6), col)
	case siteInternal, siteFile:
		// page with folded corner
		var pg gfx.Path
		pg.MoveTo(cx-5, cy-7)
		pg.LineTo(cx+2, cy-7)
		pg.LineTo(cx+5, cy-4)
		pg.LineTo(cx+5, cy+7)
		pg.LineTo(cx-5, cy+7)
		pg.Close()
		p.c.Stroke(&pg, gfx.StrokeStyle{Width: 1.4, Join: gfx.RoundJoin}, col)
		p.line(cx+2, cy-7, cx+2, cy-4, 1.2, col)
		p.line(cx+2, cy-4, cx+5, cy-4, 1.2, col)
	default:
		// "i" in a circle
		var c gfx.Path
		c.Arc(cx, cy, 7, 0, 2*math.Pi, false)
		p.c.Stroke(&c, gfx.StrokeStyle{Width: 1.5}, col)
		p.line(cx, cy-1, cx, cy+3.5, 1.6, col)
		p.rect(geom.RectXYWH(cx-0.8, cy-4.5, 1.6, 1.6), col)
	}
}
