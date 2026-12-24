package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/internal/release"
)

func mustRun(t *testing.T, args ...string) string {
	t.Helper()
	var out, errb bytes.Buffer
	if code := run(args, &out, &errb); code != 0 {
		t.Fatalf("release-sign %s: exit %d: %s", strings.Join(args, " "), code, errb.String())
	}
	return out.String()
}

// TestEndToEnd generates a key, signs an HSTS list and a manifest for
// this platform and opens them again with internal/release: keys,
// signatures, the archive's hash and size, and the HSTS hosts.
func TestEndToEnd(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "release.key")
	out := mustRun(t, "keygen", "-out", key)
	if fi, err := os.Stat(key); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("key file: %v %v", fi, err)
	}
	var errb bytes.Buffer
	if run([]string{"keygen", "-out", key}, &bytes.Buffer{}, &errb) == 0 {
		t.Fatal("keygen overwrote an existing key")
	}
	pub := strings.TrimSpace(mustRun(t, "pubkey", "-key", key))
	if !strings.Contains(out, pub) || !strings.HasPrefix(pub, "ed25519:") {
		t.Fatalf("keygen output %q lacks public key %q", out, pub)
	}

	const base = "https://dl.example.org"
	hstsTxt := filepath.Join(dir, "hsts.txt")
	os.WriteFile(hstsTxt, []byte("# test\nrefresh.example include_subdomains\nexact.example\n"), 0o644)
	hstsOut := filepath.Join(dir, "hsts-preload.json")
	mustRun(t, "hsts", "-key", key, "-in", hstsTxt, "-out", hstsOut)
	if v := mustRun(t, "verify", "-pub", pub, "-in", hstsOut); !strings.Contains(v, "2 hosts") {
		t.Fatalf("verify hsts: %q", v)
	}

	asset := filepath.Join(dir, "ombrine-9.0.0-linux-amd64.tar.gz")
	payload := bytes.Repeat([]byte("binary "), 5000)
	os.WriteFile(asset, payload, 0o644)
	manifest := filepath.Join(dir, "stable.json")
	mustRun(t, "manifest", "-key", key, "-version", "9.0.0", "-min", "0.5.0",
		"-notes", base+"/notes",
		"-asset", runtime.GOOS+"/"+runtime.GOARCH+"="+asset+"="+base+"/dl/ombrine-9.0.0-linux-amd64.tar.gz",
		"-asset", "plan9/arm=sha256:"+strings.Repeat("ab", 32)+":10="+base+"/dl/other",
		"-hsts", hstsOut+"="+base+"/hsts-preload.json", "-out", manifest)
	if v := mustRun(t, "verify", "-pub", pub, "-in", manifest); !strings.Contains(v, "OK: manifest stable 9.0.0") {
		t.Fatalf("verify manifest: %q", v)
	}
	// another key does not verify it
	key2 := filepath.Join(dir, "other.key")
	mustRun(t, "keygen", "-out", key2)
	pub2 := strings.TrimSpace(mustRun(t, "pubkey", "-key", key2))
	if run([]string{"verify", "-pub", pub2, "-in", manifest}, &bytes.Buffer{}, &bytes.Buffer{}) == 0 {
		t.Fatal("verified with the wrong key")
	}

	read := func(p string) []byte {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	keys, err := release.ParsePublicKeys(pub2 + "," + pub)
	if err != nil {
		t.Fatal(err)
	}
	m, err := release.OpenManifest(read(manifest), keys)
	if err != nil {
		t.Fatal(err)
	}
	a := m.AssetFor(runtime.GOOS, runtime.GOARCH, "")
	sum := sha256.Sum256(payload)
	if m.Version != "9.0.0" || m.MinimumVersion != "0.5.0" || a == nil || a.SHA256 != hex.EncodeToString(sum[:]) || a.Size != int64(len(payload)) {
		t.Fatalf("manifest %+v", m)
	}
	l, err := release.OpenHSTSList(read(hstsOut), keys)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Entries) != 2 || l.Entries[0].Host != "refresh.example" || !l.Entries[0].IncludeSubdomains || l.Entries[1].IncludeSubdomains {
		t.Fatalf("HSTS list %+v", l.Entries)
	}
	if d := m.HSTSPreload; d == nil || d.URL != base+"/hsts-preload.json" || d.Size != int64(len(read(hstsOut))) {
		t.Fatalf("manifest hstsPreload %+v", d)
	}
	// the built-in list converts and signs
	if b, err := os.ReadFile("../../netload/hsts_preload.txt"); err == nil {
		p := filepath.Join(dir, "builtin.txt")
		os.WriteFile(p, b, 0o644)
		mustRun(t, "hsts", "-key", key, "-in", p, "-out", filepath.Join(dir, "builtin.json"))
	}
}

