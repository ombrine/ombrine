package engine

import (
	"net/url"
	"strings"
	"testing"

	"browser/netload"
	"browser/profile"
)

// A site's browser identity applies to its navigation, its subresources
// (another site's included), its window's fetch() and its workers (the
// worker script and the worker's own fetches), and navigator shows the
// same string; another site keeps the default. Firefox has no
// userAgentData; curl has no Fetch Metadata and a neutral navigator.
func TestUAIdentityPerSite(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/top": {body: `<img src="/img.png"><img src="{A}/img2.png"><script>
console.log('ua ' + navigator.userAgent);
console.log('uad ' + (typeof navigator.userAgentData));
console.log('plat ' + navigator.platform + '|' + navigator.vendor + '|' + navigator.oscpu);
fetch('/f').then(function() { console.log('fetched') });
var w = new Worker('/w.js'); w.onmessage = function(e) { console.log('worker ' + e.data) };
</script>`},
		"B/top": {body: `<img src="/img.png"><script>
console.log('ua ' + navigator.userAgent);
console.log('plat ' + navigator.platform + '|' + navigator.vendor + '|' + navigator.appVersion);
fetch('/f').then(function() { console.log('fetched') });
</script>`},
		"A/w.js":    {ct: "text/javascript", body: `fetch('/wf').then(function() { postMessage(navigator.userAgent) })`},
		"A/img.png": {png: true}, "A/img2.png": {png: true}, "B/img.png": {png: true},
		"A/f": {ct: "text/plain", body: "ok"}, "A/wf": {ct: "text/plain", body: "ok"}, "B/f": {ct: "text/plain", body: "ok"},
	})
	prof := profile.OpenInMemory()
	t.Cleanup(func() { prof.Close() })
	ps := prof.Prefs()
	// sites.AL (localhost) is served by A; sites.B (127.0.0.1) by B
	al, _ := url.Parse(sites.AL + "/top")
	bu, _ := url.Parse(sites.B.URL + "/top")
	ff, _ := netload.ParseUAIdentity("firefox-linux")
	if err := SetUAIdentitySite(ps, profile.SiteKey(al), ff); err != nil {
		t.Fatal(err)
	}
	ffUA := ff.Resolve(false).UA

	tp := newWebPage(t, func(c *Config) { c.Profile = prof })
	tp.load(sites.AL + "/top")
	if !reWait(tp, "worker ") || !reWait(tp, "fetched") {
		t.Fatalf("page did not finish; logs %q", tp.logs.get(""))
	}
	reSettle(tp)
	for _, l := range []string{"ua " + ffUA, "uad undefined", "plat Linux x86_64||Linux x86_64", "worker " + ffUA} {
		if !tp.logs.has("log " + l) {
			t.Errorf("missing %q; logs %q", l, tp.logs.get("log "))
		}
	}
	for _, path := range []string{"/top", "/img.png", "/img2.png", "/f", "/w.js", "/wf"} {
		site := "A"
		reqs := sites.seen(site, "GET", path)
		if len(reqs) == 0 {
			t.Errorf("%s: not requested", path)
			continue
		}
		for _, r := range reqs {
			if got := r.hdr.Get("User-Agent"); got != ffUA {
				t.Errorf("%s: User-Agent %q, want %q", path, got, ffUA)
			}
			if r.hdr.Get("Sec-Ch-Ua") != "" {
				t.Errorf("%s: Sec-CH-UA sent under Firefox: %q", path, r.hdr.Get("Sec-Ch-Ua"))
			}
		}
	}

	// the other site keeps the default
	tp2 := newWebPage(t, func(c *Config) { c.Profile = prof })
	tp2.load(bu.String())
	if !reWait(tp2, "fetched") {
		t.Fatalf("B did not finish; logs %q", tp2.logs.get(""))
	}
	reSettle(tp2)
	for _, path := range []string{"/top", "/img.png", "/f"} {
		for _, r := range sites.seen("B", "GET", path) {
			if got := r.hdr.Get("User-Agent"); got != netload.DefaultUserAgent {
				t.Errorf("B %s: User-Agent %q, want the default", path, got)
			}
		}
	}

	// curl for B: no Fetch Metadata, no client hints, neutral navigator
	curl, _ := netload.ParseUAIdentity("curl")
	if err := SetUAIdentitySite(ps, profile.SiteKey(bu), curl); err != nil {
		t.Fatal(err)
	}
	n := len(sites.seen("B", "GET", "/top"))
	tp3 := newWebPage(t, func(c *Config) { c.Profile = prof })
	tp3.load(bu.String() + "?2")
	if !reWait(tp3, "fetched") {
		t.Fatalf("B (curl) did not finish; logs %q", tp3.logs.get(""))
	}
	reSettle(tp3)
	curlUA := curl.Resolve(false).UA
	if !tp3.logs.has("log ua "+curlUA) || !tp3.logs.has("log plat ||"+strings.TrimPrefix(curlUA, "curl/")) {
		t.Errorf("curl navigator: %q", tp3.logs.get("log "))
	}
	reqs := sites.seen("B", "GET", "/top")
	if len(reqs) <= n {
		t.Fatal("no second navigation")
	}
	for _, r := range append(reqs[n:], sites.seen("B", "GET", "/f")[1:]...) {
		if r.hdr.Get("User-Agent") != curlUA || r.hdr.Get("Sec-Fetch-Mode") != "" || r.hdr.Get("Sec-Ch-Ua") != "" || r.hdr.Get("Accept-Language") != "" {
			t.Errorf("curl %s: %v", r.path, r.hdr)
		}
	}

	// a reset site goes back to the default
	if err := ClearUAIdentitySite(ps, profile.SiteKey(bu)); err != nil {
		t.Fatal(err)
	}
	if id := UAIdentityFor(ps, bu); !id.IsAuto() {
		t.Errorf("after reset: %v", id)
	}
}

// The stored identities: default and per-site, reset, normalization of
// impossible combinations, and junk in the prefs section.
func TestUAIdentityStore(t *testing.T) {
	prof := profile.OpenInMemory()
	t.Cleanup(func() { prof.Close() })
	ps := prof.Prefs()
	u, _ := url.Parse("https://www.example.com/x")
	if !UAIdentityFor(ps, u).IsAuto() {
		t.Fatal("default not Automatic")
	}
	ch, _ := netload.ParseUAIdentity("chrome-windows")
	if err := SetUAIdentityDefault(ps, ch); err != nil {
		t.Fatal(err)
	}
	if UAIdentityFor(ps, u) != ch {
		t.Fatal("global default not used")
	}
	sf, _ := netload.ParseUAIdentity("safari-macos")
	if err := SetUAIdentitySite(ps, "example.com", sf); err != nil {
		t.Fatal(err)
	}
	if UAIdentityFor(ps, u) != sf {
		t.Fatal("site override not used")
	}
	if got := UAIdentitySites(ps); len(got) != 1 || got[0].Site != "example.com" {
		t.Fatalf("sites %v", got)
	}
	_ = ClearUAIdentitySite(ps, "example.com")
	if UAIdentityFor(ps, u) != ch {
		t.Fatal("reset")
	}
	_ = SetUAIdentityDefault(ps, netload.UAIdentity{})
	if raw := ps.Extra(uaIdentityKey); raw != nil {
		t.Errorf("section left behind: %s", raw)
	}
	// junk is ignored
	_ = ps.SetExtra(uaIdentityKey, []byte(`{"default":"safari-windows","sites":{"example.com":{"id":"opera"},"EXAMPLE.org":{"id":"curl"}}}`))
	if !UAIdentityDefault(ps).IsAuto() || len(UAIdentitySites(ps)) != 0 {
		t.Errorf("junk accepted: %v %v", UAIdentityDefault(ps), UAIdentitySites(ps))
	}
	// impossible combinations from forms
	if got := NormalizeUAIdentity(netload.UAIdentity{Browser: netload.UABrowserCurl, OS: netload.UAOSIOS}); got.String() != "curl" {
		t.Errorf("curl normalized to %v", got)
	}
	if got := NormalizeUAIdentity(netload.UAIdentity{Browser: netload.UABrowserSafari, OS: netload.UAOSWindows}); got.OS != netload.UAOSMacOS {
		t.Errorf("safari normalized to %v", got)
	}
	f := url.Values{"b": {"safari"}, "o": {"windows"}}
	if id, ok := uaIDForm(f); !ok || id.String() != "safari-macos" {
		t.Errorf("form: %v %v", id, ok)
	}
	if _, ok := uaIDForm(url.Values{"b": {"opera"}}); ok {
		t.Error("unknown browser accepted")
	}
}

// Desktop site turns a mobile identity into its desktop form.
func TestUAIdentityDesktopSite(t *testing.T) {
	fa, _ := netload.ParseUAIdentity("firefox-android")
	if got := fa.Resolve(true).UA; !strings.Contains(got, "X11; Linux") {
		t.Errorf("firefox-android desktop: %q", got)
	}
	si, _ := netload.ParseUAIdentity("safari-ios")
	if got := si.Resolve(true).UA; !strings.Contains(got, "Macintosh") {
		t.Errorf("safari-ios desktop: %q", got)
	}
	aa, _ := netload.ParseUAIdentity("android")
	if got := aa.Resolve(true).UA; got != netload.DesktopSiteUA() {
		t.Errorf("auto-android desktop: %q", got)
	}
}
