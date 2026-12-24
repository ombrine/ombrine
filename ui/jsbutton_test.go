package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/internal/geom"
	"browser/platform"
	"browser/profile"
)

// The toolbar's JavaScript button, pin and theme button.

const jsTestPage = `<!doctype html><title>static</title><body style="margin:0;background:#f4f4f4">
<noscript><p style="font:20px sans-serif">JavaScript is needed for this demo.</p></noscript>
<p>content</p><script>document.title = "JS-RAN"</script><script src="/x.js"></script></body>`

func jsServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/x.js" {
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(`document.body.style.background = "#dfe"`))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(jsTestPage))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// guiProfile is an in-memory profile whose unset default blocks scripts
// (the GUI's default until 2026-12-23; the GUI now allows them), for the
// tests of the blocked tier.
func guiProfile() *profile.Profile {
	p := profile.OpenInMemory()
	p.Prefs().SetJavaScriptDefault(false)
	return p
}

func jsState(t *testing.T, b *Browser) (v jsView) {
	onUI(t, b, func() { v = b.jsViewOf(b.cur()) })
	return
}

func centerOf(r geom.Rect, scale float64) (int, int) {
	return int((r.Min.X + r.W()/2) * scale), int((r.Min.Y + r.H()/2) * scale)
}

func clickJS(t *testing.T, b *Browser, win *fancyWindow, name string) {
	t.Helper()
	var x, y int
	onUI(t, b, func() { x, y = centerOf(b.jsButtonRect(name), b.scale) })
	click(win, x, y)
}

