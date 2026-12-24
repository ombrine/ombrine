package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/profile"
)

// The JavaScript tier popup (jstier.go): Blocked / First-party only /
// Allowed for the tab, the pin remembering the tier, the button's state
// and count, the keyboard shortcut.

// jsTierServer serves a page at 127.0.0.1 with an inline script, a
// same-site script and a script from another site (localhost).
func jsTierServer(t *testing.T) *httptest.Server {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(`document.title += " SAME"`))
			return
		case "/third.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(`document.title += " THIRD"`))
			return
		}
		third := "http://localhost:" + srv.URL[strings.LastIndex(srv.URL, ":")+1:] + "/third.js"
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><title>static</title><body style="margin:0;background:#f4f4f4"><p>tiers</p>
<script>document.title = "RAN"</script><script src="/same.js"></script><script src="` + third + `"></script>`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// pickJSTier opens the JavaScript popup with a click and clicks a row
// ("js-block", "js-firstParty", "js-allow", "js-remember").
func pickJSTier(t *testing.T, b *Browser, win *fancyWindow, id string) {
	t.Helper()
	onUI(t, b, func() { b.closePopup() })
	clickJS(t, b, win, "js")
	var x, y int
	waitUntil(t, "JavaScript popup", func() bool {
		ok := false
		onUI(t, b, func() {
			if b.pop.kind != popupJS {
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
	click(win, x, y)
}

func TestJSTierPopup(t *testing.T) {
	srv := jsTierServer(t)
	prof := guiProfile()
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	waitUntil(t, "blocked page", func() bool { return strings.HasPrefix(win.Title(), "static") })
	waitUntil(t, "blocked count", func() bool { return jsState(t, b).scripts == 3 })
	onUI(t, b, func() { b.jsHintDone() })

	// the popup lists the three tiers, the current one checked
	clickJS(t, b, win, "js")
	waitUntil(t, "popup", func() bool {
		var k popupKind
		onUI(t, b, func() { k = b.pop.kind })
		return k == popupJS
	})
	onUI(t, b, func() {
		var ids []string
		for _, it := range b.popupItems() {
			ids = append(ids, it.id)
			if it.id == "js-block" && !it.on {
				t.Error("Blocked not checked on a blocked page")
			}
		}
		if got := strings.Join(ids, ","); got != ",js-block,js-firstParty,js-allow,,js-remember" {
			t.Errorf("popup rows %q", got)
		}
		if h := b.popupItems()[0].label; !strings.Contains(h, "3 scripts blocked") || !strings.Contains(h, "127.0.0.1") {
			t.Errorf("popup header %q", h)
		}
	})
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "jstier-popup-blocked.png")

	// first-party only for this tab: inline and same-site run, third-party not
	pickJSTier(t, b, win, "js-firstParty")
	waitUntil(t, "first-party scripts", func() bool { return firstPartyTitle(win.Title()) })
	waitUntil(t, "third-party counted", func() bool {
		v := jsState(t, b)
		return v.tier == profile.JSFirstParty && v.temp && v.on && v.scripts == 1 && v.pinEnabled()
	})
	onUI(t, b, func() {
		if b.popupOpen() {
			t.Error("popup still open after choosing a tier")
		}
		if n := b.jsName("js"); n != "JavaScript: first-party only in this tab" {
			t.Errorf("accessible name %q", n)
		}
		if tip := b.jsTooltip("js"); !strings.Contains(tip, "1 script did not run") {
			t.Errorf("tooltip %q", tip)
		}
		if tip := b.jsTooltip("jspin"); !strings.Contains(tip, "only first-party") {
			t.Errorf("pin tooltip %q", tip)
		}
	})
	if ss, ok := prof.Prefs().Site("127.0.0.1"); ok && ss.JavaScript != profile.ToggleDefault {
		t.Fatalf("a tab choice wrote the profile: %+v", ss)
	}
	win.Inject(platform.MouseEvent{X: 5, Y: 300, Kind: platform.MouseMove})
	time.Sleep(200 * time.Millisecond)
	saveShot(t, win, "jstier-firstparty-temp.png")

	// the pin remembers the tier
	clickJS(t, b, win, "jspin")
	waitUntil(t, "remembered", func() bool { v := jsState(t, b); return v.remembered && !v.temp && v.tier == profile.JSFirstParty })
	if ss, _ := prof.Prefs().Site("127.0.0.1"); ss.JavaScript != profile.ToggleFirstParty {
		t.Fatalf("pin stored %+v", ss)
	}
	win.Inject(platform.MouseEvent{X: 5, Y: 300, Kind: platform.MouseMove})
	time.Sleep(200 * time.Millisecond)
	saveShot(t, win, "jstier-firstparty-remembered.png")
	// site information agrees (scripts run, labelled with the tier)
	onUI(t, b, func() {
		b.openPopup(popupSiteInfo, false)
		for _, it := range b.popupItems() {
			if it.id == "js" && (!it.on || it.hint != "First-party only") {
				t.Errorf("site info JavaScript row %+v", it)
			}
		}
		b.closePopup()
	})

	// allowed in this tab: everything runs, no badge
	pickJSTier(t, b, win, "js-allow")
	waitUntil(t, "all scripts", func() bool { return strings.Contains(win.Title(), "THIRD") })
	waitUntil(t, "allowed view", func() bool { v := jsState(t, b); return v.tier == profile.JSAllowed && v.temp && v.scripts == 0 })

	// the keyboard shortcut opens the popup with the current tier focused;
	// Down + Enter picks the next row (none after Allowed: the separator
	// is skipped, so Up picks First-party only)
	win.Inject(platform.MouseEvent{X: 5, Y: 300, Kind: platform.MouseMove})
	pressKey(win, "s", accelMod()|platform.ModShift)
	waitUntil(t, "shortcut popup", func() bool {
		ok := false
		onUI(t, b, func() {
			items := b.popupItems()
			ok = b.pop.kind == popupJS && b.pop.focus >= 0 && b.pop.focus < len(items) && items[b.pop.focus].id == "js-allow"
		})
		return ok
	})
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "jstier-popup-keyboard.png")
	pressKey(win, "ArrowUp", 0)
	pressKey(win, "Enter", 0)
	waitUntil(t, "keyboard pick", func() bool { v := jsState(t, b); return v.tier == profile.JSFirstParty && !v.temp })
	waitUntil(t, "reloaded first-party", func() bool { return firstPartyTitle(win.Title()) })

	// forget through the popup's switch: the tab keeps its tier
	pickJSTier(t, b, win, "js-remember")
	waitUntil(t, "forgotten", func() bool { v := jsState(t, b); return !v.remembered && v.temp && v.tier == profile.JSFirstParty })

	// about:settings' global default: first-party only for every site
	prof.Prefs().SetJSTier(profile.JSFirstParty)
	waitUntil(t, "global first-party", func() bool { v := jsState(t, b); return v.saved == profile.JSFirstParty && !v.temp })

	if shotDir() != "" {
		onUI(t, b, func() { b.setThemePref(profile.ThemeDark) })
		onUI(t, b, func() { b.userAction(b.cur()).Reload() })
		waitUntil(t, "dark first-party", func() bool { return firstPartyTitle(win.Title()) && jsState(t, b).scripts == 1 })
		win.Inject(platform.MouseEvent{X: 5, Y: 300, Kind: platform.MouseMove})
		time.Sleep(250 * time.Millisecond)
		saveShot(t, win, "jstier-dark-firstparty.png")
		clickJS(t, b, win, "js")
		time.Sleep(250 * time.Millisecond)
		saveShot(t, win, "jstier-dark-popup.png")
	}
	quitUI(t, win, done)
}

// Ctrl+Shift+S is not taken by another browser shortcut, and does nothing
// while scripting is off for the run (no JavaScript button).
func TestJSTierShortcutFree(t *testing.T) {
	srv := jsServer(t)
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: guiProfile(), Scripting: true, Quiet: true})
	waitUntil(t, "page", func() bool { return strings.HasPrefix(win.Title(), "static") })
	onUI(t, b, func() {
		e := platform.KeyEvent{Key: "S", Mods: accelMod() | platform.ModShift, Down: true}
		if b.browseShortcut(e) || b.tabShortcut(e) {
			t.Error("Ctrl+Shift+S taken by another shortcut")
		}
	})
	onUI(t, b, func() { b.focusAddress() })
	pressKey(win, "S", accelMod()|platform.ModShift)
	waitUntil(t, "popup from the address bar", func() bool {
		var k popupKind
		onUI(t, b, func() { k = b.pop.kind })
		return k == popupJS
	})
	pressKey(win, "Escape", 0)
	onUI(t, b, func() {
		b.cfg.Scripting = false
		if b.jsShortcut(platform.KeyEvent{Key: "s", Mods: accelMod() | platform.ModShift, Down: true}) {
			t.Error("shortcut acted with -js=false")
		}
		b.cfg.Scripting = true
	})
	quitUI(t, win, done)
}

// Tabs opened from a page start with the opener's temporary tiers (same
// window and container only).
func TestJSTierFollowsOpenedTabs(t *testing.T) {
	srv := jsTierServer(t)
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: guiProfile(), Scripting: true, Quiet: true})
	waitUntil(t, "blocked page", func() bool { return strings.HasPrefix(win.Title(), "static") })
	pickJSTier(t, b, win, "js-allow")
	waitUntil(t, "allowed", func() bool { return strings.Contains(win.Title(), "THIRD") })
	var opener *tab
	onUI(t, b, func() {
		opener = b.cur()
		b.openTabFromTab(opener, engine.NewTabRequest{URL: srv.URL + "/?child", Initiator: srv.URL + "/"})
	})
	waitUntil(t, "child tab ran scripts", func() bool {
		var n int
		onUI(t, b, func() { n = len(b.tabs) })
		return n == 2 && strings.Contains(win.Title(), "THIRD")
	})
	onUI(t, b, func() {
		child := b.cur()
		if child == opener {
			t.Fatal("no new tab")
		}
		if tier, ok := child.js.get("127.0.0.1"); !ok || tier != profile.JSAllowed {
			t.Errorf("child tier %v, %v", tier, ok)
		}
		// the copy is the child's own: the opener's later choices stay its own
		opener.js.set("127.0.0.1", profile.JSFirstParty)
		if tier, _ := child.js.get("127.0.0.1"); tier != profile.JSAllowed {
			t.Error("child shares the opener's map")
		}
		// another container gets nothing
		other := &tab{ctr: tabCtr{id: "work"}}
		b.jsFromOpener(opener, func() { b.jsInherit(other) })
		if _, ok := other.js.get("127.0.0.1"); ok {
			t.Error("temporary tier leaked into another container")
		}
		// a tab opened without an opener (Ctrl+T, typed) gets nothing
		plain := &tab{}
		b.jsInherit(plain)
		if _, ok := plain.js.get("127.0.0.1"); ok {
			t.Error("tier copied without an opener")
		}
	})
	quitUI(t, win, done)
}

// TestJSTierDuplicateAndImageTabs: a duplicated tab and an image opened
// in a new tab keep the tab's temporary JavaScript choice.
func TestJSTierDuplicateAndImageTabs(t *testing.T) {
	srv := jsTierServer(t)
	win := newFancy(900, 560, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: guiProfile(), Scripting: true, Quiet: true})
	defer quitUI(t, win, done)
	waitUntil(t, "blocked page", func() bool { return strings.HasPrefix(win.Title(), "static") })
	pickJSTier(t, b, win, "js-firstParty")
	waitUntil(t, "first-party", func() bool { return firstPartyTitle(win.Title()) })
	onUI(t, b, func() {
		orig := b.cur()
		b.duplicateTab(orig)
		i := b.tabIndex(orig)
		if i < 0 || i+1 >= len(b.tabs) {
			t.Fatal("no duplicate")
		}
		if tier, ok := b.tabs[i+1].js.get("127.0.0.1"); !ok || tier != profile.JSFirstParty {
			t.Errorf("duplicate tier %v, %v", tier, ok)
		}
		n := len(b.tabs)
		before := map[*tab]bool{}
		for _, x := range b.tabs {
			before[x] = true
		}
		for _, e := range b.pageMenuEntries(orig, engine.ContextMenu{ImageURL: srv.URL + "/img.png", FrameURL: srv.URL + "/"}) {
			if e.label == "Open image in new tab" {
				e.act()
			}
		}
		if len(b.tabs) != n+1 {
			t.Fatalf("image tab not opened (%d tabs)", len(b.tabs))
		}
		var img *tab
		for _, x := range b.tabs {
			if !before[x] {
				img = x
			}
		}
		if tier, ok := img.js.get("127.0.0.1"); !ok || tier != profile.JSFirstParty {
			t.Errorf("image tab tier %v, %v", tier, ok)
		}
	})
}

// firstPartyTitle reports a title set by the inline and same-site
// scripts only (the window adds its own suffix).
func firstPartyTitle(s string) bool {
	return strings.HasPrefix(s, "RAN SAME") && !strings.Contains(s, "THIRD")
}
