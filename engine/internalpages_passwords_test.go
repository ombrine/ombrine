package engine

import (
	"bytes"
	"strings"
	"sync"
	"testing"

	"browser/profile/vault"
)

// pwPageKeyring is a keyring stand-in for about:passwords tests; it can
// return a wrong key.
type pwPageKeyring struct {
	mu    sync.Mutex
	items map[string][]byte
	wrong bool
}

func (k *pwPageKeyring) Name() string { return "test" }
func (k *pwPageKeyring) Protect(id string, key []byte) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.items == nil {
		k.items = map[string][]byte{}
	}
	k.items[id] = append([]byte(nil), key...)
	return []byte(id), nil
}
func (k *pwPageKeyring) Unprotect(id string, blob []byte) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.wrong {
		return bytes.Repeat([]byte{9}, 32), nil
	}
	return append([]byte(nil), k.items[id]...), nil
}

// A wrong key from the keyring is not shown as a damaged file with Reset
// as the only way out: the page says the keyring returned another key
// and offers "Try again", which opens the vault once the keyring is right.
func TestPasswordsPageKeyMismatchRetry(t *testing.T) {
	dir := t.TempDir()
	kr := &pwPageKeyring{}
	v0 := vault.Open(dir, vault.Options{Protector: kr})
	if err := v0.SaveLogin("https://example.com", "kim", "retry-secret", false); err != nil {
		t.Fatal(err)
	}
	v0.Close()
	kr.wrong = true
	v := vault.Open(dir, vault.Options{Protector: kr})
	tp := newTestPage(t, false, func(c *Config) { c.Vault = v })
	tp.load("about:passwords")
	txt := docText(tp)
	if !strings.Contains(txt, "returned a different key") || !strings.Contains(txt, "not damaged") || strings.Contains(txt, "damaged or was modified") {
		t.Fatalf("key mismatch page: %q", txt)
	}
	kr.mu.Lock()
	kr.wrong = false
	kr.mu.Unlock()
	postFromPage(tp, "about:passwords", map[string]string{"do": "retry", "token": formToken(tp)})
	if st, err := v.State(); st != vault.StateOpen || v.Count() != 1 {
		t.Fatalf("after retry: %v %v: %q", st, err, docText(tp))
	}
	if !strings.Contains(docText(tp), "kim") {
		t.Fatalf("list after retry: %q", docText(tp))
	}
}

// A plaintext-mode file found while a keyring exists is not used until
// the user confirms it; confirming moves it to the keyring.
func TestPasswordsPagePlaintextUnverified(t *testing.T) {
	dir := t.TempDir()
	v0 := vault.Open(dir, vault.Options{}) // no keyring: the user consents
	if err := v0.UsePlaintext(); err != nil {
		t.Fatal(err)
	}
	if err := v0.SaveLogin("https://example.com", "lee", "plain-secret", false); err != nil {
		t.Fatal(err)
	}
	v0.Close()
	kr := &pwPageKeyring{}
	v := vault.Open(dir, vault.Options{Protector: kr}) // a keyring appeared
	if st, _ := v.State(); st != vault.StateLocked {
		t.Fatalf("state %v", st)
	}
	tp := newTestPage(t, false, func(c *Config) { c.Vault = v })
	tp.load("about:passwords")
	if txt := docText(tp); !strings.Contains(txt, "not encrypted") || !strings.Contains(txt, "These are my saved passwords") {
		t.Fatalf("unverified plaintext page: %q", txt)
	}
	postFromPage(tp, "about:passwords", map[string]string{"do": "protect-plain", "token": formToken(tp)})
	if st, _ := v.State(); st != vault.StateLocked {
		t.Fatal("accepted without the confirmation tick")
	}
	postFromPage(tp, "about:passwords", map[string]string{"do": "protect-plain", "confirm": "on", "token": formToken(tp)})
	if st, err := v.State(); st != vault.StateOpen || v.Mode() != vault.ModeKeyring || v.Count() != 1 {
		t.Fatalf("after confirming: %v %v %q: %q", st, err, v.Mode(), docText(tp))
	}
}
