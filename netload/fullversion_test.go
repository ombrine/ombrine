package netload

import (
	"strings"
	"testing"
)

// TestChromeIdentityFullVersion: the Chrome identity reports Chromium's
// full build version in its high-entropy client hints, the same in
// Sec-CH-UA-Full-Version and the full version list, while the UA string
// keeps the reduced version.
func TestChromeIdentityFullVersion(t *testing.T) {
	id, ok := ParseUAIdentity("chrome-linux")
	if !ok {
		t.Fatal("chrome-linux not parsed")
	}
	p := id.Resolve(false)
	if p.FullVersion != ChromeFullVersion {
		t.Errorf("FullVersion = %q, want %q", p.FullVersion, ChromeFullVersion)
	}
	want := `"Not:A-Brand";v="8.0.0.0", "Chromium";v="` + ChromeFullVersion + `", "Google Chrome";v="` + ChromeFullVersion + `"`
	if got := brandHeader(p.FullBrands); got != want {
		t.Errorf("full version list = %s, want %s", got, want)
	}
	if want := "Chrome/" + ChromeMajor + ".0.0.0 "; !strings.Contains(p.UA, want) {
		t.Errorf("UA %q lacks %q", p.UA, want)
	}
}
