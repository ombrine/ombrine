package ui

import (
	"time"

	"browser/contentblock"
	"browser/internal/i18n"
	"browser/profile"
)

// The shield popup's global rows: "Pause blocking everywhere" (for a
// while or until the browser restarts; session only, nothing is saved)
// and "Hide cookie banners" (turns the cookie-banner lists of the
// catalog on or off in the profile's list choice).

// shieldPauseItems are the pause rows: the paused state with "Resume",
// or the pause choices.
func (b *Browser) shieldPauseItems() []popItem {
	svc := b.tabContentBlocker(b.pop.tab)
	prof := b.tabProfile(b.pop.tab)
	if svc == nil || prof == nil || !prof.Prefs().Get().ContentBlocking {
		return nil
	}
	reload := func() {
		b.closePopup()
		if t := b.pop.tab; t != nil && b.hasTab(t) {
			b.reloadTab(t)
		} else if t := b.cur(); t != nil {
			b.reloadTab(t)
		}
	}
	if paused, until := svc.Paused(); paused {
		label := i18n.T("shield_pause.until_restart", "Blocking paused everywhere until restart")
		if !until.IsZero() {
			label = i18n.T("shield_pause.until", "Blocking paused everywhere until {time}", "time", i18n.Time(until))
		}
		return []popItem{
			{kind: itemNote, id: "cbpaused", label: label},
			{kind: itemAction, id: "cbresume", label: i18n.T("shield_pause.resume", "Resume blocking"), act: func() { svc.Resume(); reload() }},
		}
	}
	pause := func(d time.Duration) func() { return func() { svc.Pause(d); reload() } }
	return []popItem{
		{kind: itemAction, id: "cbpause15", label: i18n.T("shield_pause.pause15", "Pause everywhere for 15 minutes"), act: pause(15 * time.Minute)},
		{kind: itemAction, id: "cbpause", label: i18n.T("shield_pause.pause", "Pause everywhere until restart"), act: pause(0)},
	}
}

// shieldCookieItem is the "Hide cookie banners" switch.
func (b *Browser) shieldCookieItem() (popItem, bool) {
	if b.tabContentBlocker(b.pop.tab) == nil || b.prof == nil || len(contentblock.CookieLists()) == 0 {
		return popItem{}, false
	}
	ps := b.mainPrefs() // jsbutton.go: a global setting, the regular profile's (private windows follow)
	if ps == nil {
		return popItem{}, false
	}
	g := ps.Get()
	if !g.ContentBlocking {
		return popItem{}, false
	}
	on := contentblock.HidesCookieBanners(g.BlockLists)
	hint := i18n.T("shield_pause.cookies_off", "Off: cookie notices are shown")
	if on {
		hint = i18n.T("shield_pause.cookies_on", "Cookie notices are hidden on all sites")
	}
	return popItem{kind: itemToggle, id: "cbcookies", label: i18n.T("shield_pause.cookies", "Hide cookie banners"), on: on, hint: hint, act: func() {
		ps.Update(func(p *profile.Prefs) { p.BlockLists = contentblock.WithCookieLists(p.BlockLists, !on) })
		b.closePopup()
	}}, true
}
