//go:build !windows

package netload

// osLanguages reads the POSIX locale environment. macOS GUI apps launched
// from Finder have no LANG; cmd/browser prefers platform.PreferredLanguages
// ([NSLocale preferredLanguages]) there.
func osLanguages() []string { return envLanguages() }
