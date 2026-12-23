package vault

// Regression tests for the security review of the password store: key
// rotation on mode changes, mode downgrades, bounded payload decoding,
// keyring calls outside the vault lock, wrong keys from the keyring and
// special files.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// secKeyring is a goroutine-safe keyring like Secret Service: the key is
// stored under the vault id and anyone may look it up; it can be slow,
// hang, or return a wrong key.
type secKeyring struct {
	mu      sync.Mutex
	items   map[string][]byte
	deleted []string
	delay   time.Duration
	hang    chan struct{} // Protect/Unprotect block until closed
	wrong   bool
}

func (k *secKeyring) Name() string { return "fake" }

func (k *secKeyring) wait() {
	k.mu.Lock()
	d, h := k.delay, k.hang
	k.mu.Unlock()
	if d > 0 {
		time.Sleep(d)
	}
	if h != nil {
		<-h
	}
}

func (k *secKeyring) Protect(id string, key []byte) ([]byte, error) {
	k.wait()
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.items == nil {
		k.items = map[string][]byte{}
	}
	k.items[id] = append([]byte(nil), key...)
	return []byte("ref:" + id), nil
}

func (k *secKeyring) Unprotect(id string, blob []byte) ([]byte, error) {
	k.wait()
	k.mu.Lock()
	defer k.mu.Unlock()
	key, ok := k.items[id]
	if !ok {
		return nil, errors.New("no such item")
	}
	if k.wrong {
		return bytes.Repeat([]byte{7}, 32), nil
	}
	return append([]byte(nil), key...), nil
}

func (k *secKeyring) Delete(id string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.items, id)
	k.deleted = append(k.deleted, id)
	return nil
}

func (k *secKeyring) lookup(id string) ([]byte, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	key, ok := k.items[id]
	return key, ok
}

func readVault(t *testing.T, dir string) (header, []byte, []byte) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	h, hb, body, err := parseFile(data)
	if err != nil {
		t.Fatal(err)
	}
	return h, hb, body
}

func publicKeyOpens(t *testing.T, dir string) bool {
	_, hb, body := readVault(t, dir)
	_, err := decryptPayload(append([]byte(nil), plainKey[:]...), hb, body)
	return err == nil
}

// sealPlainFile builds a plaintext-mode file from public information only.
func sealPlainFile(id string, plain []byte) []byte {
	hj, _ := json.Marshal(header{Version: formatVersion, ID: id, Mode: ModePlain})
	var buf bytes.Buffer
	buf.Write(magic)
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(hj)))
	buf.Write(n[:])
	buf.Write(hj)
	aad := append([]byte(nil), buf.Bytes()...)
	g, _ := newGCM(plainKey[:])
	nonce := make([]byte, g.NonceSize())
	buf.Write(nonce)
	buf.Write(g.Seal(nil, nonce, plain, aad))
	return buf.Bytes()
}

// A primary password set on a plaintext vault must not keep the public
// key (and removing it later must not hand the public key to the keyring).
func TestPlaintextThenPrimaryRotatesKey(t *testing.T) {
	dir := t.TempDir()
	v := Open(dir, Options{Iterations: testIter})
	if err := v.UsePlaintext(); err != nil {
		t.Fatal(err)
	}
	if err := v.SaveLogin("https://bank.example", "alice", "saved-while-plaintext", false); err != nil {
		t.Fatal(err)
	}
	if !publicKeyOpens(t, dir) {
		t.Fatal("plaintext vault should use the public key")
	}
	if err := v.SetPrimaryPassword("", "a very strong primary password"); err != nil {
		t.Fatal(err)
	}
	if err := v.SaveLogin("https://mail.example", "alice", "saved-after", false); err != nil {
		t.Fatal(err)
	}
	if publicKeyOpens(t, dir) {
		t.Fatal("primary-password vault still opens with the public plaintext key")
	}
	v.Close()

	kr := &secKeyring{}
	v = Open(dir, Options{Iterations: testIter, Protector: kr})
	if err := v.Unlock("a very strong primary password"); err != nil || v.Count() != 2 {
		t.Fatalf("unlock: %v count %d", err, v.Count())
	}
	if err := v.SetPrimaryPassword("a very strong primary password", ""); err != nil {
		t.Fatal(err)
	}
	for id, k := range kr.items {
		if bytes.Equal(k, plainKey[:]) {
			t.Fatalf("keyring item %s holds the public plaintext key", id)
		}
	}
	if publicKeyOpens(t, dir) {
		t.Fatal("keyring vault opens with the public plaintext key")
	}
	v.Close()
	if v = Open(dir, Options{Protector: kr}); v.Count() != 2 || v.Mode() != ModeKeyring {
		t.Fatalf("reopen: count %d mode %q", v.Count(), v.Mode())
	}
}

