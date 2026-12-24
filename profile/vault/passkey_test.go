package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testPasskey(rp string, user byte) Passkey {
	return Passkey{
		CredentialID: []byte{1, 2, 3, user},
		RPID:         rp,
		UserHandle:   []byte{user},
		UserName:     "user" + string('0'+rune(user)),
		DisplayName:  "User",
		Alg:          -7,
		PrivateKey:   bytes.Repeat([]byte{7}, 138),
	}
}

func TestPasskeyRoundTrip(t *testing.T) {
	dir := t.TempDir()
	kr := &fakeKeyring{}
	v := Open(dir, Options{Protector: kr})
	a, err := v.SavePasskey(testPasskey("example.com", 1))
	if err != nil {
		t.Fatal(err)
	}
	if len(a.ID) != 32 || a.PrivateKey != nil || a.Created.IsZero() {
		t.Fatalf("saved %+v", a)
	}
	if _, err := v.SavePasskey(testPasskey("example.com", 2)); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SavePasskey(testPasskey("other.org", 1)); err != nil {
		t.Fatal(err)
	}
	// the private key is encrypted: not in the file
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	if bytes.Contains(raw, []byte("example.com")) || bytes.Contains(raw, []byte("BwcHBwcH")) {
		t.Fatal("passkey data in the clear")
	}
	v2 := Open(dir, Options{Protector: kr})
	all := v2.Passkeys()
	if len(all) != 3 || all[0].RPID != "example.com" || all[0].PrivateKey != nil {
		t.Fatalf("reopened: %+v", all)
	}
	full, ok := v2.PasskeyKey(a.ID)
	if !ok || len(full.PrivateKey) != 138 {
		t.Fatal("PasskeyKey")
	}
	if got := v2.PasskeysFor("", "example.com"); len(got) != 2 {
		t.Fatalf("PasskeysFor: %d", len(got))
	}
	if !v2.HasPasskey("", "example.com", []byte{1, 2, 3, 1}) || v2.HasPasskey("", "other.org", []byte{1, 2, 3, 2}) {
		t.Fatal("HasPasskey")
	}
	// same site + user handle replaces
	r := testPasskey("example.com", 1)
	r.CredentialID = []byte{9, 9}
	if _, err := v2.SavePasskey(r); err != nil {
		t.Fatal(err)
	}
	if v2.PasskeyCount() != 3 || v2.HasPasskey("", "example.com", []byte{1, 2, 3, 1}) {
		t.Fatal("not replaced")
	}
	// a credential ID collision with another account is refused
	c := testPasskey("example.com", 5)
	c.CredentialID = []byte{9, 9}
	if _, err := v2.SavePasskey(c); !errors.Is(err, ErrInvalid) {
		t.Fatalf("collision: %v", err)
	}
	id := v2.PasskeysFor("", "example.com")[0].ID
	if err := v2.RenamePasskey(id, "  Work\u202e laptop\n "); err != nil {
		t.Fatal(err)
	}
	if k, _ := v2.Passkey(id); k.Name() != "Work laptop" {
		t.Fatalf("label %q", k.Name())
	}
	v2.MarkPasskeyUsed(id)
	if k, _ := v2.Passkey(id); k.TimesUsed != 1 || k.LastUsed.IsZero() {
		t.Fatal("MarkPasskeyUsed")
	}
	if err := v2.DeletePasskey(id); err != nil || v2.PasskeyCount() != 2 {
		t.Fatalf("delete: %v", err)
	}
	if err := v2.DeletePasskey(id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
}

func TestPasskeySignals(t *testing.T) {
	v := OpenMemory(Options{})
	a, _ := v.SavePasskey(testPasskey("example.com", 1))
	b := testPasskey("example.com", 2)
	b.UserHandle = []byte{1, 0}
	v.SavePasskey(b)
	v.HideUnknownPasskey("", "example.com", a.CredentialID)
	if got := v.PasskeysFor("", "example.com"); len(got) != 1 || got[0].UserName != "user2" {
		t.Fatalf("hidden: %+v", got)
	}
	if !v.HasPasskey("", "example.com", a.CredentialID) {
		t.Fatal("hidden passkey deleted")
	}
	// accepted again: shown; another user's passkey is untouched
	v.SyncAcceptedPasskeys("", "example.com", []byte{1}, [][]byte{a.CredentialID})
	if len(v.PasskeysFor("", "example.com")) != 2 {
		t.Fatal("not shown again")
	}
	v.SyncAcceptedPasskeys("", "example.com", []byte{1}, nil)
	if len(v.PasskeysFor("", "example.com")) != 1 {
		t.Fatal("not hidden by the accepted list")
	}
	v.UpdatePasskeyUser("", "example.com", []byte{1, 0}, "new\x00name", "New")
	if got := v.PasskeysFor("", "example.com"); got[0].UserName != "newname" || got[0].DisplayName != "New" {
		t.Fatalf("user details: %+v", got[0])
	}
	if err := v.SetPasskeyHidden(a.ID, false); err != nil || len(v.PasskeysFor("", "example.com")) != 2 {
		t.Fatal("SetPasskeyHidden")
	}
}

func TestPasskeyValidation(t *testing.T) {
	v := OpenMemory(Options{})
	bad := []func(*Passkey){
		func(k *Passkey) { k.CredentialID = nil },
		func(k *Passkey) { k.CredentialID = make([]byte, 1024) },
		func(k *Passkey) { k.UserHandle = nil },
		func(k *Passkey) { k.UserHandle = make([]byte, 65) },
		func(k *Passkey) { k.RPID = "Example.com" },
		func(k *Passkey) { k.RPID = "" },
		func(k *Passkey) { k.RPID = strings.Repeat("a", 254) },
		func(k *Passkey) { k.Alg = -257 },
		func(k *Passkey) { k.PrivateKey = nil },
		func(k *Passkey) { k.PrivateKey = make([]byte, 513) },
	}
	for i, f := range bad {
		k := testPasskey("example.com", 1)
		f(&k)
		if _, err := v.SavePasskey(k); !errors.Is(err, ErrInvalid) {
			t.Errorf("case %d: %v", i, err)
		}
	}
	k := testPasskey("example.com", 1)
	k.UserName = strings.Repeat("é", 40)
	s, err := v.SavePasskey(k)
	if err != nil || len(s.UserName) != 64 {
		t.Fatalf("truncation: %v %d", err, len(s.UserName))
	}
	// private profiles never save
	if _, err := OpenMemory(Options{NoSave: true}).SavePasskey(testPasskey("example.com", 1)); err == nil {
		t.Fatal("private profile saved a passkey")
	}
}

func TestPasskeySanitize(t *testing.T) {
	p := payload{Passkeys: []Passkey{
		testPasskey("example.com", 1),
		testPasskey("example.com", 1), // duplicate credential ID: dropped
		{RPID: "bad"},                 // invalid: dropped
	}}
	p.Passkeys[0].ID = "short"
	p.sanitize()
	if len(p.Passkeys) != 1 || len(p.Passkeys[0].ID) != 32 {
		t.Fatalf("%+v", p.Passkeys)
	}
	// counted before decoding
	big := `{"version":1,"logins":[],"never":[],"addresses":[],"passkeys":[` + strings.Repeat("{},", MaxPasskeys) + `{}]}`
	if err := checkPayloadCounts([]byte(big)); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("count: %v", err)
	}
}

