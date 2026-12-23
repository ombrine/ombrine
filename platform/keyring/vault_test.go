//go:build linux

package keyring

import (
	"testing"

	"browser/platform/internal/dbus/dbustest"
	"browser/profile/vault"
)

// End to end with the Secret Service protector on the test bus: once a
// keyring vault gets a primary password, no item is left in the keyring
// that another client of the session bus could read to decrypt the
// vault (the data key is rotated and the old item deleted).
func TestPrimaryPasswordRemovesSecretServiceItem(t *testing.T) {
	b := dbustest.New(t)
	f := &fakeSS{}
	f.install(b)
	dir := t.TempDir()
	v := vault.Open(dir, vault.Options{Protector: NewSecretService(b.Addr), Iterations: 100000})
	if err := v.SaveLogin("https://bank.example", "alice", "s3cret", false); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	n := len(f.items)
	f.mu.Unlock()
	if n != 1 {
		t.Fatalf("keyring items after first save: %d", n)
	}
	if err := v.SetPrimaryPassword("", "correct horse battery staple"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	n = len(f.items)
	f.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d Secret Service item(s) left after switching to a primary password", n)
	}
	// and back: a fresh item for a fresh key, which opens the vault
	if err := v.SetPrimaryPassword("correct horse battery staple", ""); err != nil {
		t.Fatal(err)
	}
	v.Close()
	v = vault.Open(dir, vault.Options{Protector: NewSecretService(b.Addr)})
	if st, err := v.State(); st != vault.StateOpen || v.Count() != 1 {
		t.Fatalf("reopen in keyring mode: %v %v count %d", st, err, v.Count())
	}
}
