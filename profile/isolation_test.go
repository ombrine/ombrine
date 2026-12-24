package profile

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"browser/netload"
)

// Clear on exit also clears every container and the HSTS entries
// (regression: containers closed before the clearing and were skipped).
func TestClearOnExitContainersAndHSTS(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prof")
	p, err := Open(Options{Dir: dir, SaveDelay: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Prefs().Update(func(pr *Prefs) { pr.ClearOnExit = true })
	u := mustURL(t, "https://bank.example/app")
	ck := &http.Cookie{Name: "auth", Value: "secret", Path: "/", Secure: true, MaxAge: 86400}
	p.Cookies().SetCookies(u, []*http.Cookie{ck})
	p.HSTS().ProcessHeader(u, []string{"max-age=31536000"})
	work, err := p.Containers().Open("work")
	if err != nil {
		t.Fatal(err)
	}
	work.Cookies().SetCookies(u, []*http.Cookie{ck})
	_ = work.LocalStorage("https://bank.example").Set("k", "work-val")
	work.HSTS().ProcessHeader(u, []string{"max-age=31536000"})
	work.SetStorageAccess("https://top.example", "https://embed.example", true)
	work.DiskCache().Save(&netload.CachedResponse{
		Key: "https://bank.example https://bank.example #public\nhttps://bank.example/app",
		URL: "https://bank.example/app", Status: 200, Body: []byte("cached-work"),
	})
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p2, err := Open(Options{Dir: dir, SaveDelay: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	w2, err := p2.Containers().Open("work")
	if err != nil {
		t.Fatal(err)
	}
	ls, _ := w2.LocalStorage("https://bank.example").Get("k")
	dec, _ := w2.StorageAccess("https://top.example", "https://embed.example")
	if n := len(w2.Cookies().All()); n > 0 || ls != "" || len(w2.HSTS().Entries()) > 0 || dec || w2.DiskCache().Len() > 0 {
		t.Errorf("container kept data: cookies=%d ls=%q hsts=%d sa=%v cache=%d", n, ls, len(w2.HSTS().Entries()), dec, w2.DiskCache().Len())
	}
	if n := len(p2.HSTS().Entries()); n > 0 || len(p2.Cookies().All()) > 0 {
		t.Errorf("root kept HSTS %d / cookies %d", n, len(p2.Cookies().All()))
	}
}

// A container's Clear data revokes its Storage Access grants at once and
// for good (regression: a cached copy stayed active and was written back).
func TestContainerClearRevokesStorageAccess(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prof")
	p, err := Open(Options{Dir: dir, SaveDelay: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	work, err := p.Containers().Open("work")
	if err != nil {
		t.Fatal(err)
	}
	_ = work.NewLoader()
	work.SetStorageAccess("https://top.example", "https://tracker.example", true)
	if err := p.Containers().Clear("work"); err != nil {
		t.Fatal(err)
	}
	dec, _ := work.StorageAccess("https://top.example", "https://tracker.example")
	mode := work.Cookies().ThirdPartyMode(mustURL(t, "https://tracker.example/"), mustURL(t, "https://top.example/"))
	if dec || len(work.StorageAccessGrants()) > 0 || mode == netload.ThirdPartyCookiesAllow {
		t.Fatalf("after Clear: decided %v, grants %v, mode %v", dec, work.StorageAccessGrants(), mode)
	}
	work.SetStorageAccess("https://other.example", "https://foo.example", true)
	_ = p.Close()
	p2, err := Open(Options{Dir: dir, SaveDelay: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	w2, _ := p2.Containers().Open("work")
	if dec, _ := w2.StorageAccess("https://top.example", "https://tracker.example"); dec {
		t.Fatal("cleared grant written back to disk")
	}
	if dec, ok := w2.StorageAccess("https://other.example", "https://foo.example"); !dec || !ok {
		t.Fatal("the later grant was lost")
	}
}

// Storage Access grants are kept per schemeful site, an explicit per-site
// Block wins over a grant, and ClearSite revokes grants and HSTS.
func TestStorageAccessSchemefulAndClearSite(t *testing.T) {
	p := OpenInMemory()
	defer p.Close()
	_ = p.NewLoader()
	sso, top, httpTop := mustURL(t, "https://sso.example/"), mustURL(t, "https://top.example/"), mustURL(t, "http://top.example/")
	p.SetStorageAccess("https://top.example", "https://sso.example", true)
	if m := p.Cookies().ThirdPartyMode(sso, top); m != netload.ThirdPartyCookiesAllow {
		t.Fatalf("grant on https: %v", m)
	}
	if m := p.Cookies().ThirdPartyMode(sso, httpTop); m == netload.ThirdPartyCookiesAllow {
		t.Fatal("an https grant applied under the http site")
	}
	if dec, _ := p.StorageAccess("http://top.example", "https://sso.example"); dec {
		t.Fatal("an https decision answers for http")
	}
	_ = p.Prefs().SetSite("top.example", SiteSettings{ThirdPartyCookies: ToggleBlock})
	if m := p.Cookies().ThirdPartyMode(sso, top); m != netload.ThirdPartyCookiesBlock {
		t.Fatalf("per-site Block with a grant: %v", m)
	}
	_ = p.Prefs().SetSite("top.example", SiteSettings{})
	_ = p.Prefs().Update(func(pr *Prefs) { pr.ThirdPartyCookies = CookiesBlock })
	if m := p.Cookies().ThirdPartyMode(sso, top); m != netload.ThirdPartyCookiesAllow {
		t.Fatalf("global Block: the grant should still apply, got %v", m)
	}
	p.HSTS().ProcessHeader(mustURL(t, "https://sub.sso.example/"), []string{"max-age=31536000"})
	p.HSTS().ProcessHeader(mustURL(t, "https://keep.example/"), []string{"max-age=31536000"})
	p.ClearSite("sso.example")
	if dec, _ := p.StorageAccess("https://top.example", "https://sso.example"); dec {
		t.Fatal("ClearSite of the embedded site kept the grant")
	}
	if p.HSTS().ShouldUpgrade("sub.sso.example") || !p.HSTS().ShouldUpgrade("keep.example") {
		t.Fatal("ClearSite: HSTS of the site kept or another site's removed")
	}
	p.SetStorageAccess("https://top.example", "https://sso.example", true)
	p.ClearSite("top.example")
	if dec, _ := p.StorageAccess("https://top.example", "https://sso.example"); dec {
		t.Fatal("ClearSite of the top-level site kept the grant")
	}
}

// Removing a container drops its subscriptions to the root prefs.
func TestContainerRemoveDetachesPrefs(t *testing.T) {
	root := OpenInMemory()
	defer root.Close()
	count := func() int {
		root.prefs.subMu.Lock()
		defer root.prefs.subMu.Unlock()
		return len(root.prefs.subs)
	}
	before := count()
	c, err := root.Containers().Create("Ephemeral", "red")
	if err != nil {
		t.Fatal(err)
	}
	cp, err := root.Containers().Open(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	_ = cp.NewLoader()
	if err := root.Containers().Remove(c.ID); err != nil {
		t.Fatal(err)
	}
	if after := count(); after > before {
		t.Fatalf("subscriptions %d -> %d after Remove", before, after)
	}
}

// navigator.storage.estimate() in a private profile reports the quota a
// persistent profile reports on a common disk, not a private-only value.
func TestPrivateQuotaNotDistinctive(t *testing.T) {
	p := OpenPrivate(DefaultPrefs(), nil)
	defer p.Close()
	b := p.StorageBucket(StorageKey{"https://a.com", "https://a.com"})
	if b == nil {
		t.Fatal("no bucket")
	}
	if _, q := b.Estimate(); q != MaxBucketQuota {
		t.Fatalf("private quota %d, want %d", q, MaxBucketQuota)
	}
}
