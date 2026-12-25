package ui

import (
	"context"
	"image"
	"net/url"
	"strconv"

	"browser/a11y"
	"browser/contentblock"
	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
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

// tabContentBlocker returns the content blocker of tab t (the private
// session's blocker for an in-window private tab, else the window's).
func (b *Browser) tabContentBlocker(t *tab) *contentblock.Service {
	l := b.tabLoader(t)
	if l == nil {
		return nil
	}
	s, _ := l.Blocker.(*contentblock.Service)
	return s
}

// testListFetch, set by tests, gives test windows (Config.Window) the
// profile's content blocker, downloading lists with it.
var testListFetch contentblock.FetchFunc

// setupContentBlocking installs the content blocker on the run's loader
// before any page uses it: Config.ContentBlock, or for a real window the
// profile's (lists in the profile, downloaded and kept up to date in the
// background, from when the first-run network gate is open:
// firstrun.go). Windows opened later share the first window's loader.
// The returned func stops the list updates (end of the run).
func (b *Browser) setupContentBlocking() (stop func()) {
	stop = func() {}
	if b.cfg.app == nil {
		b.holdFirstRunNetwork() // firstrun.go: a new profile connects nowhere until the user acts
		prof := b.prof
		stop = func() { engine.FirstRunRelease(prof) } // the run's hold ends with it
	}
	release := stop
	if b.cfg.app != nil || b.loader == nil || b.loader.Blocker != nil {
		return stop
	}
	svc := b.cfg.ContentBlock
	if svc == nil && (b.cfg.Window == nil || testListFetch != nil) {
		fetch := testListFetch
		if fetch == nil {
			fetch = contentblock.HTTPFetcher(contentblock.ListLoader(b.prof))
		}
		var unsub func()
		svc, unsub = contentblock.NewForProfile(b.prof, fetch)
		ctx, cancel := context.WithCancel(context.Background())
		wait := func() {}
		if b.firstRunApplies() {
			wait = whenNetworkConsented(b.prof, func() { svc.Start(ctx) })
		} else {
			svc.Start(ctx) // runs that show no welcome page never wait (-no-first-run, agents)
		}
		stop = func() { wait(); cancel(); unsub(); release() }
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

// shieldRect is the shield button, right of the bookmark star
// (toolbar_layout.go; empty while hidden or collapsed into the menu).
func (b *Browser) shieldRect() geom.Rect { return b.toolbarItemRect(tbShield) }

func (b *Browser) shieldShown() bool {
	return b.contentBlocker() != nil && b.chromeShown() && !b.shieldRect().Empty()
}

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
		br := geom.RectXYWH(r.Max.X-bw+2, r.Max.Y-13, bw, 12) // same place as the JS badge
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
	name := i18n.T("shield.name", "Content blocking")
	if t := b.cur(); t != nil && t.page != nil {
		if n, en, act := t.page.ContentBlocking(); act && en {
			name = i18n.T("shield.name_n", "Content blocking: {n} blocked", "n", n)
		} else if act {
			name = i18n.T("shield.name_off", "Content blocking: off for this site")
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
	head := i18n.T("shield.name", "Content blocking")
	if u != nil && u.Hostname() != "" {
		head = u.Hostname()
	}
	items := []popItem{{kind: itemHeader, label: clipRunes(head, 200)}}
	blocked, _, active := 0, false, false
	if t := b.pop.tab; t != nil && t.page != nil && b.hasTab(t) {
		blocked, _, active = t.page.ContentBlocking()
	}
	key := profile.SiteKey(u)
	prof := b.tabProfile(b.pop.tab)
	if key == "" || prof == nil || !active {
		items = append(items, popItem{kind: itemNote, id: "cbnone", label: i18n.T("shield.nothing", "Nothing is blocked on this page")})
	} else {
		ps := prof.Prefs()
		g, eff := ps.Get(), ps.For(u)
		hint := i18n.T("shield.off_site", "Off for this site")
		if eff.ContentBlocking {
			hint = i18n.T("shield.on_site", "Ads and trackers are blocked")
		}
		if !g.ContentBlocking && !eff.ContentBlocking {
			hint = i18n.T("shield.off_settings", "Off in settings")
		} else if svc := b.tabContentBlocker(b.pop.tab); svc != nil {
			if p, _ := svc.Paused(); p {
				hint = i18n.T("shield.paused", "Paused everywhere")
				if blocked > 0 { // this page was filtered before the pause
					hint = i18n.T("shield.paused_reload", "Paused everywhere: reload to apply")
				}
			}
		}
		items = append(items, popItem{kind: itemToggle, id: "cb", label: i18n.T("shield.toggle", "Block ads and trackers on this site"), on: eff.ContentBlocking,
			hint: hint, act: func() { b.setSiteToggle("cb", !eff.ContentBlocking, g.ContentBlocking) }}) // siteinfo.go: reloads
		// direct blocks: what a blocked script would have loaded in turn
		// is never requested, so the page makes even fewer requests
		count := i18n.T("shield.count", "{n, plural, =0 {No requests blocked on this page} one {# request blocked, plus what it would have loaded} other {# requests blocked, plus what they would have loaded}}", "n", max(blocked, 0))
		items = append(items, popItem{kind: itemNote, id: "cbcount", label: count})
	}
	// the page tools need a filtered document (none on the block page)
	if t := b.pop.tab; t != nil && t.page != nil && b.hasTab(t) && active && t.page.ContentBlockLogID() != 0 {
		items = append(items, popItem{kind: itemSep},
			popItem{kind: itemAction, id: "cbpick", label: i18n.T("shield.block_element", "Block element…"), act: func() {
				b.closePopup()
				b.startEPick(t, image.Point{}, false) // picker.go
			}},
			popItem{kind: itemAction, id: "cbzap", label: i18n.T("shield.zap", "Zap elements…"), act: func() {
				b.closePopup()
				b.startZap(t) // picker_zap.go
			}},
			popItem{kind: itemAction, id: "cblog", label: i18n.T("shield.log", "Request log (details)"), act: func() {
				b.closePopup()
				if id := t.page.ContentBlockLogID(); id != 0 {
					u := "about:blocked?page=" + strconv.FormatUint(id, 10)
					if t.priv {
						b.withPrivateTab(func() { b.newTab(u) })
					} else {
						b.newTab(u)
					}
				}
			}})
	}
	// everywhere: cookie banners, pause (shield_pause.go; web pages only)
	if it, ok := b.shieldCookieItem(); ok && active && key != "" {
		items = append(items, popItem{kind: itemSep}, it)
	}
	if ps := b.shieldPauseItems(); len(ps) > 0 && active && key != "" {
		items = append(append(items, popItem{kind: itemSep}), ps...)
	}
	items = append(items, popItem{kind: itemSep},
		popItem{kind: itemLink, id: "cbsettings", label: i18n.T("shield.settings", "Content blocking settings"), act: func() {
			b.closePopup()
			b.openSettings("about:settings#content-blocking")
		}})
	return items
}