func TestJSButtonStates(t *testing.T) {
	srv := jsServer(t)
	prof := guiProfile()
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	waitUntil(t, "page", func() bool { return strings.HasPrefix(win.Title(), "static") })
	waitUntil(t, "blocked count", func() bool { v := jsState(t, b); return v.scripts == 2 })
	v := jsState(t, b)
	if !v.usable || v.on || v.temp || v.remembered || v.pinEnabled() {
		t.Fatalf("initial view %+v: want blocked, pin disabled", v)
	}
	onUI(t, b, func() {
		js, pin, th := b.jsButtonRect("js"), b.jsButtonRect("jspin"), b.jsButtonRect("theme")
		if sh := b.shieldRect(); b.shieldShown() && js.Min.X < sh.Max.X {
			t.Errorf("JS button %v overlaps the shield %v", js, sh)
		}
		if ar := b.addressRect(); ar.Max.X+starW > js.Min.X+0.5 || js.Max.X > pin.Min.X || pin.Max.X > th.Min.X ||
			(b.downloadsButtonShown() && th.Max.X > b.downloadsButtonRect().Min.X) || th.Max.X > b.menuButtonRect().Min.X {
			t.Errorf("toolbar order: address %v js %v pin %v theme %v menu %v", ar, js, pin, th, b.menuButtonRect())
		}
		if !b.jsHintWanted() {
			t.Error("first-run hint not shown on a blocked page")
		}
		items := b.toolbarItems()
		if !containsStr(items, "js") || containsStr(items, "jspin") || !containsStr(items, "theme") {
			t.Errorf("toolbar Tab order %v", items)
		}
		if n := b.jsName("js"); n != "JavaScript: blocked" {
			t.Errorf("accessible name %q", n)
		}
		if tip := b.jsTooltip("js"); !strings.Contains(tip, "2 scripts did not run") {
			t.Errorf("tooltip %q", tip)
		}
	})
	time.Sleep(200 * time.Millisecond)
	saveShot(t, win, "js-light-blocked-hint.png")
	// the hint's close button dismisses it for good
	var hx, hy int
	onUI(t, b, func() { hx, hy = centerOf(b.jsui.hintX, b.scale) })
	click(win, hx, hy)
	waitUntil(t, "hint saved as seen", func() bool {
		var m map[string]bool
		return json.Unmarshal(prof.Prefs().Extra(hintsKey), &m) == nil && m["jsButton"]
	})
	onUI(t, b, func() {
		if b.jsHintWanted() {
			t.Error("hint still wanted after closing it")
		}
	})
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "js-light-blocked.png")
	// hovering the button shows its tooltip
	var jx, jy int
	onUI(t, b, func() { jx, jy = centerOf(b.jsButtonRect("js"), b.scale) })
	win.Inject(platform.MouseEvent{X: jx, Y: jy, Kind: platform.MouseMove})
	waitUntil(t, "tooltip", func() bool {
		var k string
		onUI(t, b, func() { k = b.jsui.shownKey })
		return strings.Contains(k, "did not run")
	})
	time.Sleep(100 * time.Millisecond)
	saveShot(t, win, "js-light-blocked-tooltip.png")

	// temporary allow: reload, scripts run, the pin can save
	pickJSTier(t, b, win, "js-allow") // jstier_test.go: the tier popup
	waitUntil(t, "scripts ran", func() bool { return strings.HasPrefix(win.Title(), "JS-RAN") })
	v = jsState(t, b)
	if !v.on || !v.temp || v.remembered || !v.pinEnabled() || v.scripts != 0 {
		t.Fatalf("after temporary allow: %+v", v)
	}
	if ss, ok := prof.Prefs().Site("127.0.0.1"); ok && ss.JavaScript != profile.ToggleDefault {
		t.Fatalf("temporary allow wrote the profile: %+v", ss)
	}
	// the site information popup agrees
	onUI(t, b, func() {
		b.openPopup(popupSiteInfo, false)
		for _, it := range b.popupItems() {
			if it.id == "js" && !it.on {
				t.Error("site info shows JavaScript off after the temporary allow")
			}
		}
		b.closePopup()
	})
	win.Inject(platform.MouseEvent{X: 5, Y: 300, Kind: platform.MouseMove})
	time.Sleep(200 * time.Millisecond)
	saveShot(t, win, "js-light-temp.png")

	// remember: the profile override, the same one site info writes
	clickJS(t, b, win, "jspin")
	waitUntil(t, "remembered", func() bool { v := jsState(t, b); return v.remembered && !v.temp })
	if ss, _ := prof.Prefs().Site("127.0.0.1"); ss.JavaScript != profile.ToggleAllow {
		t.Fatalf("pin stored %+v", ss)
	}
	win.Inject(platform.MouseEvent{X: 5, Y: 300, Kind: platform.MouseMove})
	time.Sleep(200 * time.Millisecond)
	saveShot(t, win, "js-light-remembered.png")

	// a new tab of the site runs scripts (the saved choice)
	onUI(t, b, func() { b.newTab(srv.URL + "/") })
	waitUntil(t, "second tab ran", func() bool { return strings.HasPrefix(win.Title(), "JS-RAN") })

	// forget (pin again): the page keeps running for this tab only
	clickJS(t, b, win, "jspin")
	waitUntil(t, "forgotten", func() bool { v := jsState(t, b); return !v.remembered && v.temp && v.on })
	if ss, _ := prof.Prefs().Site("127.0.0.1"); ss.JavaScript != profile.ToggleDefault {
		t.Fatalf("forget left %+v", ss)
	}

	// site info's toggle replaces the tab's temporary choice
	onUI(t, b, func() {
		b.openPopup(popupSiteInfo, false)
		for _, it := range b.popupItems() {
			if it.id == "js" && it.act != nil {
				it.act()
			}
		}
		b.closePopup()
	})
	waitUntil(t, "site info block", func() bool { v := jsState(t, b); return !v.on && !v.temp && !v.remembered })
	waitUntil(t, "reloaded without scripts", func() bool { return strings.HasPrefix(win.Title(), "static") })

	// about:settings (another writer of the same override) is followed
	prof.Prefs().SetSite("127.0.0.1", profile.SiteSettings{JavaScript: profile.ToggleAllow})
	waitUntil(t, "settings override seen", func() bool { v := jsState(t, b); return v.on && v.remembered })
	prof.Prefs().RemoveSite("127.0.0.1")

	// dark theme screenshots of the three states
	if shotDir() != "" {
		onUI(t, b, func() { b.setThemePref(profile.ThemeDark) })
		onUI(t, b, func() { b.userAction(b.cur()).Reload() })
		waitUntil(t, "blocked again", func() bool { v := jsState(t, b); return !v.on && v.scripts == 2 })
		win.Inject(platform.MouseEvent{X: 5, Y: 300, Kind: platform.MouseMove})
		time.Sleep(250 * time.Millisecond)
		saveShot(t, win, "js-dark-blocked.png")
		pickJSTier(t, b, win, "js-allow") // jstier_test.go: the tier popup
		waitUntil(t, "dark temp", func() bool { return strings.HasPrefix(win.Title(), "JS-RAN") })
		win.Inject(platform.MouseEvent{X: 5, Y: 300, Kind: platform.MouseMove})
		time.Sleep(250 * time.Millisecond)
		saveShot(t, win, "js-dark-temp.png")
		clickJS(t, b, win, "jspin")
		waitUntil(t, "dark remembered", func() bool { return jsState(t, b).remembered })
		win.Inject(platform.MouseEvent{X: 5, Y: 300, Kind: platform.MouseMove})
		time.Sleep(250 * time.Millisecond)
		saveShot(t, win, "js-dark-remembered.png")
	}
	quitUI(t, win, done)
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// A private window starts from the global default, allows for the tab
// only and never saves a choice.
func TestJSButtonPrivateWindow(t *testing.T) {
	srv := jsServer(t)
	reg := guiProfile()
	reg.Prefs().SetSite("saved.example", profile.SiteSettings{JavaScript: profile.ToggleAllow})
	priv := profile.OpenPrivate(reg.Prefs().Get(), reg.Prefs().Sites())
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: priv, Private: true, Scripting: true, Quiet: true})
	waitUntil(t, "page", func() bool { return strings.HasPrefix(win.Title(), "static") })
	v := jsState(t, b)
	if v.on || v.canSave || v.pinEnabled() {
		t.Fatalf("private initial %+v", v)
	}
	pickJSTier(t, b, win, "js-allow") // jstier_test.go: the tier popup
	waitUntil(t, "scripts ran", func() bool { return strings.HasPrefix(win.Title(), "JS-RAN") })
	clickJS(t, b, win, "jspin") // disabled: nothing happens
	time.Sleep(150 * time.Millisecond)
	if ss, ok := priv.Prefs().Site("127.0.0.1"); ok {
		t.Errorf("private window saved %+v", ss)
	}
	if _, ok := reg.Prefs().Site("127.0.0.1"); ok {
		t.Errorf("private window wrote the regular profile")
	}
	onUI(t, b, func() {
		if tip := b.jsTooltip("jspin"); !strings.Contains(tip, "private") {
			t.Errorf("pin tooltip %q", tip)
		}
	})
	quitUI(t, win, done)
}

