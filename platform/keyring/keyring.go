// Package keyring protects the password store's data key with the
// operating system's credential store:
//
//   - Linux and other Unix desktops: the Secret Service D-Bus API
//     (org.freedesktop.secrets: GNOME Keyring, KWallet 5.97+, KeePassXC)
//     over platform/internal/dbus. The data key is stored as a secret
//     item ("Ombrine Safe Storage", attributes application=ombrine
//     and ombrine-vault=<vault id>) in the default collection; the
//     transfer uses the dh-ietf1024-sha256-aes128-cbc-pkcs7 session
//     algorithm, falling back to "plain" over the local bus.
//   - Windows: DPAPI (CryptProtectData, current user, no UI) via syscall;
//     the vault keeps the encrypted blob.
//   - macOS: a generic-password Keychain item via platform/darwin
//     (purego).
//
// Every Protector satisfies profile/vault.Protector. Open reports
// ErrUnavailable when there is no usable keyring (headless sessions,
// no Secret Service provider); the vault then asks the user for a
// primary password or for consent to plaintext storage.
//
// The keyring and the bus are untrusted peers: replies are bounded and
// validated, every call has a timeout, and a misbehaving keyring yields
// an error, never a panic or a hang.
package keyring

import (
	"errors"
	"time"

	"browser/internal/brand"
	"browser/platform/internal/hostsvc"
)

// ErrUnavailable is returned by Open when no OS keyring can be used.
var ErrUnavailable = errors.New("keyring: no OS keyring available")

// ErrNotFound is returned by Unprotect when the keyring has no secret
// for the vault (deleted by the user, another machine).
var ErrNotFound = errors.New("keyring: secret not found")

// Protector is the keyring interface (identical to vault.Protector).
type Protector interface {
	Name() string
	Protect(id string, key []byte) ([]byte, error)
	Unprotect(id string, blob []byte) ([]byte, error)
}

// Deleter is implemented by protectors that store the secret in the
// keyring (not DPAPI): Delete removes the secret of vault id.
type Deleter interface {
	Delete(id string) error
}

// Item metadata shared by the backends.
const (
	itemLabel   = brand.Name + " Safe Storage"
	appName     = brand.ID
	vaultAttr   = brand.ID + "-vault"
	maxKeyBytes = 1024
)

// Item metadata of versions released before the rename (browser-go).
// Their items are still read when no current item exists, and copied to
// a current item then (the old item is kept, so no key is ever lost);
// Delete removes both.
const (
	legacyItemLabel = brand.LegacyName + " Safe Storage"
	legacyAppName   = brand.LegacyName
	legacyVaultAttr = brand.LegacyName + "-vault"
)

// Timeouts.
var (
	callTimeout = 10 * time.Second
	// promptTimeout bounds how long an unlock prompt of the keyring
	// (the user typing the login password) may take.
	promptTimeout = 3 * time.Minute
)

func validID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Open returns the OS keyring, or ErrUnavailable. On Linux it contacts
// the session bus (bounded by a timeout), so call it off the UI thread.
// $BROWSER_KEYRING=none disables the keyring (tests, kiosk setups).
func Open() (Protector, error) {
	if disabled() {
		return nil, ErrUnavailable
	}
	if h := hostsvc.Get(); h != nil && h.Keyring != nil {
		return h.Keyring, nil // the Android Keystore, through the app's shell
	}
	return open()
}
