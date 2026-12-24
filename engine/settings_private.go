package engine

import "browser/profile"

// about:settings in a private window, Firefox-style: the page is the
// regular profile's settings page. Every global setting changed there
// (appearance, privacy, search, JavaScript tier, content blocking,
// downloads, feature sections...) is saved in the regular profile, and
// the private profile follows it (profile.LinkRegular). Per-site state
// created by browsing in the private window (permissions granted there,
// site information choices, temporary JavaScript choices) stays in the
// private profile and is not listed. "Clear browsing data" clears the
// regular profile, as Firefox's does, and the same kinds of data of the
// private session; the page says so. A private profile without a regular
// one (a -private run) keeps its own in-memory settings page.

// settingsProfile returns the profile about:settings shows for a page of
// profile prof: the regular profile of a linked private profile, else
// prof itself.
func settingsProfile(prof *profile.Profile) *profile.Profile {
	if reg := prof.RegularProfile(); reg != nil {
		return reg
	}
	return prof
}

// privateSettingsContext points c (built for a private window's page) at
// the regular profile reg; the private session's profile and download
// list are kept for clearing. The returned function releases what it
// borrowed.
func (p *Page) privateSettingsContext(c *SettingsContext, reg *profile.Profile) (release func()) {
	release = func() {}
	c.privProf, c.privDM = c.Profile, c.dm
	c.Profile, c.Prefs, c.PrivateWindow, c.dm = reg, reg.Prefs(), true, nil
	if f := p.cfg.RegularDownloads; f != nil {
		if m, rel := f(); m != nil {
			c.dm = m
			if rel != nil {
				release = rel
			}
		}
	}
	return release
}
