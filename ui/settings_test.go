package ui

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/profile"
)

func titleServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<title>T%s</title><body>%s?%s", r.URL.Path, r.URL.Path, r.URL.RawQuery)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func tabURLs(h *uiHarness) (urls []string, active int) {
	h.call(func() {
		for _, t := range h.b.tabs {
			urls = append(urls, t.url)
		}
		active = h.b.active
	})
	return
}

func TestSessionRestore(t *testing.T) {
	srv := titleServer(t)
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	prof.Prefs().Update(func(p *profile.Prefs) { p.StartupMode = profile.StartupRestore })
	h := startUIWith(t, Config{Profile: prof, Home: srv.URL + "/a"})
	h.waitTitle("T/a")
	h.call(func() { h.b.newTab(srv.URL + "/b") })
	h.waitTitle("T/b")
	h.call(func() { h.b.newTab(srv.URL + "/c") })
	h.waitTitle("T/c")
	h.call(func() { h.b.switchTab(1) })
	h.quit()
	prof.Close()

	prof2, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer prof2.Close()
	s := prof2.LoadSession()
	if len(s.Tabs) != 3 || s.Active != 1 || s.Tabs[1].Title != "T/b" {
		t.Fatalf("saved session = %+v", s)
	}
	h2 := startUIWith(t, Config{Profile: prof2})
	waitUntil(t, "restored tabs", func() bool {
		urls, active := tabURLs(h2)
		return len(urls) == 3 && active == 1 && urls[0] == srv.URL+"/a" && urls[2] == srv.URL+"/c"
	})
	h2.waitTitle("T/b")
	h2.quit()

	// startup mode "blank" opens one blank tab
	prof2.Prefs().Update(func(p *profile.Prefs) { p.StartupMode = profile.StartupBlank })
	h3 := startUIWith(t, Config{Profile: prof2})
	if urls, _ := tabURLs(h3); len(urls) != 1 || strings.HasPrefix(urls[0], "http") {
		t.Fatalf("blank startup opened %v", urls)
	}
	h3.quit()
	// the blank session replaced the saved one
	if s := prof2.LoadSession(); len(s.Tabs) != 0 {
		t.Fatalf("session after blank start = %+v", s)
	}

	// startup mode "home" opens the home page
	prof2.Prefs().Update(func(p *profile.Prefs) { p.StartupMode = profile.StartupHome; p.HomePage = srv.URL + "/home" })
	h4 := startUIWith(t, Config{Profile: prof2})
	h4.waitTitle("T/home")
	h4.quit()
}

func TestPrivateProfileNoSession(t *testing.T) {
	srv := titleServer(t)
	prof := profile.OpenInMemory()
	prof.Prefs().Update(func(p *profile.Prefs) { p.StartupMode = profile.StartupRestore })
	h := startUIWith(t, Config{Profile: prof, Home: srv.URL + "/a"})
	h.waitTitle("T/a")
	h.quit()
	if s := prof.LoadSession(); len(s.Tabs) != 0 {
		t.Fatal("private profile kept a session")
	}
}

func TestSearchEngineSetting(t *testing.T) {
	srv := titleServer(t)
	prof := profile.OpenInMemory()
	prof.Prefs().Update(func(p *profile.Prefs) {
		p.SearchEngine, p.CustomSearchURL = "custom", srv.URL+"/find?q=%s"
	})
	h := startUIWith(t, Config{Profile: prof, Home: srv.URL + "/a"})
	h.waitTitle("T/a")
	h.typeURL("hello world")
	h.waitTitle("T/find")
	if urls, _ := tabURLs(h); !strings.HasSuffix(urls[0], "/find?q=hello+world") {
		t.Fatalf("search went to %v", urls)
	}
	// a change applies to the next search
	prof.Prefs().Update(func(p *profile.Prefs) { p.CustomSearchURL = srv.URL + "/other?x=%s" })
	h.typeURL("again please")
	h.waitTitle("T/other")
	// -search on the command line wins
	var u string
	h.call(func() { h.b.cfg.SearchURL = "https://fixed.example/?q="; u = h.b.searchFor("x") })
	if u != "https://fixed.example/?q=x" {
		t.Fatalf("explicit search URL: %q", u)
	}
}

