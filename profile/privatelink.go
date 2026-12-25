package profile

import "sort"

// A private profile linked to the regular profile of the same run
// (LinkRegular), as Firefox's private windows are to their profile:
//
//   - bookmarks are the regular profile's (ShareBookmarks);
//   - settings are the regular profile's: the UI edits them there (the
//     settings page of a private window is the regular profile's,
//     RegularProfile), and every change of a global setting, a site's
//     settings or a feature's settings section is copied into the private
//     profile's in-memory prefs, so private windows follow it at once;
//   - state created by browsing in a private window stays in the private
//     profile and is never copied either way: site settings changed from
//     a private window (site information), the per-site permission,
//     storage access and muted-site sections (privateLocalSections), and
//     everything outside the prefs (cookies, storage, history, cache).

// privateLocalSections are the extra prefs sections that hold per-site
// state or bookkeeping rather than settings: a private profile keeps its
// own (starting empty) and never takes the regular profile's.
var privateLocalSections = map[string]bool{
	"notificationPermissions": true, // engine/notifications.go
	"mediaPermissions":        true, // engine/permissions.go
	"clipboardPermissions":    true, // engine/clipboard_perm.go
	"gpuPermissions":          true, // engine/gpupolicy.go
	"hwVideoPermissions":      true, // engine/hwvpolicy.go
	storageAccessKey:          true, // privacy.go
	"mutedSites":              true, // ui/tabaudio.go
	"firstRun":                true, // engine/firstrun.go
	"uiHints":                 true, // ui/jsbutton.go
}

// LinkRegular links private profile p to from, the regular profile of
// the same run: p shares from's bookmarks, takes from's feature settings
// sections now and follows every later change of from's settings (see
// above). p's Close ends the link. Call it once, before p is used; it
// does nothing unless p is private and from is a regular profile.
func (p *Profile) LinkRegular(from *Profile) {
	if p == nil || !p.private || from == nil || from.private || from == p || p.regular != nil || from.prefs == nil || p.prefs == nil {
		return
	}
	p.ShareBookmarks(from)
	p.regular = from
	for _, k := range from.prefs.extraKeys() {
		if !privateLocalSections[k] {
			_ = p.prefs.SetExtra(k, from.prefs.Extra(k))
		}
	}
	p.regSub = from.prefs.Subscribe(func(c PrefsChange) { p.followRegular(from, c) })
}

// RegularProfile returns the regular profile p is linked to (nil: p is
// not a linked private profile).
func (p *Profile) RegularProfile() *Profile {
	if p == nil {
		return nil
	}
	return p.regular
}

// followRegular copies one change of from's prefs into p's.
func (p *Profile) followRegular(from *Profile, c PrefsChange) {
	ps := p.prefs
	switch {
	case c.Extra != "":
		if !privateLocalSections[c.Extra] {
			_ = ps.SetExtra(c.Extra, from.prefs.Extra(c.Extra))
		}
	case c.Site != "":
		if ss, ok := from.prefs.Site(c.Site); ok {
			_ = ps.SetSite(c.Site, ss)
		} else {
			_ = ps.RemoveSite(c.Site)
		}
	default:
		n := c.New.clone()
		_ = ps.Update(func(x *Prefs) { *x = n })
	}
}

// extraKeys returns the names of the extra sections, sorted.
func (s *PrefStore) extraKeys() []string {
	s.mu.Lock()
	keys := make([]string, 0, len(s.raw))
	for k := range s.raw {
		keys = append(keys, k)
	}
	s.mu.Unlock()
	sort.Strings(keys)
	return keys
}
