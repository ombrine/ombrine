package profile

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func prefURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestPrefsPersistence(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	ps := p.Prefs()
	if got := ps.Get(); !got.Equal(DefaultPrefs()) {
		t.Fatalf("new profile prefs = %+v", got)
	}
	var changes []PrefsChange
	cancel := ps.Subscribe(func(c PrefsChange) { changes = append(changes, c) })
	if err := ps.Update(func(p *Prefs) {
		p.JavaScript = false
		p.Theme = ThemeDark
		p.SearchEngine = "custom"
		p.CustomSearchURL = "https://s.example/?q=%s"
		p.BlockLists = []string{"easylist", "easylist", ""}
		p.DefaultZoom = 1.25
		p.StartupMode = StartupRestore
	}); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].Old.JavaScript != true || changes[0].New.JavaScript != false {
		t.Fatalf("changes = %+v", changes)
	}
	// no-op update: no notification
	ps.Update(func(p *Prefs) {})
	if len(changes) != 1 {
		t.Fatalf("no-op update notified")
	}
	if err := ps.SetSite("https://www.Example.com/path", SiteSettings{JavaScript: ToggleAllow, Zoom: 9}); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 2 || changes[1].Site != "example.com" {
		t.Fatalf("site change = %+v", changes)
	}
	cancel()
	ps.SetExtra("myfeature", json.RawMessage(`{"a":1}`))
	if len(changes) != 2 {
		t.Fatal("cancelled subscriber called")
	}
	p.Close()

	// unknown fields written by a newer version survive a save
	b, _ := os.ReadFile(filepath.Join(dir, "prefs.json"))
	var m map[string]any
	json.Unmarshal(b, &m)
	m["futureField"] = "keep me"
	b, _ = json.Marshal(m)
	os.WriteFile(filepath.Join(dir, "prefs.json"), b, 0o600)

	p2, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	got := p2.Prefs().Get()
	if got.JavaScript || got.Theme != ThemeDark || got.SearchEngine != "custom" || got.DefaultZoom != 1.25 ||
		got.StartupMode != StartupRestore || len(got.BlockLists) != 1 || got.BlockLists[0] != "easylist" {
		t.Fatalf("reloaded prefs = %+v", got)
	}
	ss, ok := p2.Prefs().Site("https://example.com")
	if !ok || ss.JavaScript != ToggleAllow || ss.Zoom != MaxZoom {
		t.Fatalf("site = %+v %v", ss, ok)
	}
	if string(p2.Prefs().Extra("myfeature")) != `{"a":1}` {
		t.Fatalf("extra = %s", p2.Prefs().Extra("myfeature"))
	}
	p2.Prefs().Update(func(p *Prefs) { p.GPC = !p.GPC }) // any change saves
	p2.Close()
	b, _ = os.ReadFile(filepath.Join(dir, "prefs.json"))
	if !strings.Contains(string(b), `"futureField": "keep me"`) {
		t.Fatalf("unknown field dropped: %s", b)
	}
}

func TestPrefsCopilotKey(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Prefs().Get().CopilotKey; got != "" {
		t.Fatalf("default CopilotKey = %q, want empty", got)
	}
	if err := p.Prefs().Update(func(pr *Prefs) { pr.CopilotKey = "find" }); err != nil {
		t.Fatal(err)
	}
	p.Close()

	p2, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	if got := p2.Prefs().Get().CopilotKey; got != "find" {
		t.Fatalf("reloaded CopilotKey = %q, want find", got)
	}
	// Invalid values are sanitized back to empty (default).
	for _, bad := range []string{"BAD", "has space", "../etc", strings.Repeat("a", 65), "a\x00b"} {
		if err := p2.Prefs().Update(func(pr *Prefs) { pr.CopilotKey = bad }); err != nil {
			t.Fatal(err)
		}
		if got := p2.Prefs().Get().CopilotKey; got != "" {
			t.Errorf("CopilotKey(%q) = %q, want sanitized empty", bad, got)
		}
	}
	if err := p2.Prefs().Update(func(pr *Prefs) { pr.CopilotKey = "new-tab" }); err != nil {
		t.Fatal(err)
	}
	if err := p2.Prefs().Reset(); err != nil {
		t.Fatal(err)
	}
	if got := p2.Prefs().Get().CopilotKey; got != "" {
		t.Fatalf("after Reset CopilotKey = %q, want empty", got)
	}
}

