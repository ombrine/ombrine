package release

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPAEVector(t *testing.T) {
	// the DSSE specification's example
	got := string(PAE("http://example.com/HelloWorld", []byte("hello world")))
	if got != "DSSEv1 29 http://example.com/HelloWorld 11 hello world" {
		t.Fatalf("PAE = %q", got)
	}
}

func testKey(t testing.TB, seed byte) (ed25519.PrivateKey, PublicKey) {
	t.Helper()
	s := make([]byte, ed25519.SeedSize)
	for i := range s {
		s[i] = seed
	}
	priv := ed25519.NewKeyFromSeed(s)
	pub := priv.Public().(ed25519.PublicKey)
	return priv, PublicKey{ID: KeyID(pub), Key: pub}
}

func TestSignOpen(t *testing.T) {
	k1, p1 := testKey(t, 1)
	k2, p2 := testKey(t, 2)
	payload := []byte(`{"hello":"world"}`)
	env, err := Sign("t/x", payload, k1)
	if err != nil {
		t.Fatal(err)
	}
	got, id, err := Open(env, "t/x", []PublicKey{p2, p1}, 1<<20)
	if err != nil || string(got) != string(payload) || id != p1.ID {
		t.Fatalf("Open: %q %q %v", got, id, err)
	}
	if _, _, err := Open(env, "t/x", []PublicKey{p2}, 1<<20); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("untrusted key: %v", err)
	}
	if _, _, err := Open(env, "t/y", []PublicKey{p1}, 1<<20); !errors.Is(err, ErrWrongType) {
		t.Fatalf("wrong type: %v", err)
	}
	if _, _, err := Open(env, "t/x", []PublicKey{p1}, 10); !errors.Is(err, ErrBadEnvelope) {
		t.Fatalf("size limit: %v", err)
	}
	// tampered payload
	var e Envelope
	json.Unmarshal(env, &e)
	e.Payload = base64.StdEncoding.EncodeToString([]byte(`{"hello":"World"}`))
	bad, _ := json.Marshal(e)
	if _, _, err := Open(bad, "t/x", []PublicKey{p1}, 1<<20); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("tampered: %v", err)
	}
	// type is covered by the signature
	json.Unmarshal(env, &e)
	e.PayloadType = "t/y"
	bad, _ = json.Marshal(e)
	if _, _, err := Open(bad, "t/y", []PublicKey{p1}, 1<<20); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("type swap: %v", err)
	}
	// unknown fields and trailing data are refused
	if _, _, err := Open(append(env, []byte(" {}")...), "t/x", []PublicKey{p1}, 1<<20); err == nil {
		t.Fatal("trailing data accepted")
	}
	if _, _, err := Open([]byte(`{"payloadType":"t/x","payload":"","signatures":[],"x":1}`), "t/x", []PublicKey{p1}, 1<<20); err == nil {
		t.Fatal("unknown field accepted")
	}
	// rotation: signed by both keys, either verifies
	env2, _ := Sign("t/x", payload, k1, k2)
	for _, k := range []PublicKey{p1, p2} {
		if _, _, err := Open(env2, "t/x", []PublicKey{k}, 1<<20); err != nil {
			t.Fatalf("rotation key %s: %v", k.ID, err)
		}
	}
	// a signature with an empty key ID is tried against every key
	json.Unmarshal(env, &e)
	e.Signatures[0].KeyID = ""
	anon, _ := json.Marshal(e)
	if _, _, err := Open(anon, "t/x", []PublicKey{p1}, 1<<20); err != nil {
		t.Fatalf("no keyid: %v", err)
	}
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

var t0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func testManifest() *Manifest {
	return &Manifest{
		Schema: 1, Product: Product, Channel: "stable", Version: "1.2.0",
		Released: t0, Expires: t0.Add(30 * 24 * time.Hour), MinimumVersion: "1.1.0",
		NotesURL: "https://example.org/notes/1.2.0",
		Assets: []Asset{
			{OS: "linux", Arch: "amd64", URL: "https://dl.ombrine.org/1.2.0/ombrine-1.2.0-linux-amd64.tar.gz", SHA256: sha([]byte("x")), Size: 1},
			{OS: "linux", Arch: "amd64", Variant: "novaapi", URL: "https://example.org/static.tar.gz", SHA256: sha([]byte("y")), Size: 1},
		},
	}
}

