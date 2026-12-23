package ui

import (
	"context"
	"image"
	"net/url"
	"strconv"

	"browser/a11y"
	"browser/contentblock"
	"browser/gfx"
	"browser/internal/geom"
	"browser/profile"
)

// Content blocking in the chrome: a shield button between the bookmark
// star and the menu button, with a badge counting the requests blocked
// on the current page, and a popup to turn blocking off (or on) for the
// site (a profile site override, as the site information popup's toggle,
// followed by a reload) with a link to the settings.

const shieldW = 34.0 // toolbar space taken by the shield button

// contentBlocker returns the content blocker of the run (nil: none).
func (b *Browser) contentBlocker() *contentblock.Service {
	if b.loader == nil {
		return nil
	}
	s, _ := b.loader.Blocker.(*contentblock.Service)
	return s
}

// setupContentBlocking installs the content blocker on the run's loader
// before any page uses it: Config.ContentBlock, or for a real window the
// profile's (lists in the profile, downloaded and kept up to date in the
// background). Windows opened later share the first window's loader. The
// returned func stops the list updates (end of the run).
func (b *Browser) setupContentBlocking() (stop func()) {
	stop = func() {}
	if b.cfg.app != nil || b.loader == nil || b.loader.Blocker != nil {
		return stop
	}
	svc := b.cfg.ContentBlock
	if svc == nil && b.cfg.Window == nil {
		var unsub func()
		svc, unsub = contentblock.NewForProfile(b.prof, contentblock.HTTPFetcher(contentblock.ListLoader(b.prof)))
		ctx, cancel := context.WithCancel(context.Background())
		svc.Start(ctx)
		stop = func() { cancel(); unsub() }
	}
	if svc != nil {
		b.loader.Blocker = svc
	}
	return stop
}

// shieldSpace is the toolbar width the shield takes (0 without a
// blocker).
func (b *Browser) shieldSpace() float64 {
	if b.contentBlocker() == nil {
		return 0
	}
	return shieldW
}

// shieldRect is the shield button, right of the bookmark star.
func (b *Browser) shieldRect() geom.Rect {
	ar := b.addressRect()
	return geom.RectXYWH(ar.Max.X+starW, tabH+(toolH-30)/2, shieldW-4, 30)
}

func (b *Browser) shieldShown() bool { return b.contentBlocker() != nil && b.chromeShown() }

