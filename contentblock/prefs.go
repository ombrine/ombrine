package contentblock

import (
	"encoding/json"
	"net/url"
	"path/filepath"
	"slices"

	"browser/netload"
	"browser/profile"
)

// Profile integration: settings come from the profile's prefs
// (Prefs.ContentBlocking, Prefs.BlockLists, SiteSettings.ContentBlocking,
// whose ToggleBlock turns blocking off for a site), lists are kept in
// <profile>/contentblock.

// DirName is the profile subdirectory of the content blocker.
const DirName = "contentblock"

// PolicyFromPrefs returns the policy of a profile's settings.
func PolicyFromPrefs(ps *profile.PrefStore) Policy {
	p := ps.Get()
	some := false
	if !p.ContentBlocking {
		for _, se := range ps.Sites() {
			if se.ContentBlocking == profile.ToggleAllow {
				some = true
				break
			}
		}
	}
	return Policy{Enabled: p.ContentBlocking, Lists: p.BlockLists, SomeSite: some,
		EnabledFor: func(u *url.URL) bool { return ps.For(u).ContentBlocking }}
}

// NewForProfile returns the content blocker of a profile: lists in the
// profile directory, or for a private (in-memory) profile the regular
// profile's copies read-only (memory otherwise). fetch downloads lists
// (nil: no downloads; see HTTPFetcher). The policy follows the profile's
// settings until the returned cancel is called.
func NewForProfile(prof *profile.Profile, fetch FetchFunc) (*Service, func()) {
	opts := Options{Fetch: fetch}
	if d := prof.Dir(); d != "" {
		opts.Dir = filepath.Join(d, DirName)
	} else if d, err := profile.DefaultDir(); err == nil {
		opts.ReadOnlyDir = filepath.Join(d, DirName)
	}
	ps := prof.Prefs()
	if opts.Dir != "" {
		addQuickFixes(ps)
	}
	pol := PolicyFromPrefs(ps)
	opts.Policy = &pol
	s := New(opts)
	cancel := ps.Subscribe(func(c profile.PrefsChange) {
		if c.Extra != "" {
			return
		}
		s.SetPolicy(PolicyFromPrefs(ps))
	})
	return s, cancel
}

// quickFixesKey marks a profile whose list choice was given Quick fixes
// (addQuickFixes).
const quickFixesKey = "contentblock.quickFixes"

// addQuickFixes turns Quick fixes on, once, in a profile whose list
// choice has uBlock filters but not Quick fixes (the list came later
// and carries that list's urgent fixes). Choices without uBlock filters
// are left alone, and so is a profile where it was done already: a
// person who then turns Quick fixes off keeps it off.
func addQuickFixes(ps *profile.PrefStore) {
	p := ps.Get()
	if !slices.Contains(p.BlockLists, UBlockFiltersID) || len(ps.Extra(quickFixesKey)) != 0 {
		return
	}
	if !slices.Contains(p.BlockLists, QuickFixesID) {
		err := ps.Update(func(p *profile.Prefs) {
			if slices.Contains(p.BlockLists, UBlockFiltersID) && !slices.Contains(p.BlockLists, QuickFixesID) {
				p.BlockLists = append(slices.Clip(p.BlockLists), QuickFixesID)
			}
		})
		if err != nil {
			return
		}
	}
	_ = ps.SetExtra(quickFixesKey, json.RawMessage("1"))
}

// NewPrivate returns the content blocker of a private profile opened
// next to s's regular profile: its own policy (prof's prefs and site
// settings), "Proceed" exceptions, pages and request log, the regular
// profile's lists, compiled engine and own filters read-only, nothing
// written. cancel stops following prof's prefs (the private profile
// closes).
func (s *Service) NewPrivate(prof *profile.Profile) (*Service, func()) {
	opts := Options{ReadOnlyDir: s.readDir(), Rules: s.opts.Rules, threatsFrom: s}
	ps := prof.Prefs()
	pol := PolicyFromPrefs(ps)
	opts.Policy = &pol
	p := New(opts)
	if p.Engine() == starterEngine() && s.Engine() != nil {
		p.eng.Store(s.Engine()) // no cache on disk (memory-only lists): share the compiled engine
		s.mu.Lock()
		u := s.user
		s.mu.Unlock()
		p.mu.Lock() // p may be rebuilding already (New): buildOnce reads p.user under p.mu
		p.user = u
		p.mu.Unlock()
	}
	p.shareUserStyles(s)
	cancel := ps.Subscribe(func(c profile.PrefsChange) {
		if c.Extra != "" {
			return
		}
		p.SetPolicy(PolicyFromPrefs(ps))
	})
	return p, cancel
}

// ListLoader returns a loader for list downloads: no cookies, no cache,
// no content blocking, the profile's network state (its secure DNS
// resolver and added roots: lists are never fetched around them).
func ListLoader(prof *profile.Profile) *netload.Loader {
	l := &netload.Loader{MaxBodySize: MaxListBytes}
	if prof != nil {
		l.HSTS = prof.HSTS()
		l.Net = prof.NetworkState()
	}
	return l
}
