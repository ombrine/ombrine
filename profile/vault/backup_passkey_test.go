package vault

import (
	"testing"
	"time"
)

// Passkeys travel in Data: Export keeps the private keys, Import merges
// by account (site and user handle), newer wins, and replace swaps.
func TestBackupPasskeys(t *testing.T) {
	src := Open(t.TempDir(), Options{Protector: &fakeKeyring{}})
	if _, err := src.SavePasskey(testPasskey("example.com", 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := src.SavePasskey(testPasskey("other.org", 2)); err != nil {
		t.Fatal(err)
	}
	d, err := src.Export()
	if err != nil || len(d.Passkeys) != 2 || len(d.Passkeys[0].PrivateKey) == 0 {
		t.Fatalf("export: %d passkeys, %v", len(d.Passkeys), err)
	}

	dst := Open(t.TempDir(), Options{Protector: &fakeKeyring{}})
	old := testPasskey("example.com", 1)
	old.CredentialID = []byte{9, 9, 9}
	if _, err := dst.SavePasskey(old); err != nil {
		t.Fatal(err)
	}
	keep := testPasskey("third.net", 3)
	if _, err := dst.SavePasskey(keep); err != nil {
		t.Fatal(err)
	}
	// the backup's example.com passkey is newer than the saved one
	for i := range d.Passkeys {
		d.Passkeys[i].Created = time.Now().Add(time.Hour)
	}
	bad := testPasskey("", 4) // invalid: no site
	d.Passkeys = append(d.Passkeys, bad)
	r, err := dst.Import(d, false)
	if err != nil {
		t.Fatal(err)
	}
	if r.PasskeysAdded != 1 || r.PasskeysUpdated != 1 || r.Skipped != 1 {
		t.Fatalf("merge: %+v", r)
	}
	got := map[string]string{}
	for _, k := range dst.Passkeys() {
		got[k.RPID] = string(k.CredentialID)
	}
	if len(got) != 3 || got["example.com"] != string([]byte{1, 2, 3, 1}) || got["third.net"] == "" {
		t.Fatalf("after merge: %q", got)
	}
	// importing again changes nothing
	if r, _ := dst.Import(d, false); r.PasskeysAdded != 0 || r.PasskeysUpdated != 0 || r.Unchanged < 2 {
		t.Fatalf("second merge: %+v", r)
	}
	// replace: exactly the backup's valid passkeys
	if r, err := dst.Import(d, true); err != nil || r.PasskeysAdded != 2 {
		t.Fatalf("replace: %+v %v", r, err)
	}
	if n := len(dst.Passkeys()); n != 2 {
		t.Fatalf("after replace: %d passkeys", n)
	}
}