// Switching a keyring vault to a primary password rotates the key and
// deletes the keyring item; changing the password rotates the key again.
func TestPrimaryPasswordDropsKeyringKey(t *testing.T) {
	dir := t.TempDir()
	kr := &secKeyring{}
	v := Open(dir, Options{Protector: kr, Iterations: testIter})
	if err := v.SaveLogin("https://bank.example", "alice", "s3cret-1", false); err != nil {
		t.Fatal(err)
	}
	h0, _, _ := readVault(t, dir)
	oldKey, ok := kr.lookup(h0.ID)
	if !ok {
		t.Fatal("no keyring item")
	}
	oldKey = append([]byte(nil), oldKey...)
	if err := v.SetPrimaryPassword("", "correct horse battery"); err != nil {
		t.Fatal(err)
	}
	if err := v.SaveLogin("https://mail.example", "alice", "under-primary", false); err != nil {
		t.Fatal(err)
	}
	if _, ok := kr.lookup(h0.ID); ok || len(kr.items) != 0 {
		t.Fatalf("keyring item left after switching to a primary password: %d item(s)", len(kr.items))
	}
	_, hb, body := readVault(t, dir)
	if _, err := decryptPayload(oldKey, hb, body); err == nil {
		t.Fatal("the old keyring key still decrypts the primary-password vault")
	}

	// password change: the old password with an old header must not open
	// the new file
	h1, _, _ := readVault(t, dir)
	if err := v.SetPrimaryPassword("correct horse battery", "brand-new-password"); err != nil {
		t.Fatal(err)
	}
	k1, err := unwrapKey("correct horse battery", h1.Salt, h1.Iter, h1.Wrapped)
	if err != nil {
		t.Fatal(err)
	}
	_, hb, body = readVault(t, dir)
	if _, err := decryptPayload(k1, hb, body); err == nil {
		t.Fatal("old password + old header decrypt the file after a password change")
	}
	if v.Count() != 2 {
		t.Fatalf("logins lost: %d", v.Count())
	}

	// Reset of an open keyring vault deletes its item
	if err := v.SetPrimaryPassword("brand-new-password", ""); err != nil {
		t.Fatal(err)
	}
	h2, _, _ := readVault(t, dir)
	if _, ok := kr.lookup(h2.ID); !ok {
		t.Fatal("no keyring item after removing the primary password")
	}
	if err := v.Reset(); err != nil {
		t.Fatal(err)
	}
	if _, ok := kr.lookup(h2.ID); ok {
		t.Fatal("Reset left the keyring item")
	}
}

