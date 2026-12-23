//go:build !windows

package netload

// osLanguages reads the POSIX locale environment. macOS GUI apps launched
// from Finder have no LANG; platform/darwin can call SetSystemLanguages
// with the AppleLanguages preference (see platform/TODO.md).
func osLanguages() []string { return envLanguages() }
