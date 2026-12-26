//go:build ios

package keyring

import "os"

func disabled() bool { return os.Getenv("BROWSER_KEYRING") == "none" }

// open falls back to ErrUnavailable; when the iOS shell is connected,
// keyring.Open returns hostsvc.Get().Keyring (iOS Keychain via the
// shell protocol) before calling open.
func open() (Protector, error) { return nil, ErrUnavailable }