func TestBadInput(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "k")
	mustRun(t, "keygen", "-out", key)
	for _, args := range [][]string{
		{},
		{"nonsense"},
		{"manifest", "-key", key, "-version", "1.0"},
		{"manifest", "-key", key, "-version", "1.0.0", "-asset", "linux=x=y"},
		{"manifest", "-key", key, "-version", "1.0.0", "-expires", "8760h"},
		{"manifest", "-version", "1.0.0"},
		{"hsts", "-key", key},
		{"verify", "-pub", "ed25519:xx", "-in", key},
		{"pubkey", "-key", filepath.Join(dir, "missing")},
	} {
		if run(args, &bytes.Buffer{}, &bytes.Buffer{}) == 0 {
			t.Errorf("release-sign %v succeeded", args)
		}
	}
}

func TestEncryptedKeys(t *testing.T) {
	old := encryptIterations
	encryptIterations = 2000 // the real count costs seconds per key use
	defer func() { encryptIterations = old }()
	dir := t.TempDir()
	pass := filepath.Join(dir, "pass")
	os.WriteFile(pass, []byte("correct horse\n"), 0o600)
	wrong := filepath.Join(dir, "wrong")
	os.WriteFile(wrong, []byte("battery staple\n"), 0o600)
	key := filepath.Join(dir, "enc.key")
	out := mustRun(t, "keygen", "-encrypt", "-pass-file", pass, "-out", key)
	if b, _ := os.ReadFile(key); !bytes.Contains(b, []byte("ENCRYPTED PRIVATE KEY")) {
		t.Fatal("key not encrypted")
	}
	pub := strings.TrimSpace(mustRun(t, "pubkey", "-key", key, "-pass-file", pass))
	if !strings.Contains(out, pub) {
		t.Fatalf("pubkey %q not in keygen output %q", pub, out)
	}
	for _, args := range [][]string{
		{"pubkey", "-key", key},
		{"pubkey", "-key", key, "-pass-file", wrong},
		{"keygen", "-encrypt", "-out", filepath.Join(dir, "x.key")},
	} {
		var errb bytes.Buffer
		if run(args, &bytes.Buffer{}, &errb) == 0 {
			t.Errorf("%v succeeded", args)
		}
	}
	// signs like a plain key
	hstsTxt := filepath.Join(dir, "h.txt")
	os.WriteFile(hstsTxt, []byte("example.com\n"), 0o644)
	signed := filepath.Join(dir, "h.json")
	mustRun(t, "hsts", "-key", key, "-pass-file", pass, "-in", hstsTxt, "-out", signed)
	mustRun(t, "verify", "-pub", pub, "-in", signed)
}

// TestOpenSSLKeys reads keys encrypted by "openssl pkcs8 -topk8 -v2"
// (testdata/README).
func TestOpenSSLKeys(t *testing.T) {
	dir := t.TempDir()
	pass := filepath.Join(dir, "pass")
	os.WriteFile(pass, []byte("test"), 0o600)
	want, _ := os.ReadFile("testdata/openssl-pub.pem")
	for _, k := range []string{"testdata/openssl-aes256-sha256.key", "testdata/openssl-aes128.key"} {
		if got := mustRun(t, "pubkey", "-pem", "-key", k, "-pass-file", pass); got != string(want) {
			t.Errorf("%s: public key %q, want %q", k, got, want)
		}
	}
}

