package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"browser/engine"
	"browser/platform"
	"browser/profile"
)

// New private window (Ctrl+Shift+N, app menu): an in-memory profile of its
// own in the same process (cookies, history, loader), the private chrome
// with a "Private" label, the private new tab page; the last private
// window closing drops it all, and a later private window starts empty.
func TestPrivateWindow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/set" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "private", Path: "/", MaxAge: 3600})
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<title>Cookie page</title>cookies: " + r.Header.Get("Cookie")))
	}))
	defer srv.Close()
	prof := profile.OpenInMemory()
	h := startTabs(t, Config{Profile: prof}, true)
	srvURL, _ := url.Parse(srv.URL)

	// the app menu offers it with its shortcut
	var item *popItem
	h.on(func() {
		for _, it := range h.b.menuItems() {
			if it.id == "newprivate" {
				it := it
				item = &it
			}
		}
	})
	if item == nil || item.label != "New private window" || !strings.HasSuffix(item.hint, "Shift+N") && item.hint != "⇧⌘N" {
		t.Fatalf("menu item: %+v", item)
	}

	h.key("n", "n", platform.ModCtrl|platform.ModShift)
	var pw *Browser
	waitUntil(t, "private window", func() bool {
		for _, w := range h.b.app.windows() {
			if w != h.b {
				pw = w
			}
		}
		return pw != nil
	})
	var pprof *profile.Profile
	tabsOnUI(t, pw, func() {
		pprof = pw.prof
		if !pw.cfg.Private || pw.prof == prof || !pw.prof.Private() || !pw.prof.InMemory() || pw.loader == h.b.loader {
			t.Errorf("private window: private=%v own profile=%v loader shared=%v", pw.cfg.Private, pw.prof != prof, pw.loader == h.b.loader)
		}
		if pw.chromeTheme() != &themePrivate || !pw.privateLabelShown() || pw.privateLabelRect().Min.X < pw.addressRect().Max.X {
			t.Errorf("private chrome: theme %s label %v", pw.chromeTheme().Name, pw.privateLabelShown())
		}
	})
	if h.b.privateWindow() {
		t.Error("the regular window reports private")
	}
	// the private new tab page
	waitUntil(t, "private new tab page", func() bool {
		u := ""
		tabsOnUI(t, pw, func() { u = pw.cur().url })
		return u == newTabURL
	})
	var text string
	tabsOnUI(t, pw, func() {
		pw.cur().page.Do(t.Context(), func(d *engine.Doc) { text = d.Document().Body().TextContent() })
	})
	if !strings.Contains(text, "You're in a private window") {
		t.Errorf("private new tab page: %q", text)
	}

	// a site visited privately sets a cookie and makes a history entry
	// only in the private profile
	tabsOnUI(t, pw, func() { pw.navigateInput(pw.cur(), srv.URL+"/set") })
	waitUntil(t, "private page", func() bool {
		ti := ""
		tabsOnUI(t, pw, func() { ti = pw.cur().title })
		return ti == "Cookie page"
	})
	if len(pprof.Cookies().Cookies(srvURL)) != 1 || len(prof.Cookies().Cookies(srvURL)) != 0 {
		t.Errorf("cookies: private %d, regular %d", len(pprof.Cookies().Cookies(srvURL)), len(prof.Cookies().Cookies(srvURL)))
	}
	if pprof.History().Len() != 1 || prof.History().Len() != 0 {
		t.Errorf("history: private %d, regular %d", pprof.History().Len(), prof.History().Len())
	}
	waitUntil(t, "window title", func() bool {
		h.mu.Lock()
		w := h.wins[0]
		h.mu.Unlock()
		return strings.HasSuffix(w.Title(), "(Private)")
	})
	h.shot("private-window-main.png")

	// a second private window shares the private profile; Ctrl+N from a
	// private window opens a regular one
	var pw2, nw *Browser
	tabsOnUI(t, pw, func() { pw2, _ = pw.openPrivateWindow() })
	tabsOnUI(t, pw, func() { nw, _ = pw.openWindow(nil, nil) })
	if pw2 == nil || nw == nil {
		t.Fatal("windows did not open")
	}
	tabsOnUI(t, pw2, func() {
		if pw2.prof != pprof || !pw2.cfg.Private {
			t.Error("second private window has another profile")
		}
	})
	tabsOnUI(t, nw, func() {
		if nw.prof != prof || nw.cfg.Private {
			t.Error("Ctrl+N from a private window did not open a regular window")
		}
	})

	// closing the private windows drops the private profile
	pw.postUser(func() { pw.quit = true })
	pw2.postUser(func() { pw2.quit = true })
	waitUntil(t, "private windows closed", func() bool { return h.b.app.count() == 2 })
	h.b.app.mu.Lock()
	gone := h.b.app.priv == nil
	h.b.app.mu.Unlock()
	if !gone {
		t.Fatal("private profile kept after the last private window closed")
	}
	var pw3 *Browser
	h.on(func() { pw3, _ = h.b.openPrivateWindow() })
	if pw3 == nil {
		t.Fatal("third private window")
	}
	tabsOnUI(t, pw3, func() {
		if pw3.prof == pprof || pw3.prof.History().Len() != 0 || len(pw3.prof.Cookies().Cookies(srvURL)) != 0 {
			t.Error("a new private window sees the previous private session")
		}
	})
}
