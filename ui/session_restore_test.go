package ui

import (
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// sessionShot writes the window image to $UI_SHOT_DIR/name (visual
// checks; nothing without the variable).
func sessionShot(h *uiHarness, name string) {
	dir := os.Getenv("UI_SHOT_DIR")
	if dir == "" {
		return
	}
	time.Sleep(300 * time.Millisecond)
	h.call(func() { h.b.dirtyCh, h.b.dirtyPg = true, true })
	time.Sleep(100 * time.Millisecond)
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		h.t.Log(err)
		return
	}
	defer f.Close()
	png.Encode(f, h.win.Image())
}

// reqLog is a test server that records the requests it served.
type reqLog struct {
	mu   sync.Mutex
	reqs []string // "METHOD /path"
}

func (l *reqLog) add(r *http.Request) {
	l.mu.Lock()
	l.reqs = append(l.reqs, r.Method+" "+r.URL.Path)
	l.mu.Unlock()
}

func (l *reqLog) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, r := range l.reqs {
		if r == s {
			n++
		}
	}
	return n
}

// sessionServer serves "<title>T/path</title>" pages and logs requests
// (favicon requests are not logged).
func sessionServer(t *testing.T) (*httptest.Server, *reqLog) {
	l := &reqLog{}
	var formOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/favicon.ico" {
			http.NotFound(w, r)
			return
		}
		l.add(r)
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "no-store")
		switch r.URL.Path {
		case "/form":
			auto := false // the first visit submits the form
			formOnce.Do(func() { auto = true })
			onload := ""
			if auto {
				onload = ` onload="document.forms[0].submit()"`
			}
			fmt.Fprintf(w, `<title>T/form</title><body%s><form method="post" action="/submit"><input name="q" value="1"></form>`, onload)
		case "/bf":
			fmt.Fprint(w, `<title>T/bf</title><script>addEventListener('pageshow', function(e) { document.title = 'bf ' + e.persisted })</script>`)
		default:
			fmt.Fprintf(w, "<title>T%s</title>%s", r.URL.Path, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, l
}

func openSessionProfile(t *testing.T, dir string, mode string) *profile.Profile {
	t.Helper()
	prof, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	prof.Prefs().Update(func(p *profile.Prefs) { p.StartupMode = mode })
	return prof
}

// Only the active tab of a restored session loads; the others are
// restored discarded with their saved title and stored favicon, and load
// (with no notice) when first activated.
func TestSessionRestoreLazy(t *testing.T) {
	srv, log := sessionServer(t)
	dir := t.TempDir()
	prof := openSessionProfile(t, dir, profile.StartupRestore)
	defer prof.Close()
	icon := make([]byte, profile.FaviconSize*profile.FaviconSize*4)
	for i := range icon {
		icon[i] = 0xff
	}
	prof.Favicons().Put(favOrigin(srv.URL+"/a"), icon)
	var s profile.Session
	for _, p := range []string{"/a", "/b", "/c"} {
		s.Tabs = append(s.Tabs, profile.SessionTab{URL: srv.URL + p, Title: "Saved " + p})
	}
	s.Active = 1
	if err := prof.SaveSession(s); err != nil {
		t.Fatal(err)
	}
	h := startUIWith(t, Config{Profile: prof})
	waitUntil(t, "active tab loaded", func() bool { return log.count("GET /b") == 1 })
	h.waitTitle("T/b")
	time.Sleep(300 * time.Millisecond)
	sessionShot(h, "session-restored-lazy.png")
	if log.count("GET /a") != 0 || log.count("GET /c") != 0 {
		t.Fatalf("background tabs loaded: %v", log.reqs)
	}
	h.call(func() {
		if len(h.b.tabs) != 3 || h.b.active != 1 {
			t.Fatalf("tabs %d active %d", len(h.b.tabs), h.b.active)
		}
		a := h.b.tabs[0]
		if a.x.disc == nil || !a.x.disc.restored || a.title != "Saved /a" || a.url != srv.URL+"/a" || a.icon == nil {
			t.Errorf("restored background tab: disc %+v title %q url %q icon %v", a.x.disc, a.title, a.url, a.icon != nil)
		}
		if _, _, state := h.b.cardLines(h.b.painter(nil), a); state != "" {
			t.Errorf("hover card of a restored tab: %q", state)
		}
		h.b.switchTab(0)
	})
	waitUntil(t, "tab loaded on activation", func() bool { return log.count("GET /a") == 1 })
	h.waitTitle("T/a")
	h.call(func() {
		if h.b.tx.toast != "" {
			t.Errorf("toast on activation: %q", h.b.tx.toast)
		}
		if h.b.tabs[2].x.disc == nil {
			t.Error("third tab loaded")
		}
	})
	h.quit()
	// the tab not loaded yet is saved as it was
	if s := prof.LoadSession(); len(s.Tabs) != 3 || s.Tabs[2].URL != srv.URL+"/c" || s.Tabs[2].Title != "Saved /c" {
		t.Errorf("saved again: %+v", s)
	}
}

// startUIWindows starts a browser that can open more (headless) windows,
// recording the size each was opened with.
func startUIWindows(t *testing.T, cfg Config) (*uiHarness, *[]image.Point, *sync.Mutex) {
	t.Helper()
	h := &uiHarness{t: t, win: headless.New(800, 600), done: make(chan error, 1)}
	cfg.Window, cfg.Width, cfg.Height, cfg.Scripting, cfg.Quiet = h.win, 800, 530, true, true
	var mu sync.Mutex
	var sizes []image.Point
	started := make(chan *Browser, 1)
	go func() {
		h.done <- run(cfg, func(b *Browser) {
			b.app.newWin = func(title string, w, hh int) (platform.Window, error) {
				mu.Lock()
				sizes = append(sizes, image.Pt(w, hh))
				mu.Unlock()
				return headless.New(w, hh), nil
			}
			started <- b
		})
	}()
	h.b = <-started
	t.Cleanup(func() {
		h.b.app.quitAll()
		h.quit()
	})
	return h, &sizes, &mu
}

// Every window of a saved session opens again with its size, tabs and
// groups; the session written at exit has them all again.
func TestSessionRestoreWindows(t *testing.T) {
	srv, log := sessionServer(t)
	dir := t.TempDir()
	prof := openSessionProfile(t, dir, profile.StartupRestore)
	defer prof.Close()
	st := profile.SessionState{Windows: []profile.SessionWindow{
		{Session: profile.Session{Tabs: []profile.SessionTab{{URL: srv.URL + "/w1a"}, {URL: srv.URL + "/w1b", Group: 1}}, Groups: []profile.SessionGroup{{Title: "Work", Color: "red"}}}},
		{Session: profile.Session{Tabs: []profile.SessionTab{{URL: srv.URL + "/w2a"}, {URL: srv.URL + "/w2b", Group: 1}}, Active: 1,
			Groups: []profile.SessionGroup{{Title: "Fun", Color: "green"}}}, Width: 640, Height: 400},
	}}
	if err := prof.SaveSessionState(st); err != nil {
		t.Fatal(err)
	}
	h, sizes, mu := startUIWindows(t, Config{Profile: prof})
	waitUntil(t, "two windows", func() bool { return h.b.app.count() == 2 })
	waitUntil(t, "active tabs loaded", func() bool { return log.count("GET /w1a") == 1 && log.count("GET /w2b") == 1 })
	time.Sleep(200 * time.Millisecond)
	if log.count("GET /w1b") != 0 || log.count("GET /w2a") != 0 {
		t.Errorf("background tabs loaded: %v", log.reqs)
	}
	mu.Lock()
	if len(*sizes) != 1 || (*sizes)[0] != image.Pt(640, 400+int(chromeH)) {
		t.Errorf("window sizes %v", *sizes)
	}
	mu.Unlock()
	var w2 *Browser
	for _, w := range h.b.app.windows() {
		if w != h.b {
			w2 = w
		}
	}
	done := make(chan struct{})
	w2.postUser(func() {
		defer close(done)
		if len(w2.tabs) != 2 || w2.active != 1 || w2.tabs[1].x.group == nil || w2.tabs[1].x.group.title != "Fun" {
			t.Errorf("second window: %d tabs, active %d", len(w2.tabs), w2.active)
		}
	})
	<-done
	h.call(func() {
		if len(h.b.tabs) != 2 || h.b.tabs[1].x.group == nil || h.b.tabs[1].x.group.title != "Work" {
			t.Errorf("first window: %d tabs", len(h.b.tabs))
		}
	})
	// the session file has both windows while they run
	waitUntil(t, "session written", func() bool {
		ok := false
		h.call(func() {
			h.b.set.sessAt = time.Time{}
			h.b.saveSession(true)
		})
		got := prof.LoadSessionState()
		ok = len(got.Windows) == 2 && len(got.Windows[1].Tabs) == 2 && got.Windows[1].Width == 640
		return ok
	})
	// closing the second window makes it a recently closed window, which
	// Ctrl+Shift+T reopens
	w2.postUser(func() { w2.quit = true })
	waitUntil(t, "window closed", func() bool { return h.b.app.count() == 1 })
	h.call(func() {
		ws := h.b.closedWindows()
		if len(ws) != 1 || len(ws[0].Tabs) != 2 {
			t.Fatalf("closed windows: %+v", ws)
		}
		h.b.reopenClosedTab()
	})
	waitUntil(t, "window reopened", func() bool { return h.b.app.count() == 2 })
	h.call(func() {
		if len(h.b.closedWindows()) != 0 {
			t.Error("reopened window still listed")
		}
	})
}

// Without a way to open windows, the tabs of every saved window come
// back in the one window, with their groups.
func TestSessionRestoreWindowsMerged(t *testing.T) {
	srv, _ := sessionServer(t)
	prof := openSessionProfile(t, t.TempDir(), profile.StartupRestore)
	defer prof.Close()
	st := profile.SessionState{Windows: []profile.SessionWindow{
		{Session: profile.Session{Tabs: []profile.SessionTab{{URL: srv.URL + "/a"}}}},
		{Session: profile.Session{Tabs: []profile.SessionTab{{URL: srv.URL + "/b", Group: 1}}, Groups: []profile.SessionGroup{{Title: "G"}}}},
	}}
	if err := prof.SaveSessionState(st); err != nil {
		t.Fatal(err)
	}
	h := startUIWith(t, Config{Profile: prof})
	h.waitTitle("T/a")
	h.call(func() {
		if len(h.b.tabs) != 2 || h.b.tabs[1].url != srv.URL+"/b" || h.b.tabs[1].x.group == nil || h.b.tabs[1].x.disc == nil {
			t.Errorf("merged tabs: %d", len(h.b.tabs))
		}
	})
}

// A session that ended uncleanly comes back without loading any tab:
// a new tab page in front and the infobar, whose button shows the last
// active tab. A clean exit clears the running mark.
func TestSessionCrashRecovery(t *testing.T) {
	srv, log := sessionServer(t)
	dir := t.TempDir()
	prof := openSessionProfile(t, dir, profile.StartupRestore)
	defer prof.Close()
	st := profile.SessionState{Running: true, Windows: []profile.SessionWindow{
		{Session: profile.Session{Tabs: []profile.SessionTab{{URL: srv.URL + "/a", Title: "A"}, {URL: srv.URL + "/b", Title: "B"}}, Active: 1}},
	}}
	if err := prof.SaveSessionState(st); err != nil {
		t.Fatal(err)
	}
	h := startUIWith(t, Config{Profile: prof})
	var target *tab
	h.call(func() {
		if h.b.sbar == nil || h.b.sbar.kind != sessionBarCrash {
			t.Fatalf("no crash infobar: %+v", h.b.sbar)
		}
		if len(h.b.tabs) != 3 || !isNewTabURL(h.b.cur().url) {
			t.Fatalf("tabs %d, active %q", len(h.b.tabs), h.b.cur().url)
		}
		target = h.b.sbar.target
		if target == nil || target.url != srv.URL+"/b" || target.x.disc == nil {
			t.Fatalf("target %+v", target)
		}
		if h.b.ch <= int(chromeH*h.b.scale) {
			t.Errorf("chrome height %d without the bar", h.b.ch)
		}
	})
	time.Sleep(300 * time.Millisecond)
	if len(log.reqs) != 0 {
		t.Fatalf("tabs loaded after a crash: %v", log.reqs)
	}
	sessionShot(h, "session-crash-infobar.png")
	// the running mark is written at once (a second crash is detected)
	waitUntil(t, "running mark", func() bool { return prof.LoadSessionState().Running })
	h.call(func() { h.b.activateChrome("sessbarbtn") })
	waitUntil(t, "last tab shown", func() bool { return log.count("GET /b") == 1 })
	h.call(func() {
		if h.b.sbar != nil || h.b.cur() != target || len(h.b.tabs) != 2 {
			t.Errorf("after the button: bar %v, %d tabs", h.b.sbar != nil, len(h.b.tabs))
		}
	})
	h.quit()
	if got := prof.LoadSessionState(); got.Running || len(got.Windows) != 1 || len(got.Windows[0].Tabs) != 2 {
		t.Errorf("after a clean exit: %+v", got)
	}
}

// In the other startup modes a crashed session is offered by the
// infobar; its button restores the tabs (only the active one loads).
func TestSessionCrashOffer(t *testing.T) {
	srv, log := sessionServer(t)
	prof := openSessionProfile(t, t.TempDir(), profile.StartupBlank)
	defer prof.Close()
	st := profile.SessionState{Running: true, Windows: []profile.SessionWindow{
		{Session: profile.Session{Tabs: []profile.SessionTab{{URL: srv.URL + "/a"}, {URL: srv.URL + "/b"}}}},
	}}
	if err := prof.SaveSessionState(st); err != nil {
		t.Fatal(err)
	}
	h := startUIWith(t, Config{Profile: prof})
	h.call(func() {
		if h.b.sbar == nil || h.b.sbar.kind != sessionBarOffer || len(h.b.tabs) != 1 {
			t.Fatalf("offer bar %+v, %d tabs", h.b.sbar, len(h.b.tabs))
		}
	})
	sessionShot(h, "session-crash-offer.png")
	h.call(func() { h.b.sessionBarAction("sessbarbtn") })
	waitUntil(t, "active tab loaded", func() bool { return log.count("GET /a") == 1 })
	time.Sleep(200 * time.Millisecond)
	h.call(func() {
		if h.b.sbar != nil || len(h.b.tabs) != 2 || log.count("GET /b") != 0 { // the blank start tab gave way
			t.Errorf("restored: bar %v, %d tabs, %v", h.b.sbar != nil, len(h.b.tabs), log.reqs)
		}
	})
}

// Recently closed tabs survive a restart (any startup mode) and reopen
// with their back/forward list.
func TestClosedTabsPersist(t *testing.T) {
	srv, _ := sessionServer(t)
	dir := t.TempDir()
	prof := openSessionProfile(t, dir, profile.StartupBlank)
	h := startUIWith(t, Config{Profile: prof, Home: srv.URL + "/a"})
	h.waitTitle("T/a")
	h.call(func() { h.b.navigateInput(h.b.cur(), srv.URL+"/b") })
	h.waitTitle("T/b")
	waitUntil(t, "session history cached", func() bool {
		ok := false
		h.call(func() { ok = len(h.b.cur().x.sess) == 2 })
		return ok
	})
	h.call(func() {
		h.b.newTab(srv.URL + "/c")
		h.b.closeTab(0)
	})
	h.waitTitle("T/c")
	h.quit()
	prof.Close()

	prof2 := openSessionProfile(t, dir, profile.StartupBlank)
	defer prof2.Close()
	h2 := startUIWith(t, Config{Profile: prof2})
	h2.call(func() {
		if len(h2.b.fx.closed) != 1 || h2.b.fx.closed[0].url != srv.URL+"/b" || len(h2.b.fx.closed[0].sess) != 2 {
			t.Fatalf("closed tabs after restart: %+v", h2.b.fx.closed)
		}
		if !h2.b.canReopenClosed() {
			t.Error("nothing to reopen")
		}
	})
	h2.key("T", "", accelMod()|platform.ModShift)
	h2.waitTitle("T/b")
	waitUntil(t, "back enabled", func() bool {
		bk := false
		h2.call(func() { bk = h2.b.cur().back })
		return bk
	})
	h2.call(func() { h2.b.cur().page.Back() })
	h2.waitTitle("T/a")
}

// The ☰ menu has "Recently closed", listing closed windows and tabs.
func TestRecentlyClosedMenu(t *testing.T) {
	srv, _ := sessionServer(t)
	h := startUIWith(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/a"})
	h.waitTitle("T/a")
	h.call(func() {
		h.b.newTab(srv.URL + "/b")
		h.b.app.mu.Lock()
		h.b.app.closedWins = []profile.ClosedWindow{{SessionWindow: profile.SessionWindow{Session: profile.Session{Tabs: []profile.SessionTab{{URL: srv.URL + "/w", Title: "Win"}}}}, ClosedAt: 1}}
		h.b.app.mu.Unlock()
	})
	h.waitTitle("T/b")
	h.call(func() {
		h.b.closeTab(0)
		h.b.openPopup(popupMenu, false)
	})
	sessionShot(h, "session-menu.png")
	h.call(func() {
		h.b.closePopup()
		var found bool
		for _, it := range h.b.menuItems() {
			if it.id == "recentlyclosed" {
				found = true
				it.act()
			}
		}
		if !found {
			t.Fatal("no Recently closed item")
		}
	})
	sessionShot(h, "session-recently-closed-menu.png")
	h.call(func() {
		m := h.b.fx.menu
		// "Reopen closed tab" (Ctrl+Shift+T) and a separator head the list
		if m == nil || len(m.entries) != 4 || m.entries[0].label != "Reopen closed tab" || !m.entries[1].sep ||
			!strings.Contains(m.entries[2].label, "Win") || m.entries[3].label != "T/a" {
			var labels []string
			if m != nil {
				for _, e := range m.entries {
					labels = append(labels, e.label)
				}
			}
			t.Fatalf("menu rows %q", labels)
		}
		// the tab was closed after the window: Ctrl+Shift+T takes it first
		h.b.closeMenus()
		h.b.reopenClosedTab()
	})
	h.waitTitle("T/a")
	h.call(func() {
		if len(h.b.closedWindows()) != 1 || len(h.b.fx.closed) != 0 {
			t.Errorf("after reopening the tab: %d windows, %d tabs", len(h.b.closedWindows()), len(h.b.fx.closed))
		}
		h.b.reopenClosedTab() // the window: no windows here, so its tabs join this one
	})
	waitUntil(t, "window's tab reopened", func() bool {
		n := 0
		h.call(func() { n = len(h.b.tabs) })
		return n == 3
	})
}

// Restoring a session never sends a form again: the form result's URL
// loads with a GET, and a tab showing a form result is not discarded.
func TestSessionRestoreNoPostResubmit(t *testing.T) {
	srv, log := sessionServer(t)
	dir := t.TempDir()
	prof := openSessionProfile(t, dir, profile.StartupRestore)
	h := startUIWith(t, Config{Profile: prof, Home: srv.URL + "/form"})
	h.waitTitle("T/submit")
	waitUntil(t, "post in session history", func() bool {
		ok := false
		h.call(func() {
			c := h.b.cur()
			ok = len(c.x.sess) == 2 && c.x.sessIdx == 1 && c.x.sess[1].Post
		})
		return ok
	})
	h.call(func() {
		post := h.b.cur()
		h.b.newTab(srv.URL + "/other")
		if h.b.discardable(post, h.b.memSaverPrefs()) {
			t.Error("a form result is discardable")
		}
	})
	h.waitTitle("T/other")
	h.call(func() { h.b.switchTab(0) })
	h.quit()
	prof.Close()
	if n := log.count("POST /submit"); n != 1 {
		t.Fatalf("%d POSTs before the restart", n)
	}
	prof2 := openSessionProfile(t, dir, profile.StartupRestore)
	defer prof2.Close()
	h2 := startUIWith(t, Config{Profile: prof2})
	waitUntil(t, "restored with a GET", func() bool { return log.count("GET /submit") == 1 })
	h2.call(func() { h2.b.cur().page.Back() })
	waitUntil(t, "back to the form page", func() bool { return log.count("GET /form") == 2 })
	h2.call(func() { h2.b.switchTab(1) })
	waitUntil(t, "other tab", func() bool { return log.count("GET /other") == 2 })
	time.Sleep(300 * time.Millisecond)
	if n := log.count("POST /submit"); n != 1 {
		t.Errorf("the restore sent the form again (%d POSTs): %v", n, log.reqs)
	}
}

// A discarded tab's back/forward cache goes with its page: Back after it
// reloads fetches the previous page again (pageshow persisted false),
// where it came from the cache before.
func TestDiscardDropsBFCache(t *testing.T) {
	srv, log := sessionServer(t)
	h := startUIWith(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/bf"})
	h.waitTitle("bf false")
	h.call(func() { h.b.navigateInput(h.b.cur(), srv.URL+"/next") })
	h.waitTitle("T/next")
	h.call(func() { h.b.cur().page.Back() })
	h.waitTitle("bf true") // from the back/forward cache
	h.call(func() { h.b.cur().page.Forward() })
	h.waitTitle("T/next")
	waitUntil(t, "session history cached", func() bool {
		ok := false
		h.call(func() { ok = len(h.b.cur().x.sess) == 2 && h.b.cur().x.sessIdx == 1 })
		return ok
	})
	var first *tab
	h.call(func() {
		first = h.b.cur()
		h.b.newTab(srv.URL + "/other")
	})
	h.waitTitle("T/other")
	h.call(func() {
		if !h.b.discardTab(first) {
			t.Fatal("discard not started")
		}
	})
	waitUntil(t, "discarded", func() bool {
		d := false
		h.call(func() { d = first.x.disc != nil })
		return d
	})
	n := log.count("GET /bf")
	h.call(func() { h.b.switchTab(h.b.tabIndex(first)) })
	h.waitTitle("T/next")
	waitUntil(t, "back enabled", func() bool {
		bk := false
		h.call(func() { bk = first.back })
		return bk
	})
	h.call(func() { first.page.Back() })
	h.waitTitle("bf false")
	if log.count("GET /bf") != n+1 {
		t.Errorf("Back after the discard did not fetch the page")
	}
}
