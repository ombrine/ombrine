package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/engine"
	"browser/netload"
	"browser/profile"
)

// The site information popup's "Browser identity for this site" opens
// the identity popup; choosing a browser saves the site's identity and
// reloads the page with it, impossible systems are disabled, and "Use
// the default" forgets it.
func TestSiteInfoUAIdentity(t *testing.T) {
	if remoteTabsEnabled(false) {
		t.Skip("tab-process mode: a tab process's user agent is fixed at its start, so the identity change does not reach its reload")
	}
	var mu sync.Mutex
	var uas []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		uas = append(uas, r.Header.Get("User-Agent"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>UA app</title><body>ua</body>`))
	}))
	defer srv.Close()
	lastUA := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(uas) == 0 {
			return ""
		}
		return uas[len(uas)-1]
	}
	win := newFancy(900, 700, 1)
	prof := profile.OpenInMemory()
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	defer quitUI(t, win, done)
	waitUntil(t, "page loaded", func() bool { return strings.HasPrefix(win.Title(), "UA app") })
	find := func(items []popItem, id string) (popItem, bool) {
		for _, it := range items {
			if it.id == id {
				return it, true
			}
		}
		return popItem{}, false
	}
	onUI(t, b, func() {
		b.openPopup(popupSiteInfo, false)
		it, ok := find(b.popupItems(), "uaid")
		if !ok {
			t.Fatal("no identity row in the site information popup")
		}
		it.act()
		if b.pop.kind != popupUAIdentity {
			t.Fatalf("popup %d, want the identity popup", b.pop.kind)
		}
		items := b.popupItems()
		if d, ok := find(items, "uaid-default"); !ok || !d.on {
			t.Errorf("default not checked: %+v", d)
		}
		ff, ok := find(items, "uaid-b-firefox")
		if !ok {
			t.Fatal("no Firefox row")
		}
		ff.act()
		// Firefox chosen: the popup stays, the systems are enabled
		// (iOS too: every browser exists there), the tools disable them
		items = b.popupItems()
		if f, _ := find(items, "uaid-b-firefox"); !f.on {
			t.Error("Firefox not checked after choosing it")
		}
		if ios, _ := find(items, "uaid-o-ios"); ios.disabled {
			t.Error("Firefox on iOS disabled")
		}
	})
	id, ok := engine.UAIdentitySite(prof.Prefs(), "127.0.0.1")
	if !ok || id.Browser != netload.UABrowserFirefox {
		t.Fatalf("stored identity %v %v", id, ok)
	}
	want := id.Resolve(false).UA
	waitUntil(t, "reload with the Firefox UA", func() bool { return lastUA() == want })
	onUI(t, b, func() {
		items := b.popupItems()
		c, _ := find(items, "uaid-b-curl")
		c.act()
		items = b.popupItems()
		for _, it := range items {
			if strings.HasPrefix(it.id, "uaid-o-") && !it.disabled {
				t.Errorf("%s enabled for curl", it.id)
			}
		}
	})
	waitUntil(t, "reload with curl", func() bool { return strings.HasPrefix(lastUA(), "curl/") })
	onUI(t, b, func() {
		d, _ := find(b.popupItems(), "uaid-default")
		d.act()
	})
	if _, ok := engine.UAIdentitySite(prof.Prefs(), "127.0.0.1"); ok {
		t.Error("identity kept after Use the default")
	}
	waitUntil(t, "reload with the default", func() bool { return lastUA() == netload.DefaultUserAgent })
	time.Sleep(50 * time.Millisecond)
}
