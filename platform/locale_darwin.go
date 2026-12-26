//go:build darwin && !ios

package platform

import "browser/platform/darwin"

// PreferredLanguages returns the user's preferred UI languages from the
// OS (BCP 47 tags, most preferred first), or nil where the platform has no
// such setting beyond the locale environment, which netload reads itself
// (netload.OSLanguages: LANGUAGE/LC_ALL/LC_MESSAGES/LANG, and the Windows
// UI language). On macOS it is [NSLocale preferredLanguages].
func PreferredLanguages() []string { return darwin.PreferredLanguages() }