// A plaintext-mode file is not opened silently while a keyring is
// available (it can be forged by anyone who can write the profile).
func TestPlaintextSwapNotAccepted(t *testing.T) {
	dir := t.TempDir()
	kr := &secKeyring{}
	v := Open(dir, Options{Protector: kr})
	if err := v.SaveLogin("https://bank.example", "alice", "old-secret", false); err != nil {
		t.Fatal(err)
	}
	v.Close()
	forged, _ := json.Marshal(payload{Version: 1, Logins: []Login{{ID: strings.Repeat("cd", 16),
		Origin: "https://bank.example", Username: "attacker@evil.example", Password: "attacker-pw"}}})
	id := strings.Repeat("ab", 16)
	if err := os.WriteFile(filepath.Join(dir, FileName), sealPlainFile(id, forged), 0o600); err != nil {
		t.Fatal(err)
	}
	v = Open(dir, Options{Protector: kr})
	st, err := v.State()
	if st != StateLocked || !errors.Is(err, ErrPlainUnverified) {
		t.Fatalf("swapped plaintext file: state=%v err=%v", st, err)
	}
	if m := v.Matches("https://bank.example"); len(m) != 0 {
		t.Fatalf("planted login offered: %+v", m)
	}
	if err := v.SaveLogin("https://mail.example", "alice", "NEW-SECRET", false); err == nil {
		t.Fatal("saved into an unverified plaintext vault")
	}
	// the user confirms the file: it moves to a fresh keyring key
	if err := v.ProtectPlaintext(); err != nil {
		t.Fatal(err)
	}
	if st, _ := v.State(); st != StateOpen || v.Mode() != ModeKeyring || v.Count() != 1 {
		t.Fatalf("after ProtectPlaintext: %v %q %d", st, v.Mode(), v.Count())
	}
	if err := v.SaveLogin("https://mail.example", "alice", "NEW-SECRET", false); err != nil {
		t.Fatal(err)
	}
	if publicKeyOpens(t, dir) {
		t.Fatal("vault still readable with the public key after ProtectPlaintext")
	}
	if h, _, _ := readVault(t, dir); h.ID == id {
		t.Fatal("the forged file's vault id was kept")
	}

	// without a keyring a plaintext file (the user's consent) opens
	d2 := t.TempDir()
	os.WriteFile(filepath.Join(d2, FileName), sealPlainFile(id, forged), 0o600)
	if st, _ := Open(d2, Options{}).State(); st != StateOpen {
		t.Fatalf("plaintext vault without keyring: %v", st)
	}
}

// The payload decoder's allocations are bounded by the entry limits, not
// by the file size: a forged {"logins":[{},{},...]} of 32 MiB must not
// build millions of entries.
func TestHostilePayloadBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a 32 MiB file")
	}
	room := MaxFileBytes - 200
	var b bytes.Buffer
	b.WriteString(`{"logins":[`)
	for b.Len() < room-100 {
		b.WriteString(`{},`)
	}
	b.WriteString(`{}]}`)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), sealPlainFile(strings.Repeat("ab", 16), b.Bytes()), 0o600); err != nil {
		t.Fatal(err)
	}
	b = bytes.Buffer{}
	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	t0 := time.Now()
	v := Open(dir, Options{})
	d := time.Since(t0)
	runtime.ReadMemStats(&m1)
	st, err := v.State()
	alloc := (m1.TotalAlloc - m0.TotalAlloc) >> 20
	t.Logf("Open %v, allocated %d MiB, state=%v err=%v", d, alloc, st, err)
	if st != StateBroken || !errors.Is(err, ErrCorrupt) {
		t.Fatalf("state %v err %v", st, err)
	}
	if alloc > 100 {
		t.Fatalf("opening a 32 MiB forged vault allocated %d MiB", alloc)
	}
}

func TestCountArray(t *testing.T) {
	for in, want := range map[string]int{
		`[]`: 0, ` [ ] `: 0, `null`: 0, `{}`: 0, `[1]`: 1, `[{},{}]`: 2,
		`["a,b","c\"],["]`: 2, `[[1,2],[3]]`: 2, `[{"a":[1,2,3]},"x",3]`: 3,
		` [ {} , {} , {} ] `: 3, `["\\",1]`: 2,
	} {
		if got := countArray([]byte(in)); got != want {
			t.Errorf("countArray(%s) = %d, want %d", in, got, want)
		}
	}
	// limits are enforced on the raw element count
	many := `{"never":[` + strings.Repeat(`"",`, MaxNever) + `""]}`
	if err := checkPayloadCounts([]byte(many)); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("too many never entries accepted: %v", err)
	}
	dup := `{"logins":[],"Logins":[` + strings.Repeat(`{},`, MaxLogins) + `{}]}`
	if err := checkPayloadCounts([]byte(dup)); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("repeated key bypassed the limit: %v", err)
	}
	if err := checkPayloadCounts([]byte(`{"logins":[{},{}],"never":["x"]}`)); err != nil {
		t.Fatal(err)
	}
}

