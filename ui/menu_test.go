package ui

import (
	"image/color"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// startMenuUI runs the browser on win and returns it once its loop runs.
func startMenuUI(t *testing.T, cfg Config) (*Browser, chan error) {
	t.Helper()
	bc := make(chan *Browser, 1)
	done := make(chan error, 1)
	go func() { done <- run(cfg, func(b *Browser) { bc <- b }) }()
	select {
	case b := <-bc:
		return b, done
	case <-time.After(10 * time.Second):
		t.Fatal("browser did not start")
	}
	return nil, nil
}

// onUI runs fn on the UI goroutine and waits for it.
func onUI(t *testing.T, b *Browser, fn func()) {
	t.Helper()
	ok := make(chan struct{})
	b.postUser(func() { fn(); close(ok) })
	select {
	case <-ok:
	case <-time.After(uiWait):
		t.Fatal("UI loop stuck")
	}
}

func quitUI(t *testing.T, win *fancyWindow, done chan error) {
	t.Helper()
	win.Inject(platform.KeyEvent{Key: "q", Mods: accelMod(), Down: true})
	win.Inject(platform.KeyEvent{Key: "q", Mods: accelMod()})
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not quit")
	}
}

func click(win *fancyWindow, x, y int) {
	win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
}

func pressKey(win *fancyWindow, k string, m platform.Mods) {
	win.Inject(platform.KeyEvent{Key: k, Mods: m, Down: true})
	win.Inject(platform.KeyEvent{Key: k, Mods: m})
}

func TestMenuButtonKeyboardAndOutsideClick(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Menu test</title><body style="margin:0;height:100vh;background:rgb(200,0,0)" onclick="document.title='clicked'">x`))
	}))
	defer srv.Close()
	win := newFancy(900, 600, 1)
	prof := profile.OpenInMemory()
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	waitUntil(t, "title", func() bool { return strings.HasPrefix(win.Title(), "Menu test") })
	red := color.RGBA{200, 0, 0, 255}
	probeX, probeY := 900-6-int(menuW)+6, 150 // inside the menu, left padding
	waitUntil(t, "page drawn", func() bool { return win.Image().RGBAAt(probeX, probeY) == red })

	// the ☰ button opens the menu over the page
	mb := geomCenter(900-6-btnW/2, tabH+toolH/2)
	click(win, mb[0], mb[1])
	waitUntil(t, "menu drawn", func() bool { return win.Image().RGBAAt(probeX, probeY) == (color.RGBA{255, 255, 255, 255}) })
	waitUntil(t, "menu state", func() bool { return popKind(t, b) == popupMenu })
	time.Sleep(100 * time.Millisecond)
	saveShot(t, win, "menu.png")

	// Escape closes it and the page is repainted
	pressKey(win, "Escape", 0)
	waitUntil(t, "menu closed", func() bool { return win.Image().RGBAAt(probeX, probeY) == red })

	// zoom + in the menu (mouse), the menu stays open
	click(win, mb[0], mb[1])
	waitUntil(t, "menu drawn", func() bool { return win.Image().RGBAAt(probeX, probeY) != red })
	var zx, zy int
	onUI(t, b, func() {
		items := b.popupItems()
		_, rows := b.popupRect(items)
		for i, it := range items {
			if it.kind == itemZoom {
				zp := zoomParts(rows[i])
				zx, zy = int(zp[2].Min.X+15), int(zp[2].Min.Y+13)
			}
		}
	})
	click(win, zx, zy)
	waitUntil(t, "zoom 110%", func() bool {
		var z int
		onUI(t, b, func() { z = b.zoomPercent() })
		return z == 110
	})
	if popKind(t, b) != popupMenu {
		t.Fatalf("menu closed by the zoom button")
	}

	// a click outside closes the menu and does not reach the page
	click(win, 100, 300)
	waitUntil(t, "menu closed by outside click", func() bool { return win.Image().RGBAAt(probeX, probeY) == red })
	time.Sleep(300 * time.Millisecond)
	if strings.HasPrefix(win.Title(), "clicked") {
		t.Fatalf("outside click reached the page")
	}
	click(win, 100, 300) // without a menu it does
	waitUntil(t, "page click", func() bool { return strings.HasPrefix(win.Title(), "clicked") })

	// Alt+F opens with the keyboard focus on "New tab"; Enter runs it
	pressKey(win, "f", platform.ModAlt)
	waitUntil(t, "Alt+F focus on New tab", func() bool { return popFocus(t, b) == "newtab" })
	pressKey(win, "Enter", 0)
	waitUntil(t, "new tab", func() bool { return strings.HasPrefix(win.Title(), "New Tab") })
	var n int
	// (and the new tab loaded: a blank tab still loading is not reused;
	// loadStart tells that its load has started, loading stays false
	// until the engine reports it)
	waitUntil(t, "two tabs", func() bool {
		loaded := false
		onUI(t, b, func() { c := b.cur(); n = len(b.tabs); loaded = c != nil && !c.loadStart.IsZero() && !c.loading })
		return n == 2 && loaded
	})
	if n != 2 {
		t.Fatalf("%d tabs", n)
	}

	// End, Up → Settings; Enter reuses the blank tab for about:settings
	pressKey(win, "F10", 0)
	pressKey(win, "End", 0)
	pressKey(win, "ArrowUp", 0)
	waitUntil(t, "focus on Settings after End, Up", func() bool { return popFocus(t, b) == "settings" })
	pressKey(win, "Enter", 0)
	waitUntil(t, "settings page", func() bool { return strings.HasPrefix(win.Title(), "Settings") })
	onUI(t, b, func() { n = len(b.tabs) })
	if n != 2 {
		t.Fatalf("Settings opened a tab instead of reusing the blank one: %d tabs", n)
	}
	// from another tab, Settings switches to the existing settings tab
	onUI(t, b, func() { b.switchTab(0); b.openSettings("about:settings") })
	var active int
	onUI(t, b, func() { active, n = b.active, len(b.tabs) })
	if active != 1 || n != 2 {
		t.Fatalf("Settings: active %d of %d tabs, want the existing settings tab", active, n)
	}
	quitUI(t, win, done)
}

func popKind(t *testing.T, b *Browser) (k popupKind) {
	onUI(t, b, func() { k = b.pop.kind })
	return k
}

func popFocus(t *testing.T, b *Browser) (id string) {
	onUI(t, b, func() {
		if items := b.popupItems(); b.pop.focus >= 0 && b.pop.focus < len(items) {
			id = items[b.pop.focus].id
		}
	})
	return id
}

func geomCenter(x, y float64) [2]int { return [2]int{int(x), int(y)} }

func TestSiteInfoToggleJavaScript(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Script off</title><body style="background:#eee"><script>document.title = "Script on"</script><noscript>no script</noscript>`))
	}))
	defer srv.Close()
	win := newFancy(900, 600, 1)
	prof := profile.OpenInMemory()
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	waitUntil(t, "script ran", func() bool { return strings.HasPrefix(win.Title(), "Script on") })
	site := "http://127.0.0.1"

	// the site icon left of the address opens the popup
	click(win, int(addrX+16), int(tabH+toolH/2))
	var jsRow [2]int
	waitUntil(t, "site info open", func() bool {
		var ok bool
		onUI(t, b, func() {
			ok = b.pop.kind == popupSiteInfo
			items := b.popupItems()
			_, rows := b.popupRect(items)
			for i, it := range items {
				if it.id == "js" {
					jsRow = [2]int{int(rows[i].Min.X + 60), int(rows[i].Min.Y + rows[i].H()/2)}
				}
			}
		})
		return ok && jsRow[1] > 0
	})
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "siteinfo.png")

	// block JavaScript for the site: stored as an override, page reloads
	click(win, jsRow[0], jsRow[1])
	waitUntil(t, "reloaded without scripts", func() bool { return strings.HasPrefix(win.Title(), "Script off") })
	if ss, _ := prof.Prefs().Site(site); ss.JavaScript != profile.ToggleBlock {
		t.Fatalf("site settings after blocking: %+v (sites %+v)", ss, prof.Prefs().Sites())
	}
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "siteinfo-js-blocked.png")
	// allowing again equals the global default: the override goes away
	click(win, jsRow[0], jsRow[1])
	waitUntil(t, "reloaded with scripts", func() bool { return strings.HasPrefix(win.Title(), "Script on") })
	if ss, ok := prof.Prefs().Site(site); ok {
		t.Fatalf("override kept after re-allowing: %+v", ss)
	}
	// keyboard: Down moves through the toggles, Escape closes
	pressKey(win, "ArrowDown", 0)
	waitUntil(t, "focus on the JavaScript toggle", func() bool { return popFocus(t, b) == "js" })
	pressKey(win, "Escape", 0)
	waitUntil(t, "Escape closes the site info popup", func() bool { return popKind(t, b) == popupNone })
	// internal pages: no toggles
	onUI(t, b, func() {
		b.cur().url = "about:settings"
		b.openPopup(popupSiteInfo, false)
		for _, it := range b.popupItems() {
			if it.kind == itemToggle {
				t.Errorf("toggle %q on an internal page", it.id)
			}
		}
		b.closePopup()
	})
	quitUI(t, win, done)
}

