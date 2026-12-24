package engine

import "browser/profile"

// The pop-ups site setting (about:settings Site settings, the site
// information popup; profile.SiteSettings.Popups), as in Chromium's
// "Pop-ups and redirects" content setting:
//
//   - Default: a page opens a new tab or window (window.open, a link or
//     form with a new-tab target) only with transient user activation,
//     which the open consumes (policy.go openTab).
//   - Allow: the site's pages may also open them without a user gesture.
//   - Block: window.open of a new tab or window is refused even with a
//     user gesture; links with target=_blank that the user activates
//     still open (they are not pop-ups).
//
// The setting of the top-level document's site applies to the whole page,
// frames included. Sandboxing (allow-popups) is checked first and is
// never relaxed by Allow.

// popupSetting returns the pop-ups choice for ds's page.
func (ds *docState) popupSetting() profile.Toggle {
	prof := ds.p.cfg.Profile
	if prof == nil {
		return profile.ToggleDefault
	}
	top := ds.topDoc()
	if top == nil || top.url == nil {
		return profile.ToggleDefault
	}
	key := profile.SiteKey(top.url)
	if key == "" {
		return profile.ToggleDefault
	}
	ss, ok := prof.Prefs().Site(key)
	if !ok {
		return profile.ToggleDefault
	}
	return ss.Popups
}

// popupsWithoutGesture reports whether ds's page may open new tabs
// without user activation.
func (ds *docState) popupsWithoutGesture() bool {
	return ds.popupSetting() == profile.ToggleAllow
}

// windowOpenBlocked reports (and logs) whether a window.open into a new
// tab is refused by the site's pop-ups setting.
func (ds *docState) windowOpenBlocked(rawURL string) bool {
	if ds.popupSetting() != profile.ToggleBlock {
		return false
	}
	ds.p.console("error", "Blocked opening '"+redactRaw(rawURL)+"' in a new window: pop-ups are blocked on this site (Site settings)")
	return true
}
