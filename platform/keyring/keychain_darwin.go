//go:build darwin && !ios

package keyring

import (
	"errors"
	"os"

	"browser/platform/darwin"
)

// The macOS Keychain: a generic-password item (service "Ombrine Safe
// Storage", account = vault id) holding the data key, through
// platform/darwin (Security.framework via purego). An item of an older
// version (service "browser-go Safe Storage") is read when the current
// one is missing and copied to a current item.

func disabled() bool { return os.Getenv("BROWSER_KEYRING") == "none" }

type keychain struct{}

func open() (Protector, error) {
	if !darwin.KeychainAvailable() {
		return nil, ErrUnavailable
	}
	return keychain{}, nil
}

func (keychain) Name() string { return "keychain" }

func (keychain) Protect(id string, key []byte) ([]byte, error) {
	if !validID(id) || len(key) == 0 || len(key) > maxKeyBytes {
		return nil, errors.New("keyring: bad arguments")
	}
	if err := darwin.KeychainSet(itemLabel, id, key); err != nil {
		return nil, err
	}
	got, err := darwin.KeychainGet(itemLabel, id, maxKeyBytes)
	if err != nil {
		return nil, err
	}
	same := string(got) == string(key)
	zero(got)
	if !same {
		return nil, errors.New("keyring: keychain item does not match")
	}
	return []byte("kc:" + id), nil
}

func (keychain) Unprotect(id string, blob []byte) ([]byte, error) {
	if !validID(id) || string(blob) != "kc:"+id {
		return nil, errors.New("keyring: blob does not belong to this keyring")
	}
	k, err := darwin.KeychainGet(itemLabel, id, maxKeyBytes)
	if errors.Is(err, darwin.ErrKeychainNotFound) {
		k, err = darwin.KeychainGet(legacyItemLabel, id, maxKeyBytes)
		if errors.Is(err, darwin.ErrKeychainNotFound) {
			return nil, ErrNotFound
		}
		if err == nil {
			// copy it to the current name (best effort; the old item
			// stays, so a failure here loses nothing)
			_ = darwin.KeychainSet(itemLabel, id, k)
		}
	}
	return k, err
}

func (keychain) Delete(id string) error {
	if !validID(id) {
		return errors.New("keyring: bad id")
	}
	err := darwin.KeychainDelete(itemLabel, id) // (a missing item is no error)
	if lerr := darwin.KeychainDelete(legacyItemLabel, id); err == nil {
		err = lerr
	}
	return err
}

func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
