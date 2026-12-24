package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"browser/engine"
	"browser/profile"
)

// The slow-3D bar (gpuinfobar.go): shown for the tab the engine hinted
// while it stays on the site, in "Ask per site" mode; Allow stores the
// site's GPU permission, "Don't ask again" stores the refusal.

func gpuBarServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><title>gl</title><p>3D`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func gpuBarClick(t *testing.T, b *Browser, win *fancyWindow, which string) {
	t.Helper()
	if which != "close" {
		waitUntil(t, "bar input delay", func() (ok bool) { onUI(t, b, func() { ok = !b.gpuBarEarly() }); return })
	}
	var x, y int
	onUI(t, b, func() {
		r, ok := b.gpuBarRect()
		if !ok {
			t.Fatal("bar not shown")
		}
		_, allow, never, closeR := b.gpuBarParts(b.painter(nil), r)
		switch which {
		case "allow":
			x, y = centerOf(allow, b.scale)
		case "never":
			x, y = centerOf(never, b.scale)
		default:
			x, y = centerOf(closeR, b.scale)
		}
	})
	click(win, x, y)
}

func gpuBarShownNow(t *testing.T, b *Browser) (site string) {
	onUI(t, b, func() { site = b.gpuBarSite() })
	return
}

func TestGPUBar(t *testing.T) {
	if _, forced := engine.GPUEnvOverride(); forced {
		t.Skip("BROWSER_GPU is set")
	}
	srv := gpuBarServer(t)
	prof := guiProfile()
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	defer quitUI(t, win, done)
	waitUntil(t, "page", func() bool { return strings.HasPrefix(win.Title(), "gl") })
	onUI(t, b, func() { b.jsHintDone() }) // the first-run JavaScript hint covers the page
	hint := func() { onUI(t, b, func() { b.gpuGotHint(b.cur(), engine.GPUHint{Site: "127.0.0.1"}) }) }
	ps := prof.PermissionPrefs()

	// the Off setting: no bar
	_ = engine.SetGPUMode(prof.Prefs(), engine.GPUModeOff)
	hint()
	if s := gpuBarShownNow(t, b); s != "" {
		t.Fatal("bar with the setting Off")
	}
	_ = engine.SetGPUMode(prof.Prefs(), engine.GPUModeAsk)

	// close: hidden, nothing stored
	hint()
	if s := gpuBarShownNow(t, b); s != "127.0.0.1" {
		t.Fatalf("bar site %q", s)
	}
	gpuBarClick(t, b, win, "close")
	waitUntil(t, "closed", func() bool { return gpuBarShownNow(t, b) == "" })
	if engine.GPUPermission(ps, "127.0.0.1") != profile.ToggleDefault {
		t.Fatal("close stored a decision")
	}

	// don't ask again: stored refusal, the bar no longer shows
	hint()
	gpuBarClick(t, b, win, "never")
	waitUntil(t, "never", func() bool { return engine.GPUPermission(ps, "127.0.0.1") == profile.ToggleBlock })
	hint()
	if s := gpuBarShownNow(t, b); s != "" {
		t.Fatal("bar after don't ask again")
	}

	// allow
	_ = engine.ClearGPUPermissions(ps, "")
	hint()
	gpuBarClick(t, b, win, "allow")
	waitUntil(t, "allow", func() bool { return engine.GPUPermission(ps, "127.0.0.1") == profile.ToggleAllow })
	if s := gpuBarShownNow(t, b); s != "" {
		t.Fatal("bar after allow")
	}
	// the site-info switch shows the stored permission
	onUI(t, b, func() {
		b.pop.tab, b.pop.url = b.cur(), b.cur().url
		it, ok := b.gpuSitePermItem()
		if !ok || !it.on || it.label != "Use GPU for 3D graphics" {
			t.Errorf("site-info row %+v %v", it, ok)
		}
	})
	_ = engine.ClearGPUPermissions(ps, "")

	// a hint for another site than the tab's: no bar
	onUI(t, b, func() { b.gpuGotHint(b.cur(), engine.GPUHint{Site: "elsewhere.example"}) })
	if s := gpuBarShownNow(t, b); s != "" {
		t.Fatal("bar for another site")
	}
}
