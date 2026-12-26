//go:build ios

package notify

// system returns nil on iOS (v1 uses in-browser toasts unless the shell
// registers a hostsvc.Notifier).
func system() Backend { return nil }