func TestPrefsCorruption(t *testing.T) {
	for name, content := range map[string]string{
		"garbage":   "\x00\xffnot json{{{",
		"array":     `[1,2,3]`,
		"null":      `null`,
		"truncated": `{"version":1,"javaScript":fal`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "prefs.json"), []byte(content), 0o600)
			p, err := Open(Options{Dir: dir, CacheBytes: -1})
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			if got := p.Prefs().Get(); !got.Equal(DefaultPrefs()) {
				t.Fatalf("prefs = %+v", got)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, "prefs.json.bad")); string(b) != content {
				t.Fatalf("corrupt file not kept: %q", b)
			}
			// still writable
			if err := p.Prefs().Update(func(p *Prefs) { p.Images = false }); err != nil {
				t.Fatal(err)
			}
		})
	}
	// bad field values fall back per field
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "prefs.json"), []byte(`{"version":7,"javaScript":"yes","images":false,
		"theme":"neon","defaultZoom":-3,"thirdPartyCookies":"block","startupMode":7,"searchEngine":"evil",
		"blockLists":"x","sites":{"bad site":{"javaScript":"block"},"http://a.example.co.uk:8080":{"javaScript":"block","images":"maybe"},
		"https://b.example":{"zoom":"big"},"https://c.example":{}}}`), 0o600)
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	got := p.Prefs().Get()
	want := DefaultPrefs()
	want.Images = false
	want.ThirdPartyCookies = CookiesBlock
	if !got.Equal(want) {
		t.Fatalf("prefs = %+v\nwant  %+v", got, want)
	}
	sites := p.Prefs().Sites()
	if len(sites) != 1 || sites[0].Site != "example.co.uk" || sites[0].JavaScript != ToggleBlock || sites[0].Images != ToggleDefault {
		t.Fatalf("sites = %+v", sites)
	}
}

func TestPrefsTooLarge(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "prefs.json"), []byte(`{"x":"`+strings.Repeat("a", maxPrefsFile)+`"}`), 0o600)
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if !p.Prefs().Get().Equal(DefaultPrefs()) {
		t.Fatal("oversized file not ignored")
	}
}

func TestPrefsSiteOverridePrecedence(t *testing.T) {
	ps := NewMemoryPrefs(DefaultPrefs())
	u := prefURL(t, "https://news.example.com/a")
	if e := ps.For(u); !e.JavaScript || !e.Images || e.Site != "example.com" || e.Zoom != 1 {
		t.Fatalf("default effective = %+v", e)
	}
	ps.UpdateSite("example.com", func(s *SiteSettings) { s.JavaScript = ToggleBlock; s.Zoom = 1.5 })
	if e := ps.For(u); e.JavaScript || !e.Images || e.Zoom != 1.5 {
		t.Fatalf("site block = %+v", e)
	}
	// a site setting covers both schemes (Chromium's [*.]example.com)
	if e := ps.For(prefURL(t, "http://example.com/")); e.JavaScript {
		t.Fatalf("http site escaped the https override")
	}
	// global off, site allow
	ps.Update(func(p *Prefs) { p.JavaScript = false; p.Images = false })
	ps.UpdateSite("https://other.example", func(s *SiteSettings) { s.JavaScript = ToggleAllow })
	if e := ps.For(prefURL(t, "https://www.other.example/")); !e.JavaScript || e.Images {
		t.Fatalf("site allow = %+v", e)
	}
	if e := ps.For(prefURL(t, "https://third.example/")); e.JavaScript {
		t.Fatalf("global off ignored")
	}
	// non-http(s) URLs use the globals
	for _, s := range []string{"about:blank", "file:///tmp/x", "data:text/html,x"} {
		if e := ps.For(prefURL(t, s)); e.Site != "" || e.JavaScript {
			t.Fatalf("%s: %+v", s, e)
		}
	}
	if ps.SetSite("javascript:alert(1)", SiteSettings{JavaScript: ToggleAllow}) == nil {
		t.Fatal("javascript: site accepted")
	}
	// zero value removes
	ps.SetSite("example.com", SiteSettings{})
	if _, ok := ps.Site("https://example.com"); ok {
		t.Fatal("zero settings not removed")
	}
}

func TestPrefsSiteLimit(t *testing.T) {
	ps := NewMemoryPrefs(DefaultPrefs())
	for i := 0; i < MaxSiteOverrides; i++ {
		if err := ps.SetSite("https://s"+itoa(i)+".example", SiteSettings{Images: ToggleBlock}); err != nil {
			t.Fatal(i, err)
		}
	}
	if err := ps.SetSite("https://one-more.example", SiteSettings{Images: ToggleBlock}); err != ErrTooManySites {
		t.Fatalf("err = %v", err)
	}
	// updating an existing one still works
	if err := ps.SetSite("https://s1.example", SiteSettings{Images: ToggleAllow}); err != nil {
		t.Fatal(err)
	}
}

