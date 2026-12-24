package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"browser/internal/release"
)

// Regression tests for the 2026-12-23 review of release-sign.

func hostsText(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "host-number-%07d.example-domain-for-size.org include_subdomains\n", i)
	}
	return b.String()
}

// Finding 2: verify accepts HSTS files larger than a manifest may be.
func TestRegressVerifyLargeHSTS(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "k")
	mustRun(t, "keygen", "-out", key)
	pub := strings.TrimSpace(mustRun(t, "pubkey", "-key", key))
	txt := filepath.Join(dir, "h.txt")
	os.WriteFile(txt, []byte(hostsText(6000)), 0o644)
	out := filepath.Join(dir, "h.json")
	mustRun(t, "hsts", "-key", key, "-in", txt, "-out", out)
	if fi, _ := os.Stat(out); fi.Size() <= release.MaxManifestSize {
		t.Fatalf("test file only %d bytes", fi.Size())
	}
	if v := mustRun(t, "verify", "-pub", pub, "-in", out); !strings.Contains(v, "6000 hosts") {
		t.Fatalf("verify: %q", v)
	}
}

// Finding 4: no signed file is written that browsers would refuse for
// its size.
func TestRegressOutputSizeLimits(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "k")
	mustRun(t, "keygen", "-out", key)
	// an HSTS list whose payload fits but whose envelope does not
	txt := filepath.Join(dir, "h.txt")
	os.WriteFile(txt, []byte(hostsText(130000)), 0o644)
	out := filepath.Join(dir, "h.json")
	var errb bytes.Buffer
	if run([]string{"hsts", "-key", key, "-in", txt, "-out", out}, &bytes.Buffer{}, &errb) == 0 {
		fi, _ := os.Stat(out)
		t.Fatalf("wrote a %d-byte HSTS file (limit %d)", fi.Size(), release.MaxHSTSFileSize)
	}
	if !strings.Contains(errb.String(), "would be refused") {
		t.Fatalf("error: %q", errb.String())
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("an output file was written")
	}
	// attach of a manifest whose envelope exceeds the manifest limit
	_, priv, _ := ed25519.GenerateKey(nil)
	pubs := release.FormatPublicKey(priv.Public().(ed25519.PublicKey))
	payload := filepath.Join(dir, "p.json")
	mustRun(t, "manifest", "-version", "1.0.0", "-payload-out", payload)
	p, _ := os.ReadFile(payload)
	p = append(p, bytes.Repeat([]byte(" "), 200<<10)...) // valid JSON, payload under 256 KiB
	os.WriteFile(payload, p, 0o644)
	sig := filepath.Join(dir, "sig")
	os.WriteFile(sig, ed25519.Sign(priv, release.PAE(release.ManifestType, p)), 0o644)
	if run([]string{"attach", "-type", "manifest", "-in", payload, "-sig", sig, "-pub", pubs, "-out", filepath.Join(dir, "m.json")}, &bytes.Buffer{}, &bytes.Buffer{}) == 0 {
		t.Fatal("attach wrote a manifest larger than browsers accept")
	}
}

// Finding 5: a -pass-file pipe is read once, for several keys and for
// manifest -hsts (which needs the keys twice).
func TestRegressPassFilePipe(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses /dev/fd")
	}
	old := encryptIterations
	encryptIterations = 1000
	defer func() { encryptIterations = old }()
	dir := t.TempDir()
	pf := filepath.Join(dir, "pass")
	os.WriteFile(pf, []byte("pw\n"), 0o600)
	k1, k2 := filepath.Join(dir, "k1"), filepath.Join(dir, "k2")
	mustRun(t, "keygen", "-encrypt", "-pass-file", pf, "-out", k1)
	mustRun(t, "keygen", "-encrypt", "-pass-file", pf, "-out", k2)
	txt := filepath.Join(dir, "h.txt")
	os.WriteFile(txt, []byte("example.com\n"), 0o644)
	hsts := filepath.Join(dir, "h.json")
	mustRun(t, "hsts", "-key", k1, "-pass-file", pf, "-in", txt, "-out", hsts)
	pipe := func() string {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte("pw\n"))
		w.Close()
		t.Cleanup(func() { r.Close() })
		return fmt.Sprintf("/dev/fd/%d", r.Fd())
	}
	mustRun(t, "pubkey", "-key", k1, "-key", k2, "-pass-file", pipe())
	mustRun(t, "manifest", "-key", k1, "-pass-file", pipe(), "-version", "1.0.0",
		"-hsts", hsts+"=https://example.org/h.json", "-out", filepath.Join(dir, "m.json"))
}

// Finding 8: asset sizes are strict decimal byte counts.
func TestRegressAssetSize(t *testing.T) {
	h := strings.Repeat("ab", 32)
	for _, size := range []string{"100MB", "0100", "123abc", "-5", "0", "", "1e3", "0x10", " 12"} {
		if a, err := parseAsset("linux/amd64=sha256:" + h + ":" + size + "=https://example.org/a"); err == nil {
			t.Errorf("size %q accepted as %d", size, a.Size)
		}
	}
	if a, err := parseAsset("linux/amd64=sha256:" + h + ":31457280=https://example.org/a"); err != nil || a.Size != 31457280 {
		t.Fatalf("valid size: %+v %v", a, err)
	}
}

// the dispatch in verify still reports a manifest normally
func TestRegressVerifyManifestDispatch(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "k")
	mustRun(t, "keygen", "-out", key)
	pub := strings.TrimSpace(mustRun(t, "pubkey", "-key", key))
	m := filepath.Join(dir, "m.json")
	mustRun(t, "manifest", "-key", key, "-version", "1.0.0", "-out", m)
	if v := mustRun(t, "verify", "-pub", pub, "-in", m); !strings.HasPrefix(v, "OK: manifest") {
		t.Fatalf("verify: %q", v)
	}
	var e release.Envelope
	b, _ := os.ReadFile(m)
	json.Unmarshal(b, &e)
	e.PayloadType = release.HSTSType // claims HSTS: refused (the signature covers the type)
	b, _ = json.Marshal(e)
	os.WriteFile(m, b, 0o644)
	if run([]string{"verify", "-pub", pub, "-in", m}, &bytes.Buffer{}, &bytes.Buffer{}) == 0 {
		t.Fatal("type-swapped file verified")
	}
}
