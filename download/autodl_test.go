package download

import (
	"net/http/httptest"
	"testing"
	"time"

	"browser/profile"
)

// asker records automatic-download prompts and answers them.
type asker struct {
	asked chan string
	tabs  chan any
	allow bool
	user  bool
}

func newAsker(allow, user bool) *asker {
	return &asker{asked: make(chan string, 8), tabs: make(chan any, 8), allow: allow, user: user}
}

func (a *asker) ask(tab any, origin string, decide func(allow, user bool)) {
	a.asked <- origin
	a.tabs <- tab
	go decide(a.allow, a.user)
}

func (a *asker) wantAsked(t *testing.T, origin string) {
	t.Helper()
	select {
	case o := <-a.asked:
		<-a.tabs
		if o != origin {
			t.Fatalf("asked for %q, want %q", o, origin)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("not asked for %s", origin)
	}
}

func (a *asker) wantNotAsked(t *testing.T) {
	t.Helper()
	select {
	case o := <-a.asked:
		<-a.tabs
		t.Fatalf("asked for %q", o)
	default:
	}
}

func TestAutoDownloadNoFreeDownload(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(100)})
	defer srv.Close()
	a := newAsker(false, true)
	m, _ := newTestManager(t, dir, func(c *Config) { c.AskTabPermission = a.ask })
	tab := new(int)
	page := mustParse(t, "https://site.example/page")
	req := func(act time.Time) Request {
		return Request{URL: mustParse(t, srv.URL), Initiator: page, Tab: tab, Activation: act}
	}
	// the first page-initiated download without a gesture asks (no free one)
	m.Start(req(time.Time{}))
	select {
	case o := <-a.asked:
		if o != "https://site.example" {
			t.Errorf("asked for %q", o)
		}
		if tb := <-a.tabs; tb != tab {
			t.Errorf("prompt for tab %v, want %v", tb, tab)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first download without a gesture did not ask")
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(m.List()) != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := len(m.List()); n != 0 {
		t.Errorf("refused download listed (%d items)", n)
	}

	// a gesture allows one download, without asking
	tab2 := new(int)
	page2 := mustParse(t, "https://other.example/")
	act := time.Now()
	r2 := Request{URL: mustParse(t, srv.URL), Initiator: page2, Tab: tab2, Activation: act}
	if err := m.Start(r2); err != nil {
		t.Fatal(err)
	}
	if it := waitItem(t, m, lastID(m), finished); it.State != StateComplete {
		t.Fatalf("download after a gesture: %+v", it)
	}
	a.wantNotAsked(t)
	// a new gesture: one more
	r2.Activation = act.Add(time.Second)
	m.Start(r2)
	if it := waitItem(t, m, lastID(m), finished); it.State != StateComplete {
		t.Fatalf("download after a new gesture: %+v", it)
	}
	a.wantNotAsked(t)
	// the same gesture again: asks
	m.Start(r2)
	a.wantAsked(t, "https://other.example")

	// browser-initiated downloads never ask
	if err := m.Start(Request{URL: mustParse(t, srv.URL), Initiator: page, Tab: tab, UserInitiated: true}); err != nil {
		t.Fatal(err)
	}
	waitItem(t, m, lastID(m), finished)
	a.wantNotAsked(t)
}

func TestAutoDownloadOneFreeSetting(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(100)})
	defer srv.Close()
	store := profile.NewMemoryPrefs(profile.DefaultPrefs())
	if OneFreeDownload(store) {
		t.Fatal("one free download on by default")
	}
	if err := SetOneFreeDownload(store, true); err != nil {
		t.Fatal(err)
	}
	a := newAsker(false, true)
	m, _ := newTestManager(t, dir, func(c *Config) {
		c.AskTabPermission = a.ask
		c.Permissions = store
		c.OneFreeDownload = func() bool { return OneFreeDownload(store) }
	})
	tab := new(int)
	req := Request{URL: mustParse(t, srv.URL), Initiator: mustParse(t, "https://site.example/"), Tab: tab}
	m.Start(req) // the free one
	if it := waitItem(t, m, lastID(m), finished); it.State != StateComplete {
		t.Fatalf("free download: %+v", it)
	}
	a.wantNotAsked(t)
	m.Start(req) // then asks (and the Block is stored)
	a.wantAsked(t, "https://site.example")
	waitDecision(t, store, "https://site.example", profile.ToggleBlock)

	// a site set to Allow downloads without asking, also with the
	// setting off
	_ = SetOneFreeDownload(store, false)
	_ = SetAutoDownloadDecision(store, "https://multi.example", profile.ToggleAllow)
	r := Request{URL: mustParse(t, srv.URL), Initiator: mustParse(t, "https://multi.example/x"), Tab: new(int)}
	for range 3 {
		if err := m.Start(r); err != nil {
			t.Fatal(err)
		}
		if it := waitItem(t, m, lastID(m), finished); it.State != StateComplete {
			t.Fatalf("allowed site: %+v", it)
		}
	}
	a.wantNotAsked(t)
}

