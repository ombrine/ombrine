package tui

import (
	"net/url"
	"sync"

	"browser/internal/i18n"
	"browser/profile"
)

// Per-site JavaScript in text mode. Scripts run by default unless the
// user chose another global tier in about:settings, as in the GUI; J
// moves the current site to the next trust tier for the rest of the
// session (blocked, first-party only, allowed, blocked again: see
// profile.JSTier and engine/sitesettings.go), like the GUI toolbar's
// JavaScript popup, and reloads. Remembered choices are the profile's
// site settings (about:settings). Without a site (about:, file:, data:
// pages) or with -js=false, J switches scripting as a whole.

// siteJS holds the session's temporary per-site choices (site key ->
// tier). Read by engine loops through lookup.
type siteJS struct {
	mu   sync.Mutex
	tier map[string]profile.JSTier
}

// lookup is engine.Config.SiteJSTier.
func (s *siteJS) lookup(top *url.URL) (profile.JSTier, bool) {
	k := profile.SiteKey(top)
	if k == "" {
		return profile.JSBlocked, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.tier[k]
	return v, ok
}

// toggleSiteScripts moves the current site to the next JavaScript tier
// for this session and reloads; false when J should switch scripting as
// a whole.
func (a *app) toggleSiteScripts() bool {
	if !a.cfg.Scripting || a.prof == nil {
		return false
	}
	u, err := url.Parse(a.url)
	k := profile.SiteKey(u)
	if err != nil || k == "" {
		return false
	}
	cur, ok := a.js.lookup(u)
	if !ok {
		cur = a.prof.Prefs().For(u).JSTier
	}
	next := cur.Next()
	a.js.mu.Lock()
	if a.js.tier == nil {
		a.js.tier = map[string]profile.JSTier{}
	}
	if _, had := a.js.tier[k]; had || len(a.js.tier) < profile.MaxSiteOverrides {
		a.js.tier[k] = next
	}
	a.js.mu.Unlock()
	a.page.Reload()
	switch next {
	case profile.JSAllowed:
		a.setStatus(i18n.T("tui.jssite.allowed", "JavaScript allowed for {site} until you quit", "site", k), false)
	case profile.JSFirstParty:
		a.setStatus(i18n.T("tui.jssite.first_party", "JavaScript first-party only for {site} until you quit (J: allow)", "site", k), false)
	default:
		a.setStatus(i18n.T("tui.jssite.blocked", "JavaScript blocked for {site} until you quit", "site", k), false)
	}
	return true
}
