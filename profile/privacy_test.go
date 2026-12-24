package profile

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/netload"
)

func TestPrivacyDefaults(t *testing.T) {
	d := DefaultPrefs()
	if d.ThirdPartyCookies != CookiesPartition || !d.GPC || d.HTTPSOnly || d.ClearOnExit || d.PrivacyDefaults != privacyDefaultsVersion {
		t.Fatalf("defaults %+v", d)
	}
	for _, c := range []struct {
		file    string
		cookies string
		gpc     bool
	}{
		{`{"thirdPartyCookies":"allow","gpc":false}`, CookiesPartition, true}, // before the privacy defaults
		{`{"thirdPartyCookies":"block","gpc":false}`, CookiesBlock, true},
		{`{}`, CookiesPartition, true},
		{`{"thirdPartyCookies":"allow","gpc":false,"privacyDefaults":1}`, CookiesAllow, false}, // a choice made since
		{`{"thirdPartyCookies":"bogus","privacyDefaults":1}`, CookiesPartition, true},
	} {
		p, _, _, err := decodePrefs([]byte(c.file))
		if err != nil {
			t.Fatal(err)
		}
		if p.ThirdPartyCookies != c.cookies || p.GPC != c.gpc || p.PrivacyDefaults != privacyDefaultsVersion {
			t.Errorf("%s: cookies %q gpc %v version %d", c.file, p.ThirdPartyCookies, p.GPC, p.PrivacyDefaults)
		}
	}
}

func TestThirdPartyCookieModeExceptions(t *testing.T) {
	ps := NewMemoryPrefs(DefaultPrefs())
	if m := ps.ThirdPartyCookieMode("news.example"); m != netload.ThirdPartyCookiesPartition {
		t.Fatalf("default mode %d", m)
	}
	if err := ps.UpdateSite("sso.example", func(s *SiteSettings) { s.ThirdPartyCookies = ToggleAllow }); err != nil {
		t.Fatal(err)
	}
	if err := ps.UpdateSite("strict.example", func(s *SiteSettings) { s.ThirdPartyCookies = ToggleBlock }); err != nil {
		t.Fatal(err)
	}
	if m := ps.ThirdPartyCookieMode("sso.example"); m != netload.ThirdPartyCookiesAllow {
		t.Fatalf("exception allow: %d", m)
	}
	if m := ps.ThirdPartyCookieMode("strict.example"); m != netload.ThirdPartyCookiesBlock {
		t.Fatalf("exception block: %d", m)
	}
	_ = ps.Update(func(p *Prefs) { p.ThirdPartyCookies = CookiesBlock })
	if m := ps.ThirdPartyCookieMode(""); m != netload.ThirdPartyCookiesBlock {
		t.Fatalf("global block: %d", m)
	}
	_ = ps.Update(func(p *Prefs) { p.ThirdPartyCookies = CookiesAllow })
	if m := ps.ThirdPartyCookieMode("news.example"); m != netload.ThirdPartyCookiesAllow {
		t.Fatalf("global allow: %d", m)
	}
	// a bogus toggle is dropped
	_ = ps.SetSite("x.example", SiteSettings{ThirdPartyCookies: "maybe", InsecureHTTP: ToggleBlock})
	if _, ok := ps.Site("x.example"); ok {
		t.Fatal("invalid toggles stored")
	}
}

// An end-to-end check of the profile's jar policy: partitioned by
// default, a top-level exception and a Storage Access grant give an
// embedded site its own cookies.
func TestProfileCookiePolicy(t *testing.T) {
	p := OpenInMemory()
	p.ConfigureLoader(&netload.Loader{})
	jar := p.Cookies()
	idp := mustParse(t, "https://login.idp.example/session")
	top := mustParse(t, "https://app.example/")
	embedded := netload.CookieContext{SiteForCookies: top, TopLevelSite: top}
	jar.SetCookiesFromResponse(idp, []*http.Cookie{{Name: "sid", Value: "1", Secure: true, SameSite: http.SameSiteNoneMode}}, netload.CookieContext{})
	if got := jar.CookieHeader(idp, embedded); got != "" {
		t.Fatalf("partitioned by default, but the embedded IdP got %q", got)
	}
	p.SetStorageAccess("app.example", "idp.example", true)
	if got := jar.CookieHeader(idp, embedded); got != "sid=1" {
		t.Fatalf("storage access grant: %q", got)
	}
	if m := jar.ThirdPartyMode(idp, top); m != netload.ThirdPartyCookiesAllow {
		t.Fatalf("ThirdPartyMode with grant: %d", m)
	}
	p.RevokeStorageAccess("app.example", "")
	if got := jar.CookieHeader(idp, embedded); got != "" {
		t.Fatalf("revoked grant still sends %q", got)
	}
	_ = p.Prefs().UpdateSite("app.example", func(s *SiteSettings) { s.ThirdPartyCookies = ToggleAllow })
	if got := jar.CookieHeader(idp, embedded); got != "sid=1" {
		t.Fatalf("site exception: %q", got)
	}
	// a refusal is remembered but grants nothing
	p.SetStorageAccess("other.example", "idp.example", false)
	if dec, ok := p.StorageAccess("https://other.example/", "idp.example"); !dec || ok {
		t.Fatalf("refusal: decided %v allowed %v", dec, ok)
	}
}