// Agents, tools and -js=false: no buttons for scripting off, the theme
// button stays; a profile without the GUI default runs scripts.
func TestJSButtonDefaults(t *testing.T) {
	srv := jsServer(t)
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: profile.OpenInMemory(), Scripting: true, Quiet: true})
	waitUntil(t, "scripts ran", func() bool { return strings.HasPrefix(win.Title(), "JS-RAN") })
	v := jsState(t, b)
	if !v.on || v.temp {
		t.Errorf("tool profile: %+v", v)
	}
	onUI(t, b, func() {
		if b.jsHintWanted() {
			t.Error("hint shown with scripts on")
		}
		b.cfg.Scripting = false
		if b.jsShown() || b.jsButtonAt(geom.Pt(b.jsButtonRect("theme").Min.X+5, b.jsButtonRect("theme").Min.Y+5)) != "theme" {
			t.Error("-js=false: JavaScript buttons shown or theme button lost")
		}
		b.cfg.Scripting = true
		b.cur().url = "about:settings"
		if v := b.jsViewOf(b.cur()); v.usable {
			t.Error("internal page: JavaScript button usable")
		}
	})
	quitUI(t, win, done)
}

// The theme button: a menu of system/light/dark plus forced dark; the
// choice is the profile's Theme (persisted), every tab's pages follow it
// live, and "system" follows the OS.
func TestThemeButton(t *testing.T) {
	srv := jsServer(t)
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	waitUntil(t, "page", func() bool { return strings.HasPrefix(win.Title(), "JS-RAN") })
	onUI(t, b, func() { b.newTab(srv.URL + "/") })
	waitUntil(t, "two tabs", func() bool {
		var n int
		onUI(t, b, func() { n = len(b.tabs) })
		return n == 2 && strings.HasPrefix(win.Title(), "JS-RAN")
	})
	pagesDark := func() []bool {
		var pages []*engine.Page
		onUI(t, b, func() {
			for _, tb := range b.tabs {
				pages = append(pages, tb.page)
			}
		})
		var out []bool
		for _, p := range pages {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			var d bool
			p.Do(ctx, func(doc *engine.Doc) { d = doc.PrefersDark() })
			cancel()
			out = append(out, d)
		}
		return out
	}
	allDark := func(want bool) func() bool {
		return func() bool {
			for _, d := range pagesDark() {
				if d != want {
					return false
				}
			}
			return true
		}
	}
	win.SetColorScheme(platform.ColorSchemeLight)
	waitUntil(t, "light", allDark(false))
	saveShot(t, win, "theme-system.png")
	pick := func(id string) {
		t.Helper()
		onUI(t, b, func() { b.closePopup() })
		clickJS(t, b, win, "theme")
		var x, y int
		waitUntil(t, "theme menu", func() bool {
			ok := false
			onUI(t, b, func() {
				if b.pop.kind != popupTheme {
					return
				}
				items := b.popupItems()
				_, rows := b.popupRect(items)
				for i, it := range items {
					if it.id == id {
						x, y = centerOf(rows[i], b.scale)
						ok = true
					}
				}
			})
			return ok
		})
		if id == "theme-dark" {
			time.Sleep(150 * time.Millisecond)
			saveShot(t, win, "theme-menu.png")
		}
		fd := prof.Prefs().Get().ForcedDark
		click(win, x, y)
		waitUntil(t, "applied "+id, func() bool {
			p := prof.Prefs().Get()
			switch id {
			case "forced-dark":
				return p.ForcedDark != fd
			case "theme-dark":
				return p.Theme == profile.ThemeDark
			case "theme-light":
				return p.Theme == profile.ThemeLight
			}
			return p.Theme == profile.ThemeSystem
		})
		onUI(t, b, func() { b.closePopup() })
		time.Sleep(100 * time.Millisecond)
	}
	pick("theme-dark")
	waitUntil(t, "dark on every tab", allDark(true))
	if prof.Prefs().Get().Theme != profile.ThemeDark {
		t.Fatalf("theme pref = %q", prof.Prefs().Get().Theme)
	}
	onUI(t, b, func() {
		if b.chromeTheme() != &themeDark || b.themeName() != "Theme: dark" {
			t.Errorf("chrome theme %s, name %q", b.chromeTheme().Name, b.themeName())
		}
	})
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "theme-dark.png")
	pick("theme-light")
	waitUntil(t, "light on every tab", allDark(false))
	saveShot(t, win, "theme-light.png")
	// system follows a simulated OS change, live
	pick("theme-system")
	win.SetColorScheme(platform.ColorSchemeDark)
	waitUntil(t, "system dark", allDark(true))
	win.SetColorScheme(platform.ColorSchemeLight)
	waitUntil(t, "system light", allDark(false))
	// forced dark from the menu: saved, applied to the tabs
	pick("forced-dark")
	waitUntil(t, "forced dark", func() bool { return prof.Prefs().Get().ForcedDark })
	pick("forced-dark")
	waitUntil(t, "forced dark off", func() bool { return !prof.Prefs().Get().ForcedDark })
	pick("theme-dark")
	waitUntil(t, "dark again", allDark(true))
	quitUI(t, win, done)
	prof.Close()
	// persisted
	p2, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	if th := p2.Prefs().Get().Theme; th != profile.ThemeDark {
		t.Errorf("theme after reopening = %q", th)
	}
	if _, err := os.Stat(filepath.Join(dir, "prefs.json")); err != nil {
		t.Error(err)
	}
}
