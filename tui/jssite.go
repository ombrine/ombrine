package tui

import (
	"net/url"
	"sync"

	"browser/profile"
)

// Per-site JavaScript in text mode. The profile blocks scripts by default
// for a person browsing (cmd/browser openProfile), as in the GUI; J then
// allows (or blocks) the current site for the rest of the session, like
// the GUI toolbar's JavaScript button, and reloads. Remembered choices are
// the profile's site settings (about:settings). Without a site (about:,
// file:, data: pages) or with -js=false, J switches scripting as a whole.

// siteJS holds the session's temporary per-site choices (site key ->
// allowed). Read by engine loops through lookup.
type siteJS struct {
	mu    sync.Mutex
	allow map[string]bool
}

// lookup is engine.Config.SiteJavaScript.
func (s *siteJS) lookup(top *url.URL) (bool, bool) {
	k := profile.SiteKey(top)
	if k == "" {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.allow[k]
	return v, ok
}

// toggleSiteScripts flips JavaScript for the current site for this
// session and reloads; false when J should switch scripting as a whole.
func (a *app) toggleSiteScripts() bool {
	if !a.cfg.Scripting || a.prof == nil {
		return false
	}
	u, err := url.Parse(a.url)
	k := profile.SiteKey(u)
	if err != nil || k == "" {
		return false
	}
	on, ok := a.js.lookup(u)
	if !ok {
		on = a.prof.Prefs().For(u).JavaScript
	}
	a.js.mu.Lock()
	if a.js.allow == nil {
		a.js.allow = map[string]bool{}
	}
	if len(a.js.allow) < profile.MaxSiteOverrides {
		a.js.allow[k] = !on
	}
	a.js.mu.Unlock()
	a.page.Reload()
	if !on {
		a.setStatus("JavaScript allowed for "+k+" until you quit", false)
	} else {
		a.setStatus("JavaScript blocked for "+k+" until you quit", false)
	}
	return true
}
