package ui

import (
	"net/url"

	"browser/engine"
	"browser/internal/i18n"
	"browser/profile"
)

// "Autoplay" (engine/autoplay.go): a row of the site information popup
// opens a popup with "Use the default" and the four settings (Allow audio
// and video, Limit sound, Block audio, Block audio and video). A choice
// is saved as the site's exception in the tab's profile prefs
// (session-only in private windows, whose prefs live in memory) and
// reloads the tab, the page reading the setting when it loads. The
// global setting and the list of exceptions are in about:settings,
// Autoplay.

// autoplayView is what the popup describes.
type autoplayView struct {
	ok   bool
	site string // profile.SiteKey of the tab's page
	ps   *profile.PrefStore
	own  engine.AutoplayMode // the site's exception (AutoplayUnset: none)
	def  engine.AutoplayMode // the global setting
}

func (v autoplayView) eff() engine.AutoplayMode {
	if v.own != engine.AutoplayUnset {
		return v.own
	}
	return v.def
}

func (b *Browser) autoplayViewOf() autoplayView {
	t := b.pop.tab
	if t == nil || !b.hasTab(t) || b.prof == nil {
		return autoplayView{}
	}
	u, err := url.Parse(b.pop.url)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return autoplayView{}
	}
	site := profile.SiteKey(u)
	if site == "" {
		return autoplayView{}
	}
	ps := b.tabProfile(t).Prefs() // the store the tab's pages read (engine/autoplay.go)
	return autoplayView{ok: true, site: site, ps: ps, own: engine.AutoplaySiteMode(ps, site), def: engine.AutoplayGlobalMode(ps)}
}

// autoplaySiteItem is the site information popup's row (ok false: none,
// for pages that are not on an http(s) site).
func (b *Browser) autoplaySiteItem() (popItem, bool) {
	v := b.autoplayViewOf()
	if !v.ok {
		return popItem{}, false
	}
	hint := engine.AutoplayModeLabel(v.eff())
	if v.own == engine.AutoplayUnset {
		hint = i18n.T("autoplay.hint_default", "Default: {mode}", "mode", hint)
	}
	return popItem{kind: itemAction, id: "autoplay", label: i18n.T("autoplay.label", "Autoplay"), hint: hint, sub: true,
		act: func() { b.openAutoplayPopup() }}, true
}

// openAutoplayPopup replaces the site information popup with the
// autoplay popup for the same tab and page.
func (b *Browser) openAutoplayPopup() {
	t, u := b.pop.tab, b.pop.url
	b.openPopup(popupAutoplay, false)
	b.pop.tab, b.pop.url = t, u
	b.pop.dirty, b.dirtyCh = true, true
}

// autoplayItems are the rows of the autoplay popup.
func (b *Browser) autoplayItems() []popItem {
	v := b.autoplayViewOf()
	if !v.ok {
		return []popItem{{kind: itemHeader, label: i18n.T("autoplay.no_site", "This page has no site to set autoplay for")}}
	}
	items := []popItem{
		{kind: itemHeader, id: "ap-head", label: i18n.T("autoplay.popup_head", "Autoplay on {site}", "site", clipRunes(v.site, 80))},
		{kind: itemRadio, id: "ap-default", label: i18n.T("autoplay.use_default", "Use the default ({mode})", "mode", engine.AutoplayModeLabel(v.def)),
			on: v.own == engine.AutoplayUnset, act: func() { b.autoplaySet(v, engine.AutoplayUnset) }},
		{kind: itemSep},
	}
	for _, m := range engine.AutoplayModes {
		m := m
		items = append(items, popItem{kind: itemRadio, id: "ap-" + string(m), label: engine.AutoplayModeLabel(m), on: v.own == m,
			act: func() { b.autoplaySet(v, m) }})
	}
	return append(items, popItem{kind: itemSep},
		popItem{kind: itemNote, id: "ap-note", label: i18n.T("autoplay.popup_note", "The page reloads.")},
		popItem{kind: itemLink, id: "ap-settings", label: i18n.T("autoplay.more", "Set the default and see all sites"), act: func() {
			b.closePopup()
			b.openSettings("about:settings#autoplay")
		}})
}

// autoplaySet saves the site's exception (AutoplayUnset: forget it) and
// reloads the tab when the setting in force changed.
func (b *Browser) autoplaySet(v autoplayView, m engine.AutoplayMode) {
	if !v.ok {
		return
	}
	before := v.eff()
	err := engine.SetAutoplaySiteMode(v.ps, v.site, m)
	v.own = m
	if err == nil && v.eff() != before {
		if t := b.pop.tab; t != nil && b.hasTab(t) {
			b.userAction(t).Reload()
		}
	}
	b.pop.dirty, b.dirtyCh = true, true
}
