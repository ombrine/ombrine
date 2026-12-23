//go:build !darwin

package platform

// PreferredLanguages returns the user's preferred UI languages from the
// OS, or nil where the platform has no such setting beyond the locale
// environment, which netload reads itself (netload.OSLanguages:
// LANGUAGE/LC_ALL/LC_MESSAGES/LANG, and the Windows UI language). On macOS
// it is [NSLocale preferredLanguages] (locale_darwin.go).
func PreferredLanguages() []string { return nil }
