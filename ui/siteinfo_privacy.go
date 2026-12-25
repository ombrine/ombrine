package ui

import (
	"net/url"

	"browser/internal/i18n"
	"browser/netload"
	"browser/profile"
)

// Privacy items of the site information popup (siteinfo.go):
//
//   - http pages of this computer (localhost, 127.0.0.0/8, ::1,
//     *.localhost) are secure contexts (netload.IsPotentiallyTrustworthy,
//     as in Chromium): they get the neutral "i" icon, not the warning
//     triangle;
//   - "Cookies of embedded sites" is the site's third-party cookie
//     exception (profile.SiteSettings.ThirdPartyCookies): on lets the
//     sites this page embeds use their usual cookies while it is the
//     top-level site (single sign-on), off keeps them separate per site
//     (or blocked, as the global setting says).

// httpIsLocal reports whether an http URL addresses this computer.
func httpIsLocal(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && netload.IsPotentiallyTrustworthy(u)
}

// siteCookieToggle is the popup's third-party cookie toggle for site key.
func (b *Browser) siteCookieToggle(key string) popItem {
	ps := b.tabProfile(b.pop.tab).Prefs()
	g := ps.Get()
	globalOn := g.ThirdPartyCookies == profile.CookiesAllow
	ss, _ := ps.Site(key)
	on := ss.ThirdPartyCookies.Resolve(globalOn)
	hint := i18n.T("siteinfo_privacy.partitioned", "Kept separate per site")
	switch {
	case on:
		hint = i18n.T("siteinfo_privacy.allowed", "Allowed (for sign-in and embedded logins)")
	case ss.ThirdPartyCookies == profile.ToggleBlock || g.ThirdPartyCookies == profile.CookiesBlock:
		hint = i18n.T("siteinfo_privacy.blocked", "Blocked")
	}
	return popItem{kind: itemToggle, id: "tpc", label: i18n.T("siteinfo_privacy.label", "Cookies of embedded sites"), on: on, hint: hint,
		act: func() { b.setSiteToggle("tpc", !on, globalOn) }}
}