func mustParse(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestStorageAccessGrants(t *testing.T) {
	p := OpenInMemory()
	now := time.Unix(1_800_000_000, 0)
	s := p.storageAccess()
	s.now = func() time.Time { return now }
	p.SetStorageAccess("app.example", "idp.example", true)
	p.SetStorageAccess("app.example", "app.example", true) // same site: nothing to grant
	p.SetStorageAccess("", "idp.example", true)
	if gs := p.StorageAccessGrants(); len(gs) != 1 || gs[0].Top != "https://app.example" || gs[0].Site != "https://idp.example" || !gs[0].Allow {
		t.Fatalf("grants %+v", gs)
	}
	// expiry
	now = now.Add(storageAccessTTL + time.Second)
	if dec, _ := p.StorageAccess("app.example", "idp.example"); dec {
		t.Fatal("expired grant still decided")
	}
	if len(p.StorageAccessGrants()) != 0 {
		t.Fatal("expired grant listed")
	}
	// bounded: the oldest decision goes
	for i := 0; i < maxStorageAccessGrants+20; i++ {
		now = now.Add(time.Second)
		p.SetStorageAccess("top"+itoa(i)+".example", "idp.example", true)
	}
	gs := p.StorageAccessGrants()
	if len(gs) != maxStorageAccessGrants {
		t.Fatalf("%d grants kept", len(gs))
	}
	if dec, _ := p.StorageAccess("top0.example", "idp.example"); dec {
		t.Fatal("oldest grant kept")
	}
	if dec, ok := p.StorageAccess("top"+itoa(maxStorageAccessGrants+19)+".example", "idp.example"); !dec || !ok {
		t.Fatal("newest grant lost")
	}
	if len(p.Prefs().Extra(storageAccessKey)) > maxExtraBytes {
		t.Fatal("grants section over the prefs section limit")
	}
	p.RevokeStorageAccess("", "")
	if len(p.StorageAccessGrants()) != 0 {
		t.Fatal("revoke all left grants")
	}
}

func TestPrivacyPersistence(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, SaveDelay: 10 * time.Millisecond, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	p.ConfigureLoader(&netload.Loader{})
	jar := p.Cookies()
	tr := mustParse(t, "https://cdn.tracker.example/p")
	top := mustParse(t, "https://news.example/")
	ctx := netload.CookieContext{SiteForCookies: top, TopLevelSite: top}
	jar.SetCookiesFromResponse(tr, []*http.Cookie{{Name: "id", Value: "1", Secure: true, SameSite: http.SameSiteNoneMode, MaxAge: 3600}}, ctx)
	p.SetStorageAccess("app.example", "idp.example", true)
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p, err = Open(Options{Dir: dir, SaveDelay: 10 * time.Millisecond, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	p.ConfigureLoader(&netload.Loader{})
	if got := p.Cookies().CookieHeader(tr, ctx); got != "id=1" {
		t.Fatalf("partitioned cookie after reopen: %q", got)
	}
	if got := p.Cookies().CookieHeader(tr, netload.CookieContext{}); got != "" {
		t.Fatalf("partitioned cookie became first-party: %q", got)
	}
	if dec, ok := p.StorageAccess("app.example", "idp.example"); !dec || !ok {
		t.Fatal("grant lost on reopen")
	}
	// site data list and per-site clearing
	sd := p.SiteData()
	if len(sd) != 1 || sd[0].Site != "tracker.example" || sd[0].Cookies != 1 || sd[0].PartitionedCookie != 1 {
		t.Fatalf("site data %+v", sd)
	}
	p.ClearSite("news.example") // the partition of news.example goes too
	if len(p.SiteData()) != 0 {
		t.Fatalf("after ClearSite: %+v", p.SiteData())
	}
	jar = p.Cookies()
	jar.SetCookiesFromResponse(mustParse(t, "https://news.example/"), []*http.Cookie{{Name: "keep", Value: "1", MaxAge: 3600}}, netload.CookieContext{})
	// clear on exit
	_ = p.Prefs().Update(func(pr *Prefs) { pr.ClearOnExit = true })
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "cookies.json"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `"cookies":[]`; !strings.Contains(string(b), want) {
		t.Fatalf("cookies.json after clear on exit: %s", b)
	}
	p, err = Open(Options{Dir: dir, SaveDelay: 10 * time.Millisecond, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if p.Cookies().Len() != 0 || len(p.StorageAccessGrants()) != 0 {
		t.Fatalf("clear on exit left %d cookies, %d grants", p.Cookies().Len(), len(p.StorageAccessGrants()))
	}
}

func TestHTTPSOnlyFor(t *testing.T) {
	ps := NewMemoryPrefs(DefaultPrefs())
	u := mustParse(t, "http://www.legacy.example/")
	if ps.HTTPSOnlyFor(u) {
		t.Fatal("HTTPS-Only on by default")
	}
	_ = ps.Update(func(p *Prefs) { p.HTTPSOnly = true })
	if !ps.HTTPSOnlyFor(u) {
		t.Fatal("HTTPS-Only on: not upgraded")
	}
	if err := ps.AllowInsecureHTTP("legacy.example"); err != nil {
		t.Fatal(err)
	}
	if ps.HTTPSOnlyFor(u) || !ps.HTTPSOnlyFor(mustParse(t, "http://other.example/")) {
		t.Fatal("per-site exception")
	}
}