// paintShield draws the shield button and its badge.
func (b *Browser) paintShield(p *painter) {
	if !b.shieldShown() {
		return
	}
	r := b.shieldRect()
	if b.hoverBtn == "shield" || b.pop.kind == popupShield {
		p.round(r.Inset(1, 1, 1, 1), 14, colHover)
	}
	blocked, enabled, active := 0, false, false
	if t := b.cur(); t != nil && t.page != nil {
		blocked, enabled, active = t.page.ContentBlocking()
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	on := active && enabled
	paintShieldGlyph(p, cx, cy, on)
	if on && blocked > 0 {
		label := strconv.Itoa(blocked)
		if blocked > 99 {
			label = "99+"
		}
		old := p.size
		p.size = 9.5
		tw := p.measure(label)
		bw := max(tw+6, 13)
		br := geom.RectXYWH(r.Max.X-bw+1, r.Max.Y-14, bw, 12)
		p.round(br.Inset(-1, -1, -1, -1), 7, colToolbar)
		p.round(br, 6, colBadge)
		p.text(label, br.Min.X+(bw-tw)/2, br.Max.Y-3, 0, colOnBadge)
		p.size = old
	}
}

// colShield and colBadge are theme tokens (theme.go)

// paintShieldGlyph draws a 16px shield centred at cx, cy: filled while
// blocking is on for the page, outlined and grey while it is off.
func paintShieldGlyph(p *painter, cx, cy float64, on bool) {
	var s gfx.Path
	s.MoveTo(cx, cy-8)
	s.LineTo(cx+6.5, cy-5.5)
	s.CubicTo(cx+6.5, cy+1, cx+4, cy+5.5, cx, cy+8)
	s.CubicTo(cx-4, cy+5.5, cx-6.5, cy+1, cx-6.5, cy-5.5)
	s.Close()
	if on {
		p.c.Fill(&s, gfx.NonZero, colShield)
		// a white check mark
		p.line(cx-3, cy, cx-0.8, cy+2.4, 1.6, colOnBadge)
		p.line(cx-0.8, cy+2.4, cx+3.2, cy-2.6, 1.6, colOnBadge)
		return
	}
	p.c.Stroke(&s, gfx.StrokeStyle{Width: 1.5, Join: gfx.RoundJoin}, colIconOff)
	p.line(cx-4.5, cy+5, cx+4.5, cy-5, 1.5, colIconOff) // struck through
}

// shieldAX is the accessibility node of the shield button (a11y.go).
func (b *Browser) shieldAX(btn func(id a11y.NodeID, item, name string, enabled bool, r geom.Rect) a11y.Node) a11y.Node {
	name := "Content blocking"
	if t := b.cur(); t != nil && t.page != nil {
		if n, en, act := t.page.ContentBlocking(); act && en {
			name = "Content blocking: " + strconv.Itoa(n) + " blocked"
		} else if act {
			name = "Content blocking: off for this site"
		}
	}
	n := btn(axShield, "shield", name, true, b.shieldRect())
	n.HasPopup = "dialog"
	n.States |= a11y.StateHasPopup
	if b.pop.kind == popupShield {
		n.States |= a11y.StateExpanded
	} else {
		n.States |= a11y.StateCollapsed
	}
	return n
}

// shieldItems are the rows of the shield popup.
func (b *Browser) shieldItems() []popItem {
	raw := b.pop.url
	u, _ := url.Parse(raw)
	head := "Content blocking"
	if u != nil && u.Hostname() != "" {
		head = u.Hostname()
	}
	items := []popItem{{kind: itemHeader, label: clipRunes(head, 200)}}
	blocked, _, active := 0, false, false
	if t := b.pop.tab; t != nil && t.page != nil && b.hasTab(t) {
		blocked, _, active = t.page.ContentBlocking()
	}
	key := profile.SiteKey(u)
	if key == "" || b.prof == nil || !active {
		items = append(items, popItem{kind: itemAction, id: "cbnone", label: "Nothing is blocked on this page", disabled: true})
	} else {
		ps := b.prof.Prefs()
		g, eff := ps.Get(), ps.For(u)
		hint := "Off for this site"
		if eff.ContentBlocking {
			hint = "Ads and trackers are blocked"
		}
		if !g.ContentBlocking && !eff.ContentBlocking {
			hint = "Off in settings"
		}
		items = append(items, popItem{kind: itemToggle, id: "cb", label: "Block ads and trackers on this site", on: eff.ContentBlocking,
			hint: hint, act: func() { b.setSiteToggle("cb", !eff.ContentBlocking, g.ContentBlocking) }}) // siteinfo.go: reloads
		count := "No requests blocked on this page"
		switch {
		case blocked == 1:
			count = "1 request blocked on this page"
		case blocked > 1:
			count = strconv.Itoa(blocked) + " requests blocked on this page"
		}
		items = append(items, popItem{kind: itemAction, id: "cbcount", label: count, disabled: true})
	}
	if t := b.pop.tab; t != nil && t.page != nil && b.hasTab(t) && active {
		items = append(items, popItem{kind: itemSep},
			popItem{kind: itemLink, id: "cbpick", label: "Block element…", act: func() {
				b.closePopup()
				b.startEPick(t, image.Point{}, false) // picker.go
			}},
			popItem{kind: itemLink, id: "cblog", label: "Request log (details)", act: func() {
				b.closePopup()
				if id := t.page.ContentBlockLogID(); id != 0 {
					b.newTab("about:blocked?page=" + strconv.FormatUint(id, 10))
				}
			}})
	}
	items = append(items, popItem{kind: itemSep},
		popItem{kind: itemLink, id: "cbsettings", label: "Content blocking settings", act: func() {
			b.closePopup()
			b.openSettings("about:settings#content-blocking")
		}})
	return items
}