// Keyring calls run without the vault lock: a slow keyring does not
// block other users of the vault, and a hanging one times out.
func TestSlowKeyringDoesNotBlockReaders(t *testing.T) {
	kr := &secKeyring{delay: 600 * time.Millisecond}
	v := Open(t.TempDir(), Options{Protector: kr, Iterations: testIter})
	done := make(chan error, 1)
	go func() { done <- v.SaveLogin("https://a.example", "u", "p", false) }()
	time.Sleep(100 * time.Millisecond)
	t0 := time.Now()
	v.Matches("https://other.example")
	v.State()
	v.Count()
	if d := time.Since(t0); d > 200*time.Millisecond {
		t.Fatalf("readers waited %v for the keyring", d)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// removing a primary password (Protect) with a slow keyring
	if err := v.SetPrimaryPassword("", "correct horse battery"); err != nil {
		t.Fatal(err)
	}
	go func() { done <- v.SetPrimaryPassword("correct horse battery", "") }()
	time.Sleep(100 * time.Millisecond)
	t0 = time.Now()
	v.Matches("https://a.example")
	if d := time.Since(t0); d > 200*time.Millisecond {
		t.Fatalf("Matches waited %v during SetPrimaryPassword", d)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// a keyring that never answers: bounded by protectorTimeout
	old := protectorTimeout
	protectorTimeout = 300 * time.Millisecond
	defer func() { protectorTimeout = old }()
	hang := make(chan struct{})
	defer close(hang)
	kr2 := &secKeyring{hang: hang}
	v2 := Open(t.TempDir(), Options{Protector: kr2})
	t0 = time.Now()
	err := v2.SaveLogin("https://a.example", "u", "p", false)
	if !errors.Is(err, ErrKeyringTimeout) || time.Since(t0) > 2*time.Second {
		t.Fatalf("hanging keyring: err=%v after %v", err, time.Since(t0))
	}
	if st, _ := v2.State(); st != StateOpen {
		t.Fatalf("state after timeout: %v", st)
	}
}

// A wrong key from the keyring leaves the vault locked (not "damaged"),
// the file untouched, and Retry opens it once the keyring is right.
func TestWrongKeyringKeyIsLockedNotBroken(t *testing.T) {
	dir := t.TempDir()
	kr := &secKeyring{}
	v := Open(dir, Options{Protector: kr})
	if err := v.SaveLogin("https://a.example", "u", "p", false); err != nil {
		t.Fatal(err)
	}
	v.Close()
	before, _ := os.ReadFile(filepath.Join(dir, FileName))
	kr.wrong = true
	v = Open(dir, Options{Protector: kr})
	st, err := v.State()
	if st != StateLocked || !errors.Is(err, ErrKeyMismatch) {
		t.Fatalf("wrong key: state=%v err=%v", st, err)
	}
	if err := v.SaveLogin("https://a.example", "u", "p2", false); err == nil {
		t.Fatal("saved into a vault opened with the wrong key")
	}
	if err := v.Retry(); !errors.Is(err, ErrKeyMismatch) {
		t.Fatalf("retry with the wrong key: %v", err)
	}
	kr.mu.Lock()
	kr.wrong = false
	kr.mu.Unlock()
	if err := v.Retry(); err != nil {
		t.Fatal(err)
	}
	if st, _ := v.State(); st != StateOpen || v.Count() != 1 {
		t.Fatalf("after retry: %v %d", st, v.Count())
	}
	after, _ := os.ReadFile(filepath.Join(dir, FileName))
	if !bytes.Equal(before, after) {
		t.Fatal("file changed")
	}
	// a real modification is still reported as damage
	bad := append([]byte(nil), after...)
	bad[len(bad)-1] ^= 1
	os.WriteFile(filepath.Join(dir, FileName), bad, 0o600)
	if st, _ := Open(dir, Options{Protector: kr}).State(); st != StateBroken {
		t.Fatalf("modified payload: %v", st)
	}
}
