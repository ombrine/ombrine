package ui

import (
	"strings"
	"testing"

	"browser/engine"
	"browser/profile"
)

// The welcome page opens on a profile's first run in the blank startup
// tab, once; the menu reopens it. Screenshots (UI_SHOT_DIR) in light and
// dark.
func TestFirstRunWelcome(t *testing.T) {
	dir := t.TempDir()
	for _, theme := range []string{profile.ThemeLight, profile.ThemeDark} {
		t.Run(theme, func(t *testing.T) {
			prof, err := profile.Open(profile.Options{Dir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer prof.Close()
			prof.Prefs().Update(func(p *profile.Prefs) { p.Theme = theme })
			win := newFancy(1100, 820, 1)
			b, done := startMenuUI(t, Config{Window: win, Profile: prof, Quiet: true, FirstRun: true})
			waitUntil(t, "welcome page", func() bool { return strings.HasPrefix(win.Title(), "Welcome") })
			var n int
			onUI(t, b, func() { n = len(b.tabs) })
			if n != 1 {
				t.Errorf("first run opened %d tabs, want the startup tab reused", n)
			}
			if c := engine.CurrentPosture(prof.Prefs()); c != engine.PostureStrict {
				t.Errorf("a new profile's first run left posture %q, want Strict", c)
			}
			// the heading ("Welcome", top left of the page) is painted
			waitUntil(t, "page painted", func() bool {
				img := win.Image()
				bg := img.RGBAAt(30, 300)
				for y := 110; y < 150; y++ {
					for x := 60; x < 200; x++ {
						if c := img.RGBAAt(x, y); c != bg {
							return true
						}
					}
				}
				return false
			})
			saveShot(t, win, "firstrun-"+theme+".png")
			quitUI(t, win, done)
		})
	}

	// the second run of the same profile opens the new tab page; with a
	// URL to open, the first run adds the welcome page as a new tab
	prof, err := profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	win := newFancy(900, 600, 1)
	b, done := startMenuUI(t, Config{Window: win, Profile: prof, Quiet: true, FirstRun: true, Home: "about:settings"})
	waitUntil(t, "welcome page next to the home tab", func() bool { return strings.HasPrefix(win.Title(), "Welcome") })
	var n int
	onUI(t, b, func() { n = len(b.tabs) })
	if n != 2 {
		t.Errorf("first run with a URL: %d tabs, want 2", n)
	}
	quitUI(t, win, done)
	// an internal page is no consent: the network gate stays closed, so
	// the welcome page would open again (firstrun_network_test.go); the
	// user acts
	if !engine.FirstRunNetworkHeld(prof) || !engine.FirstRunWelcomeDue(prof) {
		t.Errorf("after a first run without action: held %v, welcome due %v", engine.FirstRunNetworkHeld(prof), engine.FirstRunWelcomeDue(prof))
	}
	if err := engine.FirstRunConsent(prof); err != nil {
		t.Fatal(err)
	}
	prof.Close()

	prof, err = profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()
	win = newFancy(900, 600, 1)
	b, done = startMenuUI(t, Config{Window: win, Profile: prof, Quiet: true, FirstRun: true})
	waitUntil(t, "new tab page on the second run", func() bool { return strings.HasPrefix(win.Title(), "New Tab") })
	// the menu's "Welcome and tour" reopens it, reusing the blank tab
	onUI(t, b, func() {
		for _, it := range b.menuItems() {
			if it.id == "welcome" {
				it.act()
			}
		}
	})
	waitUntil(t, "welcome from the menu", func() bool { return strings.HasPrefix(win.Title(), "Welcome") })
	onUI(t, b, func() { n = len(b.tabs) })
	if n != 1 {
		t.Errorf("menu opened a tab instead of reusing the blank one: %d tabs", n)
	}
	quitUI(t, win, done)
}

// Never without Config.FirstRun (tests, tools), nor for agents, private
// windows or in-memory profiles.
func TestFirstRunNotForAutomation(t *testing.T) {
	cases := []struct {
		name string
		cfg  func(p *profile.Profile) Config
	}{
		{"no FirstRun", func(p *profile.Profile) Config { return Config{Profile: p} }},
		{"private", func(p *profile.Profile) Config { return Config{Profile: p, FirstRun: true, Private: true} }},
		{"agent", func(p *profile.Profile) Config {
			return Config{Profile: p, FirstRun: true, AgentStdio: &AgentStdioOptions{}}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prof, err := profile.Open(profile.Options{Dir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer prof.Close()
			b := &Browser{cfg: c.cfg(prof), prof: prof}
			b.openFirstRun() // returns before touching tabs
			if len(b.tabs) != 0 {
				t.Fatalf("opened a tab")
			}
		})
	}
	mem := profile.OpenInMemory()
	b := &Browser{cfg: Config{Profile: mem, FirstRun: true}, prof: mem}
	b.openFirstRun()
	if len(b.tabs) != 0 {
		t.Fatalf("in-memory profile opened a tab")
	}
}

// TestStartBrowsingFocusesAddressBar: navigating the active tab from
// about:welcome to about:newtab ("Start browsing") focuses the address
// bar on desktop so the user can type immediately.
func TestStartBrowsingFocusesAddressBar(t *testing.T) {
	prof, err := profile.Open(profile.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()
	win := newFancy(1000, 700, 1)
	b, done := startMenuUI(t, Config{Window: win, Profile: prof, Quiet: true, FirstRun: true})
	defer quitUI(t, win, done)
	waitUntil(t, "welcome page", func() bool { return strings.HasPrefix(win.Title(), "Welcome") })

	var focused bool
	onUI(t, b, func() {
		b.blurAddress()
		b.applyURL(b.cur(), newTabURL)
		focused = b.addrFocus
	})
	if !focused {
		t.Error("address bar did not receive focus when transitioning from about:welcome to about:newtab")
	}
}
