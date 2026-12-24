package csp

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"strings"
	"testing"
)

func sriDigest(alg string, body string) string {
	switch alg {
	case "sha384":
		h := sha512.Sum384([]byte(body))
		return "sha384-" + base64.StdEncoding.EncodeToString(h[:])
	case "sha512":
		h := sha512.Sum512([]byte(body))
		return "sha512-" + base64.StdEncoding.EncodeToString(h[:])
	}
	h := sha256.Sum256([]byte(body))
	return "sha256-" + base64.StdEncoding.EncodeToString(h[:])
}

func TestParseIntegrity(t *testing.T) {
	body := "alert(1)"
	good := sriDigest("sha256", body)
	for _, tc := range []struct {
		attr     string
		hashes   int
		warnings int
	}{
		{"", 0, 0},
		{"   ", 0, 0},
		{good, 1, 0},
		{"  " + good + "\t\n" + sriDigest("sha512", body) + " ", 2, 0},
		{good + "?foo=bar", 1, 0},
		{"md5-abcd", 0, 1},
		{"sha1-abcd " + good, 1, 1},
		{"nonsense", 0, 1},
		{"sha256-", 0, 1},
		{"sha256-ab!cd", 0, 1},
		{"SHA256-abcd", 0, 1}, // case sensitive, as Chromium
		{"sha-256-abcd", 1, 0},
		{"sha256-abc_-d", 1, 0},
	} {
		m := ParseIntegrity(tc.attr)
		if len(m.hashes) != tc.hashes || len(m.Warnings) != tc.warnings {
			t.Errorf("ParseIntegrity(%q) = %d hashes, %d warnings (%v); want %d, %d", tc.attr, len(m.hashes), len(m.Warnings), m.Warnings, tc.hashes, tc.warnings)
		}
	}
}

func TestCheckIntegrity(t *testing.T) {
	body := []byte("alert('Hello, world.');")
	s256, s384, s512 := sriDigest("sha256", string(body)), sriDigest("sha384", string(body)), sriDigest("sha512", string(body))
	bad256 := sriDigest("sha256", "other")
	bad512 := sriDigest("sha512", "other")
	urlSafe := strings.NewReplacer("+", "-", "/", "_").Replace(strings.TrimRight(s384, "="))
	for _, tc := range []struct {
		name     string
		attr     string
		eligible bool
		ok       bool
		checked  bool
	}{
		{"none", "", false, true, false},
		{"sha256", s256, true, true, true},
		{"sha384", s384, true, true, true},
		{"sha512", s512, true, true, true},
		{"base64url unpadded", urlSafe, true, true, true},
		{"mismatch", bad256, true, false, true},
		{"one of several matches", bad256 + " " + s256, true, true, true},
		{"strongest wins (weaker matches)", s256 + " " + bad512, true, false, true},
		{"strongest wins (stronger matches)", bad256 + " " + s512, true, true, true},
		{"unknown algorithm only", "sha1-xyz", false, true, false},
		{"ineligible", s256, false, false, true},
		{"options ignored", s256 + "?ct=application/javascript", true, true, true},
		{"malformed digest", "sha256-@@@", false, true, false},
	} {
		r := CheckIntegrity(tc.attr, body, tc.eligible, "https://example.com/x.js")
		if r.OK != tc.ok || r.Checked != tc.checked {
			t.Errorf("%s: CheckIntegrity = ok %v checked %v (%q); want %v %v", tc.name, r.OK, r.Checked, r.Error, tc.ok, tc.checked)
		}
		if !r.OK && r.Error == "" {
			t.Errorf("%s: failure without a message", tc.name)
		}
	}
	r := CheckIntegrity(bad256, body, true, "https://example.com/x.js")
	want := "Failed to find a valid digest in the 'integrity' attribute for resource 'https://example.com/x.js' with computed SHA-256 integrity '" + strings.TrimPrefix(s256, "sha256-") + "'. The resource has been blocked."
	if r.Error != want {
		t.Errorf("message = %q, want %q", r.Error, want)
	}
	r = CheckIntegrity(s256, body, false, "https://example.com/x.js")
	if !strings.HasPrefix(r.Error, "Subresource Integrity: The resource 'https://example.com/x.js' has an integrity attribute, but the resource requires the request to be CORS enabled") {
		t.Errorf("CORS message = %q", r.Error)
	}
}

func TestParseIntegrityBounds(t *testing.T) {
	long := strings.Repeat("sha256-"+strings.Repeat("A", 43)+"= ", 10000)
	m := ParseIntegrity(long)
	if len(m.hashes) > MaxIntegrityHashes {
		t.Fatalf("%d hashes, cap %d", len(m.hashes), MaxIntegrityHashes)
	}
}

func FuzzParseIntegrity(f *testing.F) {
	for _, s := range []string{"", "sha256-abc", "sha384-" + strings.Repeat("A", 64) + "?x", "sha-512-a_b-c== sha1-x  md5", "\v\fsha256-=", "sha256-a?b?c"} {
		f.Add(s, []byte("body"))
	}
	f.Fuzz(func(t *testing.T, attr string, body []byte) {
		m := ParseIntegrity(attr)
		if len(m.hashes)+len(m.Warnings) > MaxIntegrityHashes {
			t.Fatalf("over the token cap")
		}
		ok, _ := m.Match(body)
		if m.Empty() && !ok {
			t.Fatalf("empty metadata must match")
		}
		r := CheckIntegrity(attr, body, true, "u")
		if r.OK != ok && attr != "" {
			t.Fatalf("CheckIntegrity %v != Match %v", r.OK, ok)
		}
	})
}

func TestIntegrityCanonical(t *testing.T) {
	a := sriDigest("sha256", "x")
	b := sriDigest("sha512", "y")
	url := strings.NewReplacer("+", "-", "/", "_").Replace(strings.TrimRight(a, "="))
	if ParseIntegrity(a+"?foo "+b).Canonical() != ParseIntegrity("  "+b+" "+url+"?bar md5-zz").Canonical() {
		t.Errorf("equivalent metadata has different canonical forms")
	}
	if ParseIntegrity(a).Canonical() == ParseIntegrity(b).Canonical() {
		t.Errorf("different metadata has the same canonical form")
	}
}
