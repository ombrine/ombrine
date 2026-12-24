package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/contentblock"
	"browser/platform"
	"browser/profile"
)

// Zap mode keeps zapping until left; Backspace takes the latest zap
// back. The shield popup offers zap mode, the cookie-banner switch and
// "Pause blocking everywhere".
func TestZapModeAndShieldPause(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Zap</title><body style="margin:0;font:16px sans-serif" onclick="document.title='page clicked'">
<div id=a style="margin:16px 24px;width:400px;height:80px;background:#fc0">Overlay one</div>
<div id=b style="margin:16px 24px;width:400px;height:80px;background:#f80">Overlay two</div>
<p style="margin:16px 24px">Text <img src="http://ads.test/x.png" width=10 height=10></p></body>`))
	}))
	defer srv.Close()
	prof := profile.OpenInMemory()
	pol := contentblock.PolicyFromPrefs(prof.Prefs())
	svc := contentblock.New(contentblock.Options{Rules: "||ads.test^\n", Policy: &pol})
	win := newFancy(1000, 700, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true, ContentBlock: svc})
	defer quitUI(t, win, done)
	waitUntil(t, "page", func() bool { return strings.HasPrefix(win.Title(), "Zap") })
	waitUntil(t, "blocked", func() bool {
		n := 0
		onUI(t, b, func() { n, _, _ = b.cur().page.ContentBlocking() })
		return n == 1
	})
	// the shield popup's rows
	ids := func() map[string]popItem {
		m := map[string]popItem{}
		onUI(t, b, func() {
			b.openPopup(popupShield, false)
			for _, it := range b.popupItems() {
				m[it.id] = it
			}
		})
		return m
	}
	m := ids()
	for _, id := range []string{"cbzap", "cbcookies", "cbpause15", "cbpause"} {
		if _, ok := m[id]; !ok {
			t.Errorf("shield popup: no %s row", id)
		}
	}
	if m["cbcookies"].on {
		t.Error("cookie banners hidden by default")
	}
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "shield-popup-depth.png")
	// cookie banners: the switch turns the cookie lists on in the profile
	onUI(t, b, func() { m["cbcookies"].act() })
	if !contentblock.HidesCookieBanners(prof.Prefs().Get().BlockLists) {
		t.Errorf("cookie lists not chosen: %v", prof.Prefs().Get().BlockLists)
	}
	it := ids()["cbcookies"]
	onUI(t, b, func() { it.act() })
	if contentblock.HidesCookieBanners(prof.Prefs().Get().BlockLists) {
		t.Errorf("cookie lists still chosen: %v", prof.Prefs().Get().BlockLists)
	}
	// zap mode
	var ch int
	onUI(t, b, func() {
		b.closePopup()
		ch = b.ch
		b.startZap(b.cur())
	})
	zapped := func() int {
		n := 0
		onUI(t, b, func() { n = b.epick.zapped })
		return n
	}
	win.Inject(platform.MouseEvent{X: 100, Y: ch + 50, Kind: platform.MouseMove})
	waitUntil(t, "hover", func() bool {
		ok := false
		onUI(t, b, func() { ok = b.epick.hover.OK })
		return ok
	})
	time.Sleep(100 * time.Millisecond)
	saveShot(t, win, "zap-mode.png")
	click(win, 100, ch+50)
	waitUntil(t, "first zap", func() bool { return zapped() == 1 })
	click(win, 100, ch+50) // the second overlay moved up into the first one's place
	waitUntil(t, "second zap", func() bool { return zapped() == 2 })
	onUI(t, b, func() {
		if !b.epick.on || !b.epick.zap {
			t.Error("zap mode left after zapping")
		}
	})
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "zap-mode-2.png")
	pressKey(win, "Backspace", 0)
	waitUntil(t, "undo", func() bool { return zapped() == 1 })
	pressKey(win, "Escape", 0)
	// the key goes through the window's event queue: wait for it
	waitUntil(t, "Esc leaves zap mode", func() bool {
		on := true
		onUI(t, b, func() { on = b.epick.on })
		return !on
	})
	if strings.HasPrefix(win.Title(), "page clicked") {
		t.Fatal("the page got a zap click")
	}
	// pause everywhere: the tab reloads unblocked; resume
	it = ids()["cbpause15"]
	onUI(t, b, func() { it.act() })
	state := func() (n int, en bool) {
		onUI(t, b, func() { n, en, _ = b.cur().page.ContentBlocking() })
		return
	}
	waitUntil(t, "paused reload", func() bool { n, en := state(); return n == 0 && !en })
	m = ids()
	if _, ok := m["cbresume"]; !ok || !strings.Contains(m["cbpaused"].label, "until") {
		t.Errorf("paused popup: %+v", m["cbpaused"])
	}
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "shield-paused.png")
	onUI(t, b, func() { m["cbresume"].act() })
	waitUntil(t, "resumed", func() bool { n, en := state(); return n == 1 && en })
	if p, _ := svc.Paused(); p {
		t.Error("still paused")
	}
}
