package ui

import (
	"strings"
	"testing"

	"browser/engine"
	"browser/profile"
)

// The hardware video prompt (hwvinfobar.go) shares the slow-3D bar: shown
// while the tab stays on the top-level site it appeared on, in "Allowed
// sites" mode; Allow and "Don't ask again" store the frame site's
// "Hardware video" decision; one bar at a time, the other request queued.
func TestHWVideoBar(t *testing.T) {
	if _, forced := engine.HWVideoEnvOverride(); forced {
		t.Skip("BROWSER_HWCODEC is set")
	}
	srv := gpuBarServer(t)
	prof := guiProfile()
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	defer quitUI(t, win, done)
	waitUntil(t, "page", func() bool { return strings.HasPrefix(win.Title(), "gl") })
	onUI(t, b, func() { b.jsHintDone() })
	ps := prof.PermissionPrefs()
	prompt := func(site string) {
		onUI(t, b, func() {
			b.hwvGotPrompt(b.cur(), engine.HWVideoPrompt{Site: site, TopSite: "127.0.0.1", Codec: "h264"})
		})
	}
	name := func() (n string) {
		onUI(t, b, func() {
			if r, ok := b.gpuBarCur(); ok {
				n = barMessages(r)[0]
			}
		})
		return
	}

	// Off and All: no bar
	_ = engine.SetHWVideoMode(prof.Prefs(), engine.HWVideoOff)
	prompt("127.0.0.1")
	if gpuBarShownNow(t, b) != "" {
		t.Fatal("bar with the setting Off")
	}
	_ = engine.SetHWVideoMode(prof.Prefs(), engine.HWVideoSites)

	// a frame's site (an embedded player) is named, and its decision stored
	prompt("player.example")
	if s := gpuBarShownNow(t, b); s != "player.example" || !strings.Contains(name(), "hardware decoding") {
		t.Fatalf("bar %q %q", s, name())
	}
	gpuBarClick(t, b, win, "never")
	waitUntil(t, "never", func() bool { return engine.HWVideoPermission(ps, "player.example") == profile.ToggleBlock })

	// GPU hint and video prompt together: the GPU one first, the other
	// queued, each with its own accessible name
	_ = engine.SetGPUMode(prof.Prefs(), engine.GPUModeAsk)
	if _, forced := engine.GPUEnvOverride(); !forced {
		prompt("127.0.0.1")
		onUI(t, b, func() { b.gpuGotHint(b.cur(), engine.GPUHint{Site: "127.0.0.1"}) })
		gpuName := name()
		if !strings.Contains(gpuName, "3D") {
			t.Fatalf("first bar %q", gpuName)
		}
		gpuBarClick(t, b, win, "close")
		waitUntil(t, "video bar next", func() bool { return strings.Contains(name(), "hardware decoding") })
	} else {
		prompt("127.0.0.1")
	}
	gpuBarClick(t, b, win, "allow")
	waitUntil(t, "allow", func() bool { return engine.HWVideoPermission(ps, "127.0.0.1") == profile.ToggleAllow })
	if gpuBarShownNow(t, b) != "" {
		t.Fatal("bar after allow")
	}
	// the site-info switch shows the decision
	onUI(t, b, func() {
		b.pop.tab, b.pop.url = b.cur(), b.cur().url
		it, ok := b.hwvSitePermItem()
		if !ok || !it.on || it.label != "Hardware video" {
			t.Errorf("site-info row %+v %v", it, ok)
		}
	})
	// a prompt for another top-level site than the tab's: no bar
	_ = engine.ClearHWVideoPermissions(ps, "")
	onUI(t, b, func() {
		b.hwvGotPrompt(b.cur(), engine.HWVideoPrompt{Site: "x.example", TopSite: "elsewhere.example", Codec: "h264"})
	})
	if gpuBarShownNow(t, b) != "" {
		t.Fatal("bar for another top-level site")
	}
}
