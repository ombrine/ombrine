package ui

import (
	"math"
	"net/url"
	"strings"

	"browser/gfx"
	"browser/internal/geom"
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
)

func siteKindOf(u string) siteKind {
	i := strings.IndexByte(u, ':')
	if u == "" || i <= 0 {
		return siteNone
	}
	switch strings.ToLower(u[:i]) {
	case "https":
		return siteSecure
	case "http":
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
	kind := siteKindOf(raw)
	u, _ := url.Parse(raw)
	head := raw
	if u != nil && u.Host != "" {
		head = u.Hostname()
	}
	items := []popItem{{kind: itemHeader, label: clipRunes(head, 200)}}
	sec := popItem{kind: itemSecurity, icon: kind}
	switch kind {
	case siteSecure:
		sec.label = "Connection is secure"
	case siteInsecure:
		sec.label = "Your connection to this site is not secure"
	case siteInternal:
		sec.label = "You're viewing a secure browser page"
	case siteFile:
		sec.label = "You're viewing a local or shared file"
	default:
		sec.label = "This page has no address on the web"
	}
	items = append(items, sec)
	key := profile.SiteKey(u)
	if key == "" || b.prof == nil {
		return items
	}
	ps := b.prof.Prefs()
	g, eff := ps.Get(), ps.For(u)
	if t := b.pop.tab; t != nil {
		if on, ok := t.js.get(jsKey(u)); ok {
			eff.JavaScript = on // the tab's temporary choice (jsbutton.go)
		}
	}
	state := func(on bool, yes, no string) string {
		if on {
			return yes
		}
		return no
	}
	js := popItem{kind: itemToggle, id: "js", label: "JavaScript", on: eff.JavaScript && b.cfg.Scripting,
		hint: state(eff.JavaScript, "Allowed", "Blocked")}
	if !b.cfg.Scripting {
		js.disabled, js.hint = true, "Disabled for this browser (command line)"
	} else {
		js.act = func() { b.setSiteToggle("js", !eff.JavaScript, g.JavaScript) }
	}
	items = append(items, popItem{kind: itemSep}, js,
		popItem{kind: itemToggle, id: "images", label: "Images", on: eff.Images, hint: state(eff.Images, "Allowed", "Blocked"),
			act: func() { b.setSiteToggle("images", !eff.Images, g.Images) }},
		popItem{kind: itemToggle, id: "cb", label: "Content blocking", on: eff.ContentBlocking,
			hint: state(eff.ContentBlocking, "Trackers and ads are blocked", "Off for this site"),
			act:  func() { b.setSiteToggle("cb", !eff.ContentBlocking, g.ContentBlocking) }},
		popItem{kind: itemSep},
		popItem{kind: itemLink, id: "sitesettings", label: "Site settings", act: func() {
			b.closePopup()
			b.openSettings("about:settings?site=" + url.QueryEscape(key) + "#sites")
		}},
	)
	return items
}

// setSiteToggle stores a per-site override (the global default stores
// ToggleDefault) and reloads the page.
func (b *Browser) setSiteToggle(field string, v, global bool) {
	u, err := url.Parse(b.pop.url)
	key := profile.SiteKey(u)
	if err != nil || key == "" || b.prof == nil {
		return
	}
	tg := toggleFor(v, global)
	if t := b.pop.tab; field == "js" && t != nil {
		t.js.del(jsKey(u)) // the saved choice replaces the tab's temporary one (jsbutton.go)
	}
	b.prof.Prefs().UpdateSite(key, func(s *profile.SiteSettings) {
		switch field {
		case "js":
			s.JavaScript = tg
		case "images":
			s.Images = tg
		case "cb":
			s.ContentBlocking = tg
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
	kind := siteKindOf(b.cur().url)
	col := colIcon
	if kind == siteInsecure {
		col = colWarn
	}
	b.paintSiteGlyph(p, kind, r.Min.X+r.W()/2, r.Min.Y+r.H()/2, col)
}

// paintSiteGlyph draws a 14px site icon centred at cx,cy.
func (b *Browser) paintSiteGlyph(p *painter, kind siteKind, cx, cy float64, col gfx.Paint) {
	switch kind {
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
