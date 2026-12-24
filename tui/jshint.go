package tui

import (
	"net/url"

	"browser/internal/i18n"
	"browser/profile"
)

// jsOffHint says once per site and session that JavaScript is off for
// the page just loaded (the profile's default for a person browsing):
// otherwise buttons and menus that need scripts silently do nothing.
func (a *app) jsOffHint(page string) {
	if a.status != "" || a.prof == nil {
		return
	}
	u, err := url.Parse(page)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" {
		return
	}
	k := profile.SiteKey(u)
	if k == "" || a.jsHinted[k] || len(a.jsHinted) > 1000 {
		return
	}
	off := !a.cfg.Scripting
	if !off {
		tier, ok := a.js.lookup(u)
		if !ok {
			tier = a.prof.Prefs().For(u).JSTier
		}
		off = tier == profile.JSBlocked
	}
	if !off {
		return
	}
	if a.jsHinted == nil {
		a.jsHinted = map[string]bool{}
	}
	a.jsHinted[k] = true
	if a.cfg.Scripting {
		a.setStatus(i18n.T("tui.jshint.off_site", "JavaScript is off for {site} (J: turn it on for this site)", "site", k), false)
	} else {
		a.setStatus(i18n.T("tui.jshint.off", "JavaScript is off (-js=false)"), false)
	}
}