// TestNeonPasskeyContainersAndClone: passkeys of one container are
// invisible to another (offer, exclude, replace, signals); exports and
// snapshots never alias private keys.
func TestNeonPasskeyContainersAndClone(t *testing.T) {
	v := OpenMemory(Options{})
	mk := func(ctr string, cred byte) Passkey {
		k, err := v.SavePasskey(Passkey{CredentialID: []byte{cred, 1}, RPID: "example.com", UserHandle: []byte("u"), UserName: "a", Alg: -7, PrivateKey: []byte{0x30, cred}, Container: ctr})
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	w := mk("work", 1)
	mk("", 2) // same RP and user handle in ordinary tabs: no replacement
	if v.PasskeyCount() != 2 {
		t.Fatal("a passkey of another container was replaced")
	}
	if got := v.PasskeysFor("", "example.com"); len(got) != 1 || got[0].Container != "" {
		t.Fatalf("ordinary tabs see %+v", got)
	}
	if v.HasPasskey("", "example.com", w.CredentialID) || !v.HasPasskey("work", "example.com", w.CredentialID) {
		t.Fatal("excludeCredentials crosses containers")
	}
	v.HideUnknownPasskey("", "example.com", w.CredentialID)
	v.SyncAcceptedPasskeys("", "example.com", []byte("u"), nil)
	v.UpdatePasskeyUser("", "example.com", []byte("u"), "evil", "")
	if got := v.PasskeysFor("work", "example.com"); len(got) != 1 || got[0].UserName != "a" {
		t.Fatalf("signals from another container changed %+v", got)
	}
	if _, err := v.SavePasskey(Passkey{CredentialID: []byte{3}, RPID: "example.com", UserHandle: []byte("x"), UserName: "a", Alg: -7, PrivateKey: []byte{1}, Container: "Bad/Name"}); err == nil {
		t.Fatal("invalid container accepted")
	}
	// deep copies
	v.mu.Lock()
	snap := v.d.clone()
	v.mu.Unlock()
	snap.Passkeys[0].PrivateKey[0] ^= 0xff
	if k, _ := v.PasskeyKey(snap.Passkeys[0].ID); k.PrivateKey[0] != 0x30 {
		t.Fatal("a clone aliases a private key")
	}
}
