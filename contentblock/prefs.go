package contentblock

import (
	"net/url"
	"path/filepath"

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
	return Policy{Enabled: p.ContentBlocking, Lists: p.BlockLists,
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

// ListLoader returns a loader for list downloads: no cookies, no cache,
// no content blocking, the profile's network state.
func ListLoader(prof *profile.Profile) *netload.Loader {
	l := &netload.Loader{MaxBodySize: MaxListBytes}
	if prof != nil {
		l.HSTS = prof.HSTS()
	}
	return l
}
