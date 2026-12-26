//go:build !darwin || ios

package platform

import (
	"browser/internal/androidenv"
	"browser/internal/iosenv"
)

// PreferredLanguages returns the user's preferred UI languages from the
// OS, or nil where the platform has no such setting beyond the locale
// environment, which netload reads itself (netload.OSLanguages:
// LANGUAGE/LC_ALL/LC_MESSAGES/LANG, and the Windows UI language). On macOS
// it is [NSLocale preferredLanguages] (locale_darwin.go); in the Android
// and iOS apps, the preferred languages passed by the shell.
func PreferredLanguages() []string {
	if androidenv.Active() {
		return androidenv.Locales()
	}
	if iosenv.Active() {
		return iosenv.Locales()
	}
	return nil
}