func waitEmpty(t *testing.T, m *Manager) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(m.List()) != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := len(m.List()); n != 0 {
		t.Fatalf("%d downloads listed", n)
	}
}

func waitDecision(t *testing.T, ps *profile.PrefStore, origin string, want profile.Toggle) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for AutoDownloadDecision(ps, origin) != want && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := AutoDownloadDecision(ps, origin); got != want {
		t.Fatalf("%s: decision %q, want %q", origin, got, want)
	}
}

func TestAutoDownloadPersistsPerSite(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(100)})
	defer srv.Close()
	store := profile.NewMemoryPrefs(profile.DefaultPrefs())
	allowA := newAsker(true, true)
	m1 := NewManager(Config{Loader: testLoader(), Dir: func() string { return dir }, MarkFromWeb: (&marks{}).mark,
		Space: func(string) (int64, bool) { return 1 << 40, true }, AskTabPermission: allowA.ask, Permissions: store})
	reqA := Request{URL: mustParse(t, srv.URL), Initiator: mustParse(t, "https://a.example/"), Tab: new(int)}
	m1.Start(reqA)
	allowA.wantAsked(t, "https://a.example")
	if it := waitItem(t, m1, lastID(m1), finished); it.State != StateComplete {
		t.Fatalf("allowed download: %+v", it)
	}
	allowA.allow = false // (the asker's goroutines have finished: wantAsked)
	reqB := Request{URL: mustParse(t, srv.URL), Initiator: mustParse(t, "https://b.example/"), Tab: new(int)}
	m1.Start(reqB)
	allowA.wantAsked(t, "https://b.example")
	waitDecision(t, store, "https://b.example", profile.ToggleBlock)
	waitDecision(t, store, "https://a.example", profile.ToggleAllow)
	m1.Close()

	// a new manager over the same profile (a restart): no prompt
	a2 := newAsker(false, true)
	m2, _ := newTestManager(t, dir, func(c *Config) { c.AskTabPermission = a2.ask; c.Permissions = store })
	reqA.Tab, reqB.Tab = new(int), new(int)
	if err := m2.Start(reqA); err != nil {
		t.Fatal(err)
	}
	if it := waitItem(t, m2, lastID(m2), finished); it.State != StateComplete {
		t.Fatalf("remembered Allow: %+v", it)
	}
	if err := m2.Start(reqB); err == nil {
		t.Error("remembered Block started a download")
	}
	// Block wins over a gesture
	reqB.Activation = time.Now()
	if err := m2.Start(reqB); err == nil {
		t.Error("blocked site downloaded after a gesture")
	}
	a2.wantNotAsked(t)
	if allow, ok := m2.SiteDecision("https://b.example"); allow || !ok {
		t.Errorf("SiteDecision(b) = %v, %v", allow, ok)
	}
	sites := AutoDownloadSites(store)
	if len(sites) != 2 || sites[0].Origin != "https://a.example" || sites[0].Value != profile.ToggleAllow ||
		sites[1].Origin != "https://b.example" || sites[1].Value != profile.ToggleBlock {
		t.Errorf("sites: %+v", sites)
	}
	// Reset (Ask): asks again
	if err := SetAutoDownloadDecision(store, "https://a.example/", profile.ToggleDefault); err != nil {
		t.Fatal(err)
	}
	reqA.Tab = new(int)
	m2.Start(reqA)
	a2.wantAsked(t, "https://a.example")
}

