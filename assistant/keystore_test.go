package assistant

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeKeyring keeps wrapped keys in memory (Secret Service style: the
// blob is empty, the secret is in the keyring).
type fakeKeyring struct {
	items map[string][]byte
	fail  bool
}

func (f *fakeKeyring) Name() string { return "fake" }
func (f *fakeKeyring) Protect(id string, key []byte) ([]byte, error) {
	if f.fail {
		return nil, errors.New("locked")
	}
	f.items[id] = append([]byte(nil), key...)
	return nil, nil
}
func (f *fakeKeyring) Unprotect(id string, blob []byte) ([]byte, error) {
	k, ok := f.items[id]
	if !ok {
		return nil, errors.New("not found")
	}
	return k, nil
}

func TestKeyStoreKeyring(t *testing.T) {
	dir := t.TempDir()
	kr := &fakeKeyring{items: map[string][]byte{}}
	ks := OpenKeyStore(dir, kr)
	if ks.Mode() != KeyModeKeyring || ks.Err() != nil {
		t.Fatalf("mode %s err %v", ks.Mode(), ks.Err())
	}
	secret := "sk-test-0123456789abcdef"
	if err := ks.Set("anthropic", secret); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, keyFileName))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(secret)) || bytes.Contains(data, []byte("anthropic")) {
		t.Fatal("key file is not encrypted")
	}
	if fi, _ := os.Stat(filepath.Join(dir, keyFileName)); fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("key file mode %v", fi.Mode())
	}
	ks2 := OpenKeyStore(dir, kr)
	if v, ok := ks2.Get("anthropic"); !ok || v != secret {
		t.Fatalf("reload: %q %v (err %v)", v, ok, ks2.Err())
	}
	if err := ks2.Delete("anthropic"); err != nil {
		t.Fatal(err)
	}
	if OpenKeyStore(dir, kr).Has("anthropic") {
		t.Fatal("deleted key came back")
	}
	// keyring item gone: broken, not overwritten
	ks.Set("x", "y")
	kr2 := &fakeKeyring{items: map[string][]byte{}}
	ks3 := OpenKeyStore(dir, kr2)
	if !errors.Is(ks3.Err(), ErrKeyStoreBroken) {
		t.Fatalf("want broken, got %v", ks3.Err())
	}
	before, _ := os.ReadFile(filepath.Join(dir, keyFileName))
	if err := ks3.Set("a", "b"); err == nil {
		t.Fatal("Set on a broken store succeeded")
	}
	after, _ := os.ReadFile(filepath.Join(dir, keyFileName))
	if !bytes.Equal(before, after) {
		t.Fatal("broken store was overwritten")
	}
	if err := ks3.Reset(); err != nil || ks3.Err() != nil {
		t.Fatalf("reset: %v %v", err, ks3.Err())
	}
	if err := ks3.Set("a", "b"); err != nil {
		t.Fatal(err)
	}
}

func TestKeyStoreNoKeyring(t *testing.T) {
	dir := t.TempDir()
	ks := OpenKeyStore(dir, nil)
	if ks.Mode() != KeyModeSession {
		t.Fatalf("mode %s", ks.Mode())
	}
	ks.Set("openai", "sk-abc")
	if _, err := os.Stat(filepath.Join(dir, keyFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("session mode wrote a file")
	}
	if err := ks.UsePlaintext(); err != nil {
		t.Fatal(err)
	}
	if v, _ := OpenKeyStore(dir, nil).Get("openai"); v != "sk-abc" {
		t.Fatalf("plain reload %q", v)
	}
}

func TestKeyStoreHostileFiles(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, keyFileName)
	for _, body := range []string{"", "BGAKEYS1\n", "BGAKEYS1\n{", "BGAKEYS1\n{\"v\":1,\"id\":\"zz\"}",
		"BGAKEYS1\n{\"v\":1,\"id\":\"0123456789abcdef0123456789abcdef\",\"mode\":\"plain\",\"nonce\":\"AAAA\",\"ct\":\"AAAA\"}",
		strings.Repeat("A", 2<<20)} {
		os.WriteFile(p, []byte(body), 0o600)
		ks := OpenKeyStore(dir, nil)
		if ks.Err() == nil {
			t.Errorf("hostile file %.20q accepted", body)
		}
	}
}

func TestKeyStoreMemory(t *testing.T) {
	ks := NewMemoryKeyStore()
	ks.Set("k", "v")
	if !ks.Has("k") || ks.Mode() != KeyModeSession {
		t.Fatal("memory store")
	}
	if err := ks.UsePlaintext(); err == nil {
		t.Fatal("memory store accepted plaintext")
	}
}

func TestBackendLabel(t *testing.T) {
	for in, want := range map[string]string{
		"secret-service": "your system keyring (Secret Service)",
		"keychain":       "the macOS Keychain",
		"dpapi":          "Windows (DPAPI)",
		"":               "the system keyring",
		"fake":           "the system keyring (fake)",
	} {
		if got := BackendLabel(in); got != want {
			t.Errorf("BackendLabel(%q) = %q, want %q", in, got, want)
		}
	}
}
