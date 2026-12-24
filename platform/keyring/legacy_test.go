//go:build linux

package keyring

import (
	"bytes"
	"testing"

	"browser/platform/internal/dbus"
	"browser/platform/internal/dbus/dbustest"
)

// An item stored before the rename (browser-go attributes) is read when
// no current item exists, copied to a current item, and kept.
func TestSecretServiceLegacyItem(t *testing.T) {
	b := dbustest.New(t)
	f := &fakeSS{}
	f.install(b)
	kr := NewSecretService(b.Addr)
	key := bytes.Repeat([]byte{9}, 32)
	f.mu.Lock()
	f.items = map[dbus.ObjectPath]*fakeItem{colPath + "/old": {attrs: legacyAttrs(testID), secret: key}}
	f.mu.Unlock()
	blob := []byte("ss:" + testID)
	got, err := kr.Unprotect(testID, blob)
	if err != nil || !bytes.Equal(got, key) {
		t.Fatalf("unprotect legacy: %x %v", got, err)
	}
	f.mu.Lock()
	var cur, old int
	for _, it := range f.items {
		switch {
		case it.attrs[vaultAttr] == testID && it.attrs["application"] == appName && bytes.Equal(it.secret, key):
			cur++
		case it.attrs[legacyVaultAttr] == testID:
			old++
		}
	}
	f.mu.Unlock()
	if cur != 1 || old != 1 {
		t.Fatalf("after migration: %d current, %d old items", cur, old)
	}
	// the current item is read now, even with the old one gone
	f.mu.Lock()
	delete(f.items, colPath+"/old")
	f.mu.Unlock()
	if got, err := kr.Unprotect(testID, blob); err != nil || !bytes.Equal(got, key) {
		t.Fatalf("unprotect migrated: %x %v", got, err)
	}
	// Delete removes current and old items
	f.mu.Lock()
	f.items[colPath+"/old2"] = &fakeItem{attrs: legacyAttrs(testID), secret: key}
	f.mu.Unlock()
	if err := kr.(Deleter).Delete(testID); err != nil {
		t.Fatal(err)
	}
	if _, err := kr.Unprotect(testID, blob); err != ErrNotFound {
		t.Fatalf("after delete: %v", err)
	}
}

// Several old items: all are offered, none is copied (only the vault
// knows which one opens it), and a current item takes precedence.
func TestSecretServiceLegacyItems(t *testing.T) {
	b := dbustest.New(t)
	f := &fakeSS{}
	f.install(b)
	kr := NewSecretService(b.Addr)
	k1, k2 := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	f.mu.Lock()
	f.items = map[dbus.ObjectPath]*fakeItem{
		colPath + "/a": {attrs: legacyAttrs(testID), secret: k1},
		colPath + "/b": {attrs: legacyAttrs(testID), secret: k2},
	}
	f.mu.Unlock()
	keys, err := kr.(MultiUnprotector).UnprotectAll(testID, []byte("ss:"+testID))
	if err != nil || len(keys) != 2 {
		t.Fatalf("UnprotectAll: %d keys, %v", len(keys), err)
	}
	f.mu.Lock()
	n := len(f.items)
	f.mu.Unlock()
	if n != 2 {
		t.Fatalf("%d items after reading two old ones", n)
	}
	k3 := bytes.Repeat([]byte{3}, 32)
	if _, err := kr.Protect(testID, k3); err != nil {
		t.Fatal(err)
	}
	if got, err := kr.Unprotect(testID, []byte("ss:"+testID)); err != nil || !bytes.Equal(got, k3) {
		t.Fatalf("current item not preferred: %x %v", got, err)
	}
}
