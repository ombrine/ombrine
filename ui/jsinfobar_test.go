package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/profile"
)

// The "This page needs JavaScript" bar (jsinfobar.go): shown for an
// empty application shell whose scripts are blocked, never for a page
// with content; its buttons allow scripts for the tab or for the site
// through the JavaScript button's tier model.

func jsBarServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(`document.title = "RAN"; document.getElementById("root").textContent = "app"`))
			return
		case "/doc":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><title>doc</title><body><h1>Article</h1><p>` +
				strings.Repeat("Server-rendered words for people without scripts. ", 20) + `</p><script src="/app.js"></script>`))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><title>shell</title><body style="margin:0;background:#fafafa">` +
			`<noscript>You need to enable JavaScript to run this app.</noscript><div id="root"></div><script src="/app.js"></script>`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func jsBarClick(t *testing.T, b *Browser, win *fancyWindow, which string) {
	t.Helper()
	if which != "close" { // the allow buttons' input delay
		waitUntil(t, "bar input delay", func() (ok bool) { onUI(t, b, func() { ok = !b.jsBarEarly() }); return })
	}
	var x, y int
	onUI(t, b, func() {
		r, ok := b.jsBarRect()
		if !ok {
			t.Fatal("bar not shown")
		}
		_, always, once, closeR := b.jsBarParts(b.painter(nil), r)
		switch which {
		case "always":
			x, y = centerOf(always, b.scale)
		case "once":
			x, y = centerOf(once, b.scale)
		default:
			x, y = centerOf(closeR, b.scale)
		}
	})
	click(win, x, y)
}

func jsBarShownNow(t *testing.T, b *Browser) (shown bool) {
	onUI(t, b, func() { shown = b.jsBarShown() })
	return
}

func TestJSBarJustThisTime(t *testing.T) {
	srv := jsBarServer(t)
	prof := guiProfile()
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	defer quitUI(t, win, done)
	waitUntil(t, "shell page", func() bool { return strings.HasPrefix(win.Title(), "shell") })
	onUI(t, b, func() { b.jsHintDone() })
	waitUntil(t, "bar", func() bool { return jsBarShownNow(t, b) })
	onUI(t, b, func() {
		if a, o := b.jsBarLabels(); a != "Allow for this site" || o != "Just this time" {
			t.Errorf("labels %q %q", a, o)
		}
		found := false
		nodes, _ := b.buildChrome()
		for _, n := range nodes {
			if n.ID == axJSBar && n.Name == "127.0.0.1 needs JavaScript to show this page" {
				found = true
			}
		}
		if !found {
			t.Error("bar missing from the accessibility tree")
		}
	})
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "jsbar-shell.png")

	jsBarClick(t, b, win, "once")
	waitUntil(t, "scripts ran", func() bool { return strings.HasPrefix(win.Title(), "RAN") })
	waitUntil(t, "bar gone", func() bool { return !jsBarShownNow(t, b) })
	v := jsState(t, b)
	if v.tier != profile.JSAllowed || !v.temp {
		t.Errorf("after Just this time: %+v", v)
	}
	if ss, ok := prof.Prefs().Site("127.0.0.1"); ok && ss.JavaScript != profile.ToggleDefault {
		t.Errorf("Just this time wrote the profile: %+v", ss)
	}
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "jsbar-allowed.png")
}

func TestJSBarAllowForSite(t *testing.T) {
	srv := jsBarServer(t)
	prof := guiProfile()
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/doc", Profile: prof, Scripting: true, Quiet: true})
	defer quitUI(t, win, done)
	waitUntil(t, "doc page", func() bool { return strings.HasPrefix(win.Title(), "doc") })
	waitUntil(t, "blocked count", func() bool { return jsState(t, b).scripts == 1 })
	time.Sleep(200 * time.Millisecond)
	if jsBarShownNow(t, b) {
		t.Fatal("bar shown for a page with content")
	}
	onUI(t, b, func() { b.jsHintDone(); b.navigateInput(b.cur(), srv.URL+"/") })
	waitUntil(t, "bar", func() bool { return jsBarShownNow(t, b) })

	// closing hides it for this page only
	jsBarClick(t, b, win, "close")
	waitUntil(t, "closed", func() bool { return !jsBarShownNow(t, b) })
	onUI(t, b, func() { b.navigateInput(b.cur(), srv.URL+"/doc") })
	waitUntil(t, "doc page", func() bool { return strings.HasPrefix(win.Title(), "doc") })
	onUI(t, b, func() { b.navigateInput(b.cur(), srv.URL+"/other") })
	waitUntil(t, "bar on another shell page", func() bool { return jsBarShownNow(t, b) })

	jsBarClick(t, b, win, "always")
	waitUntil(t, "scripts ran", func() bool { return strings.HasPrefix(win.Title(), "RAN") })
	if ss, ok := prof.Prefs().Site("127.0.0.1"); !ok || ss.JavaScript != profile.ToggleAllow {
		t.Errorf("site not remembered: %+v", ss)
	}
	if v := jsState(t, b); v.temp || v.tier != profile.JSAllowed {
		t.Errorf("after Allow for this site: %+v", v)
	}
}

