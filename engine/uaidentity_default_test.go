package engine

import (
	"net/url"
	"strings"
	"testing"

	"browser/netload"
	"browser/profile"
)

// TestUAIdentityProfileCompatAndPages verifies that existing profiles with
// Automatic (empty or "auto") follow the new Firefox default, explicit
// global and per-site choices (such as Chrome) are preserved, and
// about:version and about:settings reflect the active default.
func TestUAIdentityProfileCompatAndPages(t *testing.T) {
	prof := profile.OpenInMemory()
	t.Cleanup(func() { prof.Close() })
	ps := prof.Prefs()

	// Fresh / empty profile: Automatic resolves to Firefox + ProductToken.
	u, _ := url.Parse("https://example.com/")
	if id := UAIdentityFor(ps, u); !id.IsAuto() {
		t.Fatalf("fresh profile default = %v, want auto", id)
	}
	if got := defaultIdentityUA(ps); got != netload.DefaultUserAgent || !strings.Contains(got, "Firefox/"+netload.UAVersions.Firefox+" "+netload.ProductToken) {
		t.Fatalf("defaultIdentityUA = %q, want Firefox default %q", got, netload.DefaultUserAgent)
	}

	// Explicit "auto" in saved prefs follows the new Firefox default;
	// explicit per-site Chrome override is preserved.
	if err := ps.SetExtra(uaIdentityKey, []byte(`{"default":"auto","sites":{"chrome-only.example":{"id":"chrome-windows"}}}`)); err != nil {
		t.Fatal(err)
	}
	if !UAIdentityDefault(ps).IsAuto() {
		t.Fatalf("saved auto default = %v", UAIdentityDefault(ps))
	}
	chromeSite, _ := url.Parse("https://chrome-only.example/")
	if id := UAIdentityFor(ps, chromeSite); id.String() != "chrome-windows" {
		t.Fatalf("explicit per-site identity = %v, want chrome-windows", id)
	}
	if p := UAIdentityFor(ps, chromeSite).Resolve(false); p.Family != netload.UAFamilyChromium || !p.ClientHints {
		t.Fatalf("explicit chrome-windows profile = %+v", p)
	}

	// about:version and about:settings show the Firefox default and updated help text.
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:version")
	if txt := docText(tp); !strings.Contains(txt, netload.DefaultUserAgent) {
		t.Errorf("about:version missing Firefox default UA %q:\n%s", netload.DefaultUserAgent, txt)
	}
	tp.load("about:settings")
	if txt := docText(tp); !strings.Contains(txt, "Firefox-compatible user agent") || !strings.Contains(txt, netload.DefaultUserAgent) {
		t.Errorf("about:settings missing Firefox default explanation or UA:\n%s", txt)
	}

	// Explicit global Chrome default in an existing profile is preserved and shown in about:version.
	if err := ps.SetExtra(uaIdentityKey, []byte(`{"default":"chrome-linux"}`)); err != nil {
		t.Fatal(err)
	}
	ch, _ := netload.ParseUAIdentity("chrome-linux")
	wantChromeUA := ch.Resolve(false).UA
	if got := defaultIdentityUA(ps); got != wantChromeUA {
		t.Fatalf("explicit chrome-linux defaultIdentityUA = %q, want %q", got, wantChromeUA)
	}
	tp.load("about:version")
	if txt := docText(tp); !strings.Contains(txt, wantChromeUA) {
		t.Errorf("about:version did not reflect explicit global default %q:\n%s", wantChromeUA, txt)
	}
}
