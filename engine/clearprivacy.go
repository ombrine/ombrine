package engine

import (
	"browser/js"
	"browser/profile"
)

// clearPrivacyState drops the per-profile state that clearing cookies and
// site data must take along although it lives elsewhere: Storage Access
// grants (permission prefs) and the media device-id salt (sites would
// otherwise recognize the user by enumerateDevices ids).
func clearPrivacyState(p *profile.Profile) {
	if p == nil {
		return
	}
	p.RevokeStorageAccess("", "")
	if ps := p.PermissionPrefs(); ps != nil {
		_ = ResetMediaDeviceIDs(ps)
	}
}

// clearCodeCache drops the process-wide JS code cache (compiled scripts
// keyed by top-level site): clearing the cache clears it too.
func clearCodeCache() { js.ClearCodeCache() }