func TestManifestValidate(t *testing.T) {
	m := testManifest()
	b, _ := json.Marshal(m)
	if _, err := ParseManifest(b); err != nil {
		t.Fatal(err)
	}
	muts := map[string]func(m *Manifest){
		"schema":    func(m *Manifest) { m.Schema = 2 },
		"product":   func(m *Manifest) { m.Product = "other" },
		"channel":   func(m *Manifest) { m.Channel = "Stable!" },
		"version":   func(m *Manifest) { m.Version = "1.2" },
		"minimum":   func(m *Manifest) { m.MinimumVersion = "2.0.0" },
		"expires":   func(m *Manifest) { m.Expires = m.Released },
		"lifetime":  func(m *Manifest) { m.Expires = m.Released.Add(365 * 24 * time.Hour) },
		"notes":     func(m *Manifest) { m.NotesURL = "javascript:alert(1)" },
		"assetURL":  func(m *Manifest) { m.Assets[0].URL = "http://example.org/x" },
		"assetSHA":  func(m *Manifest) { m.Assets[0].SHA256 = strings.ToUpper(m.Assets[0].SHA256) },
		"assetSize": func(m *Manifest) { m.Assets[0].Size = 0 },
		"assetHuge": func(m *Manifest) { m.Assets[0].Size = MaxAssetSize + 1 },
		"assetOS":   func(m *Manifest) { m.Assets[0].OS = "Linux" },
		"dup":       func(m *Manifest) { m.Assets[1].Variant = "" },
		"name":      func(m *Manifest) { m.Assets[0].Name = "../evil" },
		"hsts": func(m *Manifest) {
			m.HSTSPreload = &DataFile{URL: "https://example.org/h", SHA256: "00", Size: 1, Released: t0}
		},
	}
	for name, mut := range muts {
		m := testManifest()
		mut(m)
		b, _ := json.Marshal(m)
		if _, err := ParseManifest(b); err == nil {
			t.Errorf("%s: invalid manifest accepted", name)
		}
	}
}

func TestSafeFileName(t *testing.T) {
	for in, want := range map[string]string{
		"ombrine-1.2.0-linux-amd64.tar.gz": "ombrine-1.2.0-linux-amd64.tar.gz",
		"../../etc/passwd":                 "_.._etc_passwd",
		".hidden":                          "hidden",
		"a b\x00c":                         "a_b_c",
		"CON.txt":                          "_CON.txt",
		"...":                              "",
		"x.exe.":                           "x.exe",
	} {
		if got := SafeFileName(in); got != want {
			t.Errorf("SafeFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHSTSListFromBuiltinText(t *testing.T) {
	txt, err := os.ReadFile("../../netload/hsts_preload.txt")
	if err != nil {
		t.Skip(err)
	}
	l, err := HSTSListFromText(string(txt), t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Entries) < 100 {
		t.Fatalf("only %d entries", len(l.Entries))
	}
	b, _ := json.Marshal(l)
	l2, err := ParseHSTSList(b)
	if err != nil || len(l2.Entries) != len(l.Entries) {
		t.Fatalf("round trip: %v", err)
	}
	dev := false
	for _, e := range l2.Entries {
		dev = dev || e.Host == "dev" && e.IncludeSubdomains
	}
	if !dev {
		t.Fatal("dev include_subdomains missing")
	}
	for _, h := range []string{"", "A.com", "1.2.3.4", "-a.com", "a..com", "a_b.com", strings.Repeat("a", 64) + ".com", "xn--bcher-kva.example"} {
		if ValidHSTSHost(h) != (h == "xn--bcher-kva.example") {
			t.Errorf("ValidHSTSHost(%q)", h)
		}
	}
}

// A malformed trusted key never panics Open.
func TestRegressOpenBadKeyLength(t *testing.T) {
	priv, _ := testKey(t, 1)
	env, _ := Sign("t/x", []byte("{}"), priv)
	var e Envelope
	json.Unmarshal(env, &e)
	e.Signatures[0].KeyID = ""
	anon, _ := json.Marshal(e)
	for _, k := range []PublicKey{{}, {ID: "x", Key: []byte{1, 2, 3}}} {
		if _, _, err := Open(anon, "t/x", []PublicKey{k}, 1<<20); err == nil {
			t.Fatal("verified with a malformed key")
		}
	}
}
