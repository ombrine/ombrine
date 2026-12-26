//go:build (!linux && !windows && !darwin) || android || ios

package mediahelper

// No hardware or OS video codecs run out of process here (Android: none
// are built; other systems: none are implemented).
func init() { inProcess("no media helper on this platform") }

// Dispatch does nothing here: there is no media helper role.
func Dispatch() {}