func TestAutoDownloadPrivateForgets(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(100)})
	defer srv.Close()
	regular := profile.NewMemoryPrefs(profile.DefaultPrefs())
	session := func() (*Manager, *asker) {
		a := newAsker(true, true)
		m, _ := newTestManager(t, dir, func(c *Config) {
			c.AskTabPermission = a.ask
			c.Private = true
			c.Permissions = profile.NewMemoryPrefs(profile.DefaultPrefs()) // a private profile's prefs
		})
		return m, a
	}
	req := Request{URL: mustParse(t, srv.URL), Initiator: mustParse(t, "https://p.example/"), Tab: new(int)}
	m1, a1 := session()
	m1.Start(req)
	a1.wantAsked(t, "https://p.example")
	waitItem(t, m1, lastID(m1), finished)
	req.Tab = new(int)
	m1.Start(req) // remembered within the private session
	waitItem(t, m1, lastID(m1), finished)
	a1.wantNotAsked(t)
	m1.Close()

	m2, a2 := session() // a new private session asks again
	req.Tab = new(int)
	m2.Start(req)
	a2.wantAsked(t, "https://p.example")
	if v := AutoDownloadDecision(regular, "https://p.example"); v != profile.ToggleDefault {
		t.Errorf("private answer reached the regular profile: %q", v)
	}
}

func TestAutoDownloadRefusalWithoutUserIsNotKept(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(100)})
	defer srv.Close()
	store := profile.NewMemoryPrefs(profile.DefaultPrefs())
	a := newAsker(false, false) // e.g. the tab closed before the user answered
	m, _ := newTestManager(t, dir, func(c *Config) { c.AskTabPermission = a.ask; c.Permissions = store })
	req := Request{URL: mustParse(t, srv.URL), Initiator: mustParse(t, "https://s.example/"), Tab: new(int)}
	m.Start(req)
	a.wantAsked(t, "https://s.example")
	waitEmpty(t, m)
	m.Start(req)
	a.wantAsked(t, "https://s.example") // asked again: nothing was remembered
	waitEmpty(t, m)
	if v := AutoDownloadDecision(store, "https://s.example"); v != profile.ToggleDefault {
		t.Errorf("refusal without the user stored %q", v)
	}
	// no prompt hook at all: refused, never remembered
	m2, _ := newTestManager(t, dir, func(c *Config) { c.Permissions = store })
	m2.Start(req)
	if v := AutoDownloadDecision(store, "https://s.example"); v != profile.ToggleDefault {
		t.Errorf("missing UI stored %q", v)
	}
}

func TestAutoDownloadContainerStore(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(&fileServer{data: payload(100)})
	defer srv.Close()
	main := profile.NewMemoryPrefs(profile.DefaultPrefs())
	ctr := profile.NewMemoryPrefs(profile.DefaultPrefs())
	a := newAsker(true, true)
	m, _ := newTestManager(t, dir, func(c *Config) { c.AskTabPermission = a.ask; c.Permissions = main })
	req := Request{URL: mustParse(t, srv.URL), Initiator: mustParse(t, "https://c.example/"), Tab: new(int), Permissions: ctr}
	m.Start(req)
	a.wantAsked(t, "https://c.example")
	waitDecision(t, ctr, "https://c.example", profile.ToggleAllow)
	if v := AutoDownloadDecision(main, "https://c.example"); v != profile.ToggleDefault {
		t.Errorf("container answer reached the profile: %q", v)
	}
}

func TestAutoDownloadSitePrefsInvalid(t *testing.T) {
	store := profile.NewMemoryPrefs(profile.DefaultPrefs())
	for _, o := range []string{"", "data:text/plain,x", "about:blank", "file:///etc", "javascript:1"} {
		if SetAutoDownloadDecision(store, o, profile.ToggleAllow) == nil {
			t.Errorf("%q accepted", o)
		}
	}
	_ = store.SetExtra(autoDLKey, []byte(`{"origins":{"https://ok.example":{"v":"allow"},"bad":{"v":"allow"},"https://x.example/path":{"v":"block"},"https://y.example":{"v":"maybe"}}}`))
	if s := AutoDownloadSites(store); len(s) != 1 || s[0].Origin != "https://ok.example" {
		t.Errorf("sites: %+v", s)
	}
	if len(AutoDownloadSites(nil)) != 0 || AutoDownloadDecision(nil, "https://ok.example") != "" || OneFreeDownload(nil) {
		t.Error("nil store")
	}
}