func TestSiteZoomAndLiveSettings(t *testing.T) {
	srv := titleServer(t)
	prof := profile.OpenInMemory()
	h := startUIWith(t, Config{Profile: prof, Home: srv.URL + "/a"})
	h.waitTitle("T/a")
	h.key("=", "=", accelMod())
	site := profile.NormalizeSite(srv.URL)
	waitUntil(t, "site zoom stored", func() bool {
		ss, ok := prof.Prefs().Site(site)
		return ok && math.Abs(ss.Zoom-1.1) < 1e-9
	})
	// another tab of the same site opens at the site's zoom
	h.call(func() { h.b.newTab(srv.URL + "/b") })
	h.waitTitle("T/b")
	var z float64
	waitUntil(t, "zoom in second tab", func() bool {
		h.call(func() { z = h.b.cur().zoom / h.b.cfg.DPR })
		return math.Abs(z-1.1) < 1e-9
	})
	// reset: back to the default, the site entry is removed
	h.key("0", "0", accelMod())
	waitUntil(t, "site zoom removed", func() bool { _, ok := prof.Prefs().Site(site); return !ok })
	waitUntil(t, "first tab follows", func() bool {
		h.call(func() { z = h.b.tabs[0].zoom / h.b.cfg.DPR })
		return math.Abs(z-1) < 1e-9
	})
	// default zoom and forced dark from about:settings apply live
	prof.Prefs().Update(func(p *profile.Prefs) { p.DefaultZoom = 1.25; p.ForcedDark = true })
	waitUntil(t, "live settings", func() bool {
		ok := true
		h.call(func() {
			ok = h.b.cfg.ForcedDark
			for _, t := range h.b.tabs {
				ok = ok && math.Abs(t.zoom/h.b.cfg.DPR-1.25) < 1e-9
			}
		})
		return ok
	})
}

func TestSmoothScrollLiveSetting(t *testing.T) {
	srv := titleServer(t)
	prof := profile.OpenInMemory()
	h := startUIWith(t, Config{Profile: prof, Home: srv.URL + "/a"})
	h.waitTitle("T/a")
	h.call(func() { h.b.newTab(srv.URL + "/b") })
	h.waitTitle("T/b")

	allTabsSmooth := func(want bool) bool {
		var pages []*engine.Page
		h.call(func() {
			for _, tb := range h.b.tabs {
				pages = append(pages, tb.page)
			}
		})
		if len(pages) == 0 {
			return false
		}
		for _, p := range pages {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			var on bool
			ok := p.Do(ctx, func(d *engine.Doc) { on = d.SmoothScroll() })
			cancel()
			if !ok || on != want {
				return false
			}
		}
		return true
	}

	// Off by default across all open tabs.
	if !allTabsSmooth(false) {
		t.Fatal("tabs did not start with SmoothScroll=false")
	}

	// Turning the preference on applies live to all open tabs.
	if err := prof.Prefs().Update(func(p *profile.Prefs) { p.SmoothScroll = true }); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "smooth scroll enabled on open tabs", func() bool { return allTabsSmooth(true) })

	// A new tab inherits the active preference.
	h.call(func() { h.b.newTab(srv.URL + "/c") })
	h.waitTitle("T/c")
	waitUntil(t, "new tab has smooth scroll enabled", func() bool { return allTabsSmooth(true) })

	// OS reduced motion disables smooth scrolling while on, and restores it when off.
	h.call(func() { h.b.setMediaPrefs(engine.MediaPrefs{ReducedMotion: true}) })
	waitUntil(t, "reduced motion disables smooth scroll", func() bool { return allTabsSmooth(false) })
	h.call(func() { h.b.setMediaPrefs(engine.MediaPrefs{ReducedMotion: false}) })
	waitUntil(t, "clearing reduced motion restores smooth scroll", func() bool { return allTabsSmooth(true) })

	// Turning the preference off applies live to all open tabs and stays off
	// even if OS media preferences change.
	if err := prof.Prefs().Update(func(p *profile.Prefs) { p.SmoothScroll = false }); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "smooth scroll disabled on open tabs", func() bool { return allTabsSmooth(false) })
	h.call(func() { h.b.setMediaPrefs(engine.MediaPrefs{ReducedMotion: false}) })
	if !allTabsSmooth(false) {
		t.Fatal("media prefs update re-enabled smooth scroll while pref is off")
	}
}