func itoa(i int) string {
	b := []byte{}
	for {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
		if i == 0 {
			return string(b)
		}
	}
}

func TestPrefsPrivateNoDisk(t *testing.T) {
	p := OpenInMemoryWithPrefs(Prefs{Theme: ThemeDark, SearchEngine: "google"}, []SiteEntry{{Site: "https://a.example", SiteSettings: SiteSettings{JavaScript: ToggleBlock}}})
	got := p.Prefs().Get()
	if got.Theme != ThemeDark || got.SearchEngine != "google" || got.StartupMode != StartupHome || got.DefaultZoom != 1 {
		t.Fatalf("private prefs = %+v", got)
	}
	if e := p.Prefs().For(prefURL(t, "https://a.example/")); e.JavaScript {
		t.Fatal("site setting not copied")
	}
	if err := p.Prefs().Update(func(p *Prefs) { p.GPC = true }); err != nil {
		t.Fatal(err)
	}
	if p.SaveSession(Session{Tabs: []SessionTab{{URL: "https://x.example/"}}}) != nil || len(p.LoadSession().Tabs) != 0 {
		t.Fatal("private session saved")
	}
}

func TestPrefsConcurrent(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	ps := p.Prefs()
	ps.Subscribe(func(c PrefsChange) { _ = ps.Get() })
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				ps.Update(func(p *Prefs) { p.DefaultZoom = float64(1 + (i+j)%3) })
				ps.SetSite("https://c"+itoa(i)+".example", SiteSettings{Zoom: float64(1 + j%2)})
				_ = ps.For(prefURL(t, "https://c1.example/"))
			}
		}(i)
	}
	wg.Wait()
	want := ps.Get()
	p.Close()
	got, sites := ReadPrefs(dir)
	if !got.Equal(want) || len(sites) != 8 {
		t.Fatalf("file has %+v (%d sites), memory %+v", got, len(sites), want)
	}
}

func TestSearchURL(t *testing.T) {
	p := DefaultPrefs()
	if SearchURL(p, "a b") != "" {
		t.Fatal("internal engine should return empty")
	}
	p.SearchEngine = "duckduckgo"
	if got := SearchURL(p, "a b&c"); got != "https://duckduckgo.com/?q=a+b%26c" {
		t.Fatal(got)
	}
	p.SearchEngine, p.CustomSearchURL = "custom", "https://s.example/find?x=1&q=%s"
	if got := SearchURL(p, "ü"); got != "https://s.example/find?x=1&q=%C3%BC" {
		t.Fatal(got)
	}
	for _, bad := range []string{"javascript:alert('%s')", "https://s.example/", "file:///%s", "https://user@x.example/%s"} {
		if ValidSearchTemplate(bad) {
			t.Errorf("template %q accepted", bad)
		}
		p.CustomSearchURL = bad
		if SearchURL(p, "x") != "" {
			t.Errorf("bad template %q used", bad)
		}
	}
}

