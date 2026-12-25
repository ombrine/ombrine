package ui

import (
	"strings"

	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// JavaScript trust tiers in the toolbar (jsbutton.go has the button and
// the pin). A click on the JavaScript button, or Ctrl+Shift+S (⇧⌘S on
// macOS), opens a small popup:
//
//	JavaScript on example.com: 3 scripts blocked
//	  Blocked
//	  First-party only (scripts from example.com)   ✓
//	  Allowed
//	  ─────
//	  Remember for example.com                     [switch]
//
// Choosing a tier applies it to the site in this tab (kept until the tab
// closes, never written to disk) and reloads; the pin next to the button,
// or the popup's switch, remembers whichever tier the tab has as the
// site's override (profile.PrefStore.SetSiteJSTier). What each tier lets
// run is engine/sitesettings.go's business.

// jsShortcutKey is the JavaScript popup's accelerator letter (with the
// platform's accelerator modifiers and Shift: accelLabel(true, ...)).
const jsShortcutKey = "S"

// jsTierItems are the rows of the JavaScript popup.
func (b *Browser) jsTierItems() []popItem {
	t := b.cur()
	v := b.jsViewOf(t)
	if !v.usable {
		return []popItem{{kind: itemHeader, label: i18n.T("jstier.internal", "Browser pages: no web scripts")}}
	}
	site := v.key
	if site == "file:" {
		site = i18n.T("jstier.local_files", "local files")
	}
	head := i18n.T("jstier.head", "JavaScript on {site}", "site", site)
	if v.scripts > 0 {
		head = i18n.T("jstier.head_n", "JavaScript on {site}: {n, plural, one {# script} other {# scripts}} blocked", "site", site, "n", v.scripts)
	}
	items := []popItem{{kind: itemHeader, label: head}}
	for _, tr := range []profile.JSTier{profile.JSBlocked, profile.JSFirstParty, profile.JSAllowed} {
		tr := tr
		label := jsTierLabel(tr)
		if tr == profile.JSFirstParty {
			label = i18n.T("jstier.first_party_from", "First-party only (scripts from {site})", "site", site)
		}
		items = append(items, popItem{kind: itemRadio, id: "js-" + tr.String(), label: label, on: v.tier == tr,
			act: func() { b.jsSetTier(t, tr) }})
	}
	rem := popItem{kind: itemToggle, id: "js-remember", label: i18n.T("jstier.remember_for", "Remember for {site}", "site", site), on: v.remembered && !v.temp}
	switch {
	case !v.canSave && b.isTabPrivate(t):
		rem.disabled, rem.hint = true, i18n.T("jstier.not_remembered_private", "Not remembered in private windows")
	case !v.canSave:
		rem.disabled, rem.hint = true, i18n.T("jstier.not_remembered_files", "Not remembered for local files")
	case v.temp:
		rem.hint = i18n.T("jstier.tab_only", "This tab only (saved: {tier})", "tier", jsTierLabel(v.saved))
	case v.remembered:
		rem.hint = i18n.T("jstier.remembered", "Remembered: {tier}", "tier", jsTierLabel(v.tier))
	default:
		rem.hint = i18n.T("jstier.using_default", "Using the default: {tier}", "tier", jsTierLabel(v.saved))
	}
	if !rem.disabled {
		rem.act = func() {
			if v.temp || v.remembered {
				b.jsPin(t)
			} else if b.prof != nil {
				b.prof.Prefs().SetSiteJSTier(v.key, v.tier) // remember the default tier for the site
				b.jsHintDone()
			}
			b.pop.dirty, b.dirtyCh = true, true
		}
	}
	return append(items, popItem{kind: itemSep}, rem)
}

// jsTierLabel is the tier's label in menus (profile.JSTier.Label in the
// UI language).
func jsTierLabel(t profile.JSTier) string {
	switch t {
	case profile.JSFirstParty:
		return i18n.T("jstier.label_first_party", "First-party only")
	case profile.JSAllowed:
		return i18n.T("jstier.label_allowed", "Allowed")
	}
	return i18n.T("jstier.label_blocked", "Blocked")
}

// jsSetTier applies a tier to the tab's site for this tab (back to the
// saved choice when equal) and reloads the page.
func (b *Browser) jsSetTier(t *tab, tier profile.JSTier) {
	v := b.jsViewOf(t)
	if !v.usable || !b.jsShown() {
		return
	}
	b.closePopup()
	if tier == v.tier {
		return
	}
	if tier == v.saved {
		t.js.del(v.key)
	} else {
		t.js.set(v.key, tier)
	}
	b.jsHintDone()
	b.userAction(t).Reload()
}

// jsOpenPopup opens the JavaScript popup, from the keyboard with the
// current tier focused.
func (b *Browser) jsOpenPopup(keyboard bool) {
	if !b.jsShown() || !b.chromeShown() {
		return
	}
	if b.pop.kind == popupJS {
		b.closePopup()
		return
	}
	b.openPopup(popupJS, keyboard)
	if keyboard {
		for i, it := range b.popupItems() {
			if it.kind == itemRadio && it.on {
				b.pop.focus = i
			}
		}
	}
}

// jsShortcut handles Ctrl+Shift+S (⇧⌘S): the JavaScript popup.
func (b *Browser) jsShortcut(e platform.KeyEvent) bool {
	if !accelMods(e.Mods) || !e.Mods.Shift() || e.Mods.Alt() || !strings.EqualFold(e.Key, jsShortcutKey) || !b.jsShown() {
		return false
	}
	if b.addrFocus {
		b.blurAddress()
	}
	b.jsOpenPopup(true)
	return true
}

// jsTierName is the tier's word in tooltips and accessible names.
func jsTierName(t profile.JSTier) string {
	switch t {
	case profile.JSFirstParty:
		return i18n.T("jstier.name_first_party", "first-party only")
	case profile.JSAllowed:
		return i18n.T("jstier.name_allowed", "allowed")
	}
	return i18n.T("jstier.name_blocked", "blocked")
}

// paintJSFirstParty draws the first-party tile: its left half filled,
// "J" on the fill and "S" beside it (half of the page's scripts run).
// A dashed outline and a corner dot mark a choice for this tab only.
func paintJSFirstParty(p *painter, tile geom.Rect, base float64, temp bool) {
	in := tile.Inset(0.75, 0.75, 0.75, 0.75)
	var half gfx.Path
	r := geom.Point{X: 3, Y: 3}
	half.RoundRect(tile.Min.X, tile.Min.Y, tile.W()/2, tile.H(), gfx.CornerRadii{r, {}, {}, r})
	p.c.Fill(&half, gfx.NonZero, colFocus)
	var path gfx.Path
	path.RoundRect(in.Min.X, in.Min.Y, in.W(), in.H(), gfx.UniformRadii(3))
	st := gfx.StrokeStyle{Width: 1.4}
	if temp {
		st.Dash = jsTempDash // jsbutton.go
	}
	p.c.Stroke(&path, st, colFocus)
	mid := tile.Min.X + tile.W()/2
	p.text("J", mid-p.measure("J")-0.5, base, 0, colOnAccent)
	p.text("S", mid+1, base, 0, colFocus)
	if temp {
		paintJSTempDot(p, tile)
	}
}

// A tab opened from a page (a link with target=_blank, window.open,
// middle-click, "Open link in new tab") starts with a copy of its
// opener's temporary tiers, so that a site the user allowed in a tab
// keeps working in the tabs it opens, until they close. Only within the
// same window and container: other windows (private ones included) and
// other containers start from their own profile's choices.

// openTabFromTab opens a tab requested by opener's page, in opener's
// container (or private session), with opener's temporary JavaScript tiers.
func (b *Browser) openTabFromTab(opener *tab, r engine.NewTabRequest) {
	if opener != nil && opener.priv {
		b.withPrivateTab(func() { b.jsFromOpener(opener, func() { b.openTabFromPage(r) }) })
		return
	}
	b.jsFromOpener(opener, func() { b.openTabFromPageIn(opener.ctr.id, r) }) // containers.go
}

// jsFromOpener runs fn, which opens tabs from opener's page.
func (b *Browser) jsFromOpener(opener *tab, fn func()) {
	saved := b.jsui.opener
	b.jsui.opener = opener
	defer func() { b.jsui.opener = saved }()
	fn()
}

// jsInherit gives a new tab its opener's temporary tiers (openTabFromPage).
func (b *Browser) jsInherit(t *tab) {
	o := b.jsui.opener
	if o == nil || o == t || t == nil || o.priv != t.priv || o.ctr.id != t.ctr.id || !b.hasTab(o) {
		return
	}
	o.js.mu.Lock()
	m := make(map[string]profile.JSTier, len(o.js.tier))
	for k, v := range o.js.tier {
		m[k] = v
	}
	o.js.mu.Unlock()
	t.js.mu.Lock()
	t.js.tier = m
	t.js.mu.Unlock()
}