func TestPKCS8Bounds(t *testing.T) {
	der, err := encryptPKCS8([]byte("0123456789"), "pw", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := decryptPKCS8(der, "pw"); err != nil || string(got) != "0123456789" {
		t.Fatalf("round trip: %q %v", got, err)
	}
	if _, err := decryptPKCS8(der, "other"); err == nil {
		t.Fatal("wrong passphrase accepted")
	}
	// a file asking for more PBKDF2 work than the bound is refused
	// before any key derivation (built by editing the count)
	var info encryptedPKInfo
	var p2 pbes2Params
	var kp pbkdf2Params
	asn1.Unmarshal(der, &info)
	asn1.Unmarshal(info.Algo.Params.FullBytes, &p2)
	asn1.Unmarshal(p2.KDF.Params.FullBytes, &kp)
	kp.Iter = maxIterations + 1
	b, _ := asn1.Marshal(kp)
	p2.KDF.Params = asn1.RawValue{FullBytes: b}
	b, _ = asn1.Marshal(p2)
	info.Algo.Params = asn1.RawValue{FullBytes: b}
	huge, _ := asn1.Marshal(info)
	start := time.Now()
	if _, err := decryptPKCS8(huge, "pw"); err == nil || time.Since(start) > time.Second {
		t.Fatalf("iteration count above the bound: %v after %v", err, time.Since(start))
	}
	for i := 0; i < len(der); i += 7 {
		bad := append([]byte(nil), der...)
		bad[i] ^= 0x41
		decryptPKCS8(bad, "pw") // must not panic
	}
	decryptPKCS8(der[:len(der)/2], "pw")
}

func TestSums(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "k")
	mustRun(t, "keygen", "-out", key)
	pub := strings.TrimSpace(mustRun(t, "pubkey", "-key", key))
	a, b := filepath.Join(dir, "b.tar.gz"), filepath.Join(dir, "a.zip")
	os.WriteFile(a, []byte("bbb"), 0o644)
	os.WriteFile(b, []byte("aaa"), 0o644)
	sums := filepath.Join(dir, "SHA256SUMS")
	mustRun(t, "sums", "-key", key, "-out", sums, a, b)
	got, _ := os.ReadFile(sums)
	want := sha([]byte("aaa")) + "  a.zip\n" + sha([]byte("bbb")) + "  b.tar.gz\n"
	if string(got) != want {
		t.Fatalf("SHA256SUMS = %q, want %q", got, want)
	}
	if sig, _ := os.ReadFile(sums + ".sig"); len(sig) != 64 {
		t.Fatalf("signature is %d bytes", len(sig))
	}
	mustRun(t, "verify", "-pub", pub, "-in", sums, "-sig", sums+".sig")
	os.WriteFile(sums, append(got, 'x'), 0o644)
	if run([]string{"verify", "-pub", pub, "-in", sums, "-sig", sums + ".sig"}, &bytes.Buffer{}, &bytes.Buffer{}) == 0 {
		t.Fatal("tampered SHA256SUMS verified")
	}
	if pem := mustRun(t, "pubkey", "-pem", "-key", key); !strings.HasPrefix(pem, "-----BEGIN PUBLIC KEY-----") {
		t.Fatalf("pubkey -pem = %q", pem)
	}
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// TestHardwareTokenFlow: unsigned payload, bytes to sign, a signature
// made outside the tool (as a token would), assembled and verified.
func TestHardwareTokenFlow(t *testing.T) {
	dir := t.TempDir()
	_, priv, _ := ed25519.GenerateKey(nil)
	pub := release.FormatPublicKey(priv.Public().(ed25519.PublicKey))
	payload := filepath.Join(dir, "payload.json")
	mustRun(t, "manifest", "-version", "1.0.0", "-payload-out", payload,
		"-asset", "linux/amd64=sha256:"+strings.Repeat("cd", 32)+":5=https://example.org/x.tar.gz")
	toSign := filepath.Join(dir, "tosign.bin")
	mustRun(t, "pae", "-type", "manifest", "-in", payload, "-out", toSign)
	tb, _ := os.ReadFile(toSign)
	sigFile := filepath.Join(dir, "sig.bin")
	os.WriteFile(sigFile, ed25519.Sign(priv, tb), 0o644)
	signed := filepath.Join(dir, "stable.json")
	mustRun(t, "attach", "-type", "manifest", "-in", payload, "-sig", sigFile, "-pub", pub, "-out", signed)
	if v := mustRun(t, "verify", "-pub", pub, "-in", signed); !strings.Contains(v, "OK: manifest stable 1.0.0") {
		t.Fatalf("verify: %q", v)
	}
	// a signature of other bytes, or for another key, is refused
	os.WriteFile(sigFile, ed25519.Sign(priv, []byte("other")), 0o644)
	if run([]string{"attach", "-type", "manifest", "-in", payload, "-sig", sigFile, "-pub", pub}, &bytes.Buffer{}, &bytes.Buffer{}) == 0 {
		t.Fatal("bad signature attached")
	}
	// -payload-out with -key is a mistake
	key := filepath.Join(dir, "k")
	mustRun(t, "keygen", "-out", key)
	if run([]string{"manifest", "-key", key, "-version", "1.0.0", "-payload-out", payload}, &bytes.Buffer{}, &bytes.Buffer{}) == 0 {
		t.Fatal("-payload-out with -key accepted")
	}
}
