package ui

import (
	"net/url"

	"browser/engine"
	"browser/internal/brand"
	"browser/internal/i18n"
	"browser/netload"
	"browser/profile"
)

// "Browser identity for this site" (engine/uaidentity.go): a row of the
// site information popup opens a popup listing the browsers (Automatic,
// Chrome, Edge, Firefox, Safari, the command-line tools curl and wget)
// and systems (Automatic, Windows, macOS, Linux, Android, iOS) a site can
// see, only the combinations that exist being enabled, and "Use the
// default". A choice is saved as the site's override in the profile's
// prefs (session-only in private windows, whose prefs live in memory)
// and reloads the tab; the popup stays open so that the browser and the
// system can both be changed. The global default is in about:settings,
// Site compatibility.

// uaIDView is what the popup describes.
type uaIDView struct {
	ok       bool
	site     string // profile.SiteKey of the tab's page
	ps       *profile.PrefStore
	eff      netload.UAIdentity // the identity in force
	override bool               // the site has its own
	def      netload.UAIdentity // the global default
}

func (b *Browser) uaIDViewOf() uaIDView {
	t := b.pop.tab
	if t == nil || !b.hasTab(t) || b.prof == nil {
		return uaIDView{}
	}
	u, err := url.Parse(b.pop.url)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return uaIDView{}
	}
	site := profile.SiteKey(u)
	if site == "" {
		return uaIDView{}
	}
	ps := b.tabProfile(t).Prefs()
	v := uaIDView{ok: true, site: site, ps: ps, def: engine.UAIdentityDefault(ps)}
	v.eff, v.override = engine.UAIdentitySite(ps, site)
	if !v.override {
		v.eff = v.def
	}
	return v
}

// uaIDSiteItem is the site information popup's row (ok false: none, for
// pages that are not on an http(s) site).
func (b *Browser) uaIDSiteItem() (popItem, bool) {
	v := b.uaIDViewOf()
	if !v.ok {
		return popItem{}, false
	}
	hint := engine.UAIdentityLabel(v.eff)
	if !v.override {
		hint = i18n.T("uaid.hint_default", "Default: {identity}", "identity", hint)
	}
	return popItem{kind: itemAction, id: "uaid", label: i18n.T("uaid.site_item", "Browser identity for this site"), hint: hint, sub: true,
		act: func() { b.openUAIDPopup() }}, true
}

// openUAIDPopup replaces the site information popup with the identity
// popup for the same tab and page.
func (b *Browser) openUAIDPopup() {
	t, u := b.pop.tab, b.pop.url
	b.openPopup(popupUAIdentity, false)
	b.pop.tab, b.pop.url = t, u
	b.pop.dirty, b.dirtyCh = true, true
}

// uaIDItems are the rows of the identity popup.
func (b *Browser) uaIDItems() []popItem {
	v := b.uaIDViewOf()
	if !v.ok {
		return []popItem{{kind: itemHeader, label: i18n.T("uaid.no_site", "This page has no site to set an identity for")}}
	}
	items := []popItem{
		{kind: itemHeader, id: "uaid-head", label: i18n.T("uaid.popup_head", "Browser identity for {site}", "site", clipRunes(v.site, 80))},
		{kind: itemRadio, id: "uaid-default", label: i18n.T("uaid.use_default", "Use the default ({identity})", "identity", engine.UAIdentityLabel(v.def)), on: !v.override,
			act: func() { b.uaIDSet(v, netload.UAIdentity{}, true) }},
		{kind: itemSep},
		{kind: itemHeader, id: "uaid-browsers", label: i18n.T("uaid.browser", "Browser")},
	}
	for _, br := range netload.UABrowsers {
		br := br
		items = append(items, popItem{kind: itemRadio, id: "uaid-b-" + string(br), label: engine.UABrowserLabel(br), on: v.override && v.eff.Browser == br,
			act: func() {
				b.uaIDSet(v, engine.NormalizeUAIdentity(netload.UAIdentity{Browser: br, OS: v.eff.OS}), false)
			}})
	}
	items = append(items, popItem{kind: itemHeader, id: "uaid-oses", label: i18n.T("uaid.os", "Operating system")})
	dev := netload.DeviceUAOS()
	tool := v.eff.Browser.IsTool()
	for _, o := range netload.UAOSes {
		o := o
		id := netload.UAIdentity{Browser: v.eff.Browser, OS: o}
		items = append(items, popItem{kind: itemRadio, id: "uaid-o-" + string(o), label: engine.UAOSLabel(o), on: v.override && !tool && v.eff.OS == o,
			disabled: tool || !id.Valid(dev),
			act:      func() { b.uaIDSet(v, id, false) }})
	}
	return append(items, popItem{kind: itemSep},
		popItem{kind: itemNote, id: "uaid-note", label: i18n.T("uaid.popup_note", "The page reloads. {name}'s engine stays the same.", "name", brand.Name)},
		popItem{kind: itemLink, id: "uaid-settings", label: i18n.T("uaid.more", "Learn more and set the default"), act: func() {
			b.closePopup()
			b.openSettings("about:settings#site-compat")
		}})
}

// uaIDSet saves the site's identity (reset: forget it) and reloads the
// tab when the identity in force changed.
func (b *Browser) uaIDSet(v uaIDView, id netload.UAIdentity, reset bool) {
	if !v.ok {
		return
	}
	before := v.eff
	var err error
	if reset {
		err = engine.ClearUAIdentitySite(v.ps, v.site)
		id = v.def
	} else {
		err = engine.SetUAIdentitySite(v.ps, v.site, id)
	}
	if err == nil && id != before {
		if t := b.pop.tab; t != nil && b.hasTab(t) {
			b.userAction(t).Reload()
		}
	}
	b.pop.dirty, b.dirtyCh = true, true
}