func TestJSBarPrivate(t *testing.T) {
	srv := jsBarServer(t)
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: guiProfile(), Private: true, Scripting: true, Quiet: true})
	defer quitUI(t, win, done)
	waitUntil(t, "bar", func() bool { return jsBarShownNow(t, b) })
	onUI(t, b, func() {
		if a, o := b.jsBarLabels(); a != "Allow in this tab" || o != "" {
			t.Errorf("private labels %q %q", a, o)
		}
	})
}

func TestJSBarSettingOff(t *testing.T) {
	srv := jsBarServer(t)
	prof := guiProfile()
	if err := engine.WriteJSOffPrefs(prof.Prefs(), engine.JSOffPrefs{LazyImages: true}); err != nil {
		t.Fatal(err)
	}
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	defer quitUI(t, win, done)
	waitUntil(t, "shell page", func() bool { return strings.HasPrefix(win.Title(), "shell") })
	waitUntil(t, "blocked count", func() bool { return jsState(t, b).scripts == 1 })
	onUI(t, b, func() { b.jsHintDone() })
	time.Sleep(300 * time.Millisecond)
	if jsBarShownNow(t, b) {
		t.Error("bar shown with the setting off")
	}
	saveShot(t, win, "jsbar-before.png")
}

// TestJSBarInputDelayAndDismissal: the allow buttons ignore input for
// permInputDelay after the bar shows up (a click aimed at the page as a
// late load brings the bar must not allow scripts), the bar names the
// site, and a closed bar stays closed when the page changes its fragment
// or reloads (<meta http-equiv=refresh> works without scripts).
func TestJSBarInputDelayAndDismissal(t *testing.T) {
	srv := jsBarServer(t)
	prof := guiProfile()
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	defer quitUI(t, win, done)
	waitUntil(t, "shell page", func() bool { return strings.HasPrefix(win.Title(), "shell") })
	onUI(t, b, func() { b.jsHintDone() })
	waitUntil(t, "bar", func() bool { return jsBarShownNow(t, b) })
	waitUntil(t, "bar painted", func() (ok bool) { onUI(t, b, func() { ok = !b.jsbar.shown.IsZero() }); return })

	// just shown: a click on "Allow for this site" does nothing
	var x, y int
	onUI(t, b, func() {
		if m := b.jsBarMessage(); !strings.HasPrefix(m, "127.0.0.1 ") {
			t.Errorf("message %q does not name the site", m)
		}
		b.jsbar.shown = time.Now()
		r, _ := b.jsBarRect()
		_, always, _, _ := b.jsBarParts(b.painter(nil), r)
		x, y = centerOf(always, b.scale)
	})
	click(win, x, y)
	onUI(t, b, func() {
		b.jsbar.shown = time.Now()
		b.jsBarAction("always") // keyboard / accessibility activation
		b.jsBarAction("once")
	})
	time.Sleep(200 * time.Millisecond)
	if ss, ok := prof.Prefs().Site("127.0.0.1"); ok && ss.JavaScript != profile.ToggleDefault {
		t.Fatalf("an early click allowed JavaScript: %+v", ss)
	}
	if v := jsState(t, b); v.tier != profile.JSBlocked {
		t.Fatalf("an early click changed the tier: %+v", v)
	}

	// closed: a fragment change and a reload keep it closed
	jsBarClick(t, b, win, "close")
	waitUntil(t, "closed", func() bool { return !jsBarShownNow(t, b) })
	onUI(t, b, func() { b.navigateInput(b.cur(), srv.URL+"/#reopen") })
	waitUntil(t, "fragment", func() (ok bool) { onUI(t, b, func() { ok = strings.HasSuffix(b.cur().url, "#reopen") }); return })
	time.Sleep(200 * time.Millisecond)
	if jsBarShownNow(t, b) {
		t.Error("closed bar reopened after a fragment change")
	}
	onUI(t, b, func() { b.userAction(b.cur()).Reload() })
	time.Sleep(500 * time.Millisecond)
	if jsBarShownNow(t, b) {
		t.Error("closed bar reopened after a reload")
	}
}