// The ☰ menu offers the password manager right above the history, as
// Chromium does, and it opens about:passwords.
func TestMenuPasswordsEntry(t *testing.T) {
	prof := profile.OpenInMemory()
	defer prof.Close()
	win := newFancy(900, 500, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: "about:blank", Profile: prof, Quiet: true})
	var act func()
	onUI(t, b, func() {
		items := b.menuItems()
		for i, it := range items {
			if it.id != "passwords" {
				continue
			}
			if it.label != "Passwords" || i+1 >= len(items) || items[i+1].id != "history" {
				t.Errorf("passwords row %+v at %d, next %v", it, i, items[min(i+1, len(items)-1)].id)
			}
			act = it.act
		}
	})
	if act == nil {
		t.Fatal("no Passwords entry in the menu")
	}
	onUI(t, b, func() { b.openPopup(popupMenu, false); act() })
	waitUntil(t, "about:passwords", func() bool {
		u := ""
		onUI(t, b, func() {
			if c := b.cur(); c != nil {
				u = c.url
			}
		})
		return strings.HasPrefix(u, "about:passwords")
	})
	quitUI(t, win, done)
}

func TestAssistShortcutLocalized(t *testing.T) {
	old := i18n.Current()
	t.Cleanup(func() { i18n.SetLanguage(old) })
	i18n.SetLanguage(i18n.French)
	got := assistShortcut()
	want := accelLabel(true, "Y")
	if got != want {
		t.Errorf("assistShortcut() in French = %q, want %q", got, want)
	}
	if runtime.GOOS != "darwin" && got != "Ctrl+Maj+Y" {
		t.Errorf("assistShortcut() in French = %q, want Ctrl+Maj+Y", got)
	}
}