func TestSessionRoundTrip(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if s := p.LoadSession(); len(s.Tabs) != 0 {
		t.Fatal("fresh profile has a session")
	}
	err = p.SaveSession(Session{Active: 2, Tabs: []SessionTab{
		{URL: "https://a.example/", Title: "A"},
		{URL: "javascript:alert(1)"},
		{URL: "https://b.example/", Title: strings.Repeat("t", 5000)},
		{URL: "data:text/html,x"},
		{URL: "about:settings"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	s := p.LoadSession()
	if len(s.Tabs) != 3 || s.Tabs[0].URL != "https://a.example/" || s.Tabs[1].URL != "https://b.example/" ||
		len(s.Tabs[1].Title) != maxSessionTitle || s.Tabs[2].URL != "about:settings" || s.Active != 1 {
		t.Fatalf("session = %+v", s)
	}
	os.WriteFile(filepath.Join(dir, "session.json"), []byte("{garbage"), 0o600)
	if s := p.LoadSession(); len(s.Tabs) != 0 {
		t.Fatal("corrupt session not ignored")
	}
}

// A site cannot step out of (or into) a per-site setting by respelling
// its host: trailing dot, other scheme, IPv4-mapped IPv6, IDNA, case,
// userinfo, port (fable-sec2 IP-2).
func TestSiteKeyCanonical(t *testing.T) {
	ps := NewMemoryPrefs(DefaultPrefs())
	for _, s := range []string{"https://example.com", "http://127.0.0.1", "localhost", "bücher.de", "[*.]blocked.test", "http://[::1]"} {
		if err := ps.SetSite(s, SiteSettings{JavaScript: ToggleBlock}); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	blocked := []string{
		"https://example.com/", "http://example.com/", "https://example.com./", "https://www.example.com./x",
		"https://EXAMPLE.com:8443/", "https://user:pw@example.com/", "http://example.com../",
		"http://127.0.0.1:8080/", "http://127.0.0.1./", "http://[::ffff:127.0.0.1]/", "http://[::ffff:7f00:1]:81/",
		"https://localhost./", "http://localhost/",
		"https://xn--bcher-kva.de/", "https://www.bücher.de/", "https://BÜCHER.de./",
		"https://a.blocked.test/", "http://[0:0::1]/", "blob:https://www.example.com/0b9d",
	}
	for _, s := range blocked {
		u, err := url.Parse(s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		if e := ps.For(u); e.JavaScript {
			t.Errorf("%s: key %q escaped the block", s, e.Site)
		}
	}
	for _, s := range []string{"https://example.org/", "https://example.com.evil.net/", "http://127.0.0.2/", "http://[::ffff:127.0.0.2]/", "https://[::2]/"} {
		u, _ := url.Parse(s)
		if e := ps.For(u); !e.JavaScript {
			t.Errorf("%s: key %q picked up another site's block", s, e.Site)
		}
	}
	for in, want := range map[string]string{
		"Example.COM.": "example.com", "http://example.com": "example.com", "https://www.example.com/p?q": "example.com",
		"bücher.de": "xn--bcher-kva.de", "[::ffff:10.0.0.1]": "10.0.0.1", "192.168.1.1:8080": "192.168.1.1",
		"https://user@example.com": "", "ftp://example.com": "", "javascript:alert(1)": "", ".": "", "": "",
	} {
		if got := NormalizeSite(in); got != want {
			t.Errorf("NormalizeSite(%q) = %q, want %q", in, got, want)
		}
	}
}

// Older files keyed sites by scheme: on load the spellings merge into
// one key and the restrictive value wins.
func TestSiteKeyMigration(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "prefs.json"), []byte(`{"version":1,"sites":{
		"http://example.com":{"javaScript":"block"},"https://example.com":{"javaScript":"allow","images":"block","zoom":1.5},
		"https://cb.example":{"contentBlocking":"block"},"http://cb.example.":{"contentBlocking":"allow"}}}`), 0o600)
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	sites := p.Prefs().Sites()
	if len(sites) != 2 || sites[0].Site != "cb.example" || sites[0].ContentBlocking != ToggleAllow ||
		sites[1].Site != "example.com" || sites[1].JavaScript != ToggleBlock || sites[1].Images != ToggleBlock || sites[1].Zoom != 1.5 {
		t.Fatalf("sites = %+v", sites)
	}
}

func TestSmoothScrollPref(t *testing.T) {
	if DefaultPrefs().SmoothScroll {
		t.Fatal("DefaultPrefs().SmoothScroll = true, want false")
	}
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	ps := p.Prefs()
	if ps.Get().SmoothScroll {
		t.Fatal("new profile SmoothScroll = true, want false")
	}
	var gotChange PrefsChange
	var notified int
	ps.Subscribe(func(c PrefsChange) {
		notified++
		gotChange = c
	})
	if err := ps.Update(func(p *Prefs) { p.SmoothScroll = true }); err != nil {
		t.Fatal(err)
	}
	if notified != 1 || gotChange.Old.SmoothScroll || !gotChange.New.SmoothScroll {
		t.Fatalf("notify = %d, change = %+v", notified, gotChange)
	}
	p.Close()

	// Persists across reload.
	p2, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	if !p2.Prefs().Get().SmoothScroll {
		t.Fatal("reloaded SmoothScroll = false, want true")
	}
	// Reset restores default (false).
	if err := p2.Prefs().Reset(); err != nil {
		t.Fatal(err)
	}
	if p2.Prefs().Get().SmoothScroll {
		t.Fatal("after Reset SmoothScroll = true, want false")
	}
	p2.Close()

	// Invalid JSON type falls back to default (false).
	dir2 := t.TempDir()
	os.WriteFile(filepath.Join(dir2, "prefs.json"), []byte(`{"version":1,"smoothScroll":"yes"}`), 0o600)
	p3, err := Open(Options{Dir: dir2, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p3.Close()
	if p3.Prefs().Get().SmoothScroll {
		t.Fatal("corrupt smoothScroll field did not fall back to false")
	}
}
