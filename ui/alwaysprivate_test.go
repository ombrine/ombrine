package ui

import (
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/download"
	"browser/engine"
	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// alwaysPrivateProfile opens an on-disk profile in a new directory with
// "Always open private windows" set to on.
func alwaysPrivateProfile(t *testing.T, on bool) (*profile.Profile, string) {
	t.Helper()
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	if err := prof.Prefs().Update(func(p *profile.Prefs) { p.AlwaysPrivate = on }); err != nil {
		t.Fatal(err)
	}
	return prof, dir
}

func alwaysPrivateServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/set" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "x", Path: "/", MaxAge: 3600})
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<title>Page " + r.URL.Path + "</title>hello"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newWindowOf waits for a window of b's run that is not in known.
func newWindowOf(t *testing.T, b *Browser, known ...*Browser) *Browser {
	t.Helper()
	var nw *Browser
	waitUntil(t, "new window", func() bool {
		for _, w := range b.app.windows() {
			isKnown := false
			for _, k := range known {
				isKnown = isKnown || w == k
			}
			if !isKnown {
				nw = w
				return true
			}
		}
		return false
	})
	return nw
}

func menuIDs(b *Browser) map[string]popItem {
	m := map[string]popItem{}
	for _, it := range b.menuItems() {
		if it.id != "" {
			m[it.id] = it
		}
	}
	return m
}

// With the setting on, the first window of a run is a private window
// (the run's private profile, private theme and label, nothing in the
// regular profile's history), Ctrl+N opens private windows, the menu
// offers "New private window" and "New regular window", and the latter
// opens a regular window with the regular profile. The setting is read
// at each new window: turned off, Ctrl+N opens a regular window again.
func TestAlwaysPrivateStartup(t *testing.T) {
	srv := alwaysPrivateServer(t)
	prof, _ := alwaysPrivateProfile(t, true)
	defer prof.Close()
	h := startTabs(t, Config{Profile: prof, Home: srv.URL + "/start"}, true)

	var pprof *profile.Profile
	h.on(func() {
		pprof = h.b.prof
		if !h.b.cfg.Private || !h.b.privateWindow() || h.b.prof == prof || !h.b.prof.Private() || h.b.app.prof != prof {
			t.Errorf("first window: private=%v privateWindow=%v own profile=%v run profile regular=%v",
				h.b.cfg.Private, h.b.privateWindow(), h.b.prof != prof, h.b.app.prof == prof)
		}
		if h.b.loader == h.b.app.loader {
			t.Error("the first private window uses the regular loader")
		}
		if h.b.chromeTheme() != &themePrivate || !h.b.privateLabelShown() {
			t.Errorf("private chrome: theme %s label %v", h.b.chromeTheme().Name, h.b.privateLabelShown())
		}
		if !strings.HasSuffix(h.b.windowTitleSuffix(), "(Private)") {
			t.Errorf("title suffix %q", h.b.windowTitleSuffix())
		}
	})
	h.waitFor("start page", func() bool { c := h.b.cur(); return c != nil && c.title == "Page /start" })
	if prof.History().Len() != 0 || pprof.History().Len() != 1 {
		t.Errorf("history: regular %d, private %d", prof.History().Len(), pprof.History().Len())
	}
	// bookmarks are the regular profile's (Firefox, Chromium)
	if !pprof.BookmarksShared() || pprof.Bookmarks() != prof.Bookmarks() {
		t.Error("the private window does not use the regular bookmarks")
	}

	// the menu: no plain "New window", a regular window on request
	var ids map[string]popItem
	h.on(func() { ids = menuIDs(h.b) })
	if _, ok := ids["newwindow"]; ok {
		t.Error(`"New window" shown while every new window is private`)
	}
	if it, ok := ids["newprivate"]; !ok || it.label != "New private window" || !strings.HasSuffix(it.hint, "Shift+N") && it.hint != "⇧⌘N" {
		t.Errorf("New private window: %+v", it)
	}
	if it, ok := ids["newregular"]; !ok || it.label != "New regular window" {
		t.Errorf("New regular window: %+v", it)
	}

	// Ctrl+N: a private window with the same private profile
	h.key("n", "n", accelMod())
	pw := newWindowOf(t, h.b, h.b)
	tabsOnUI(t, pw, func() {
		if !pw.cfg.Private || pw.prof != pprof {
			t.Errorf("Ctrl+N: private=%v same private profile=%v", pw.cfg.Private, pw.prof == pprof)
		}
	})

	// New regular window, from a private window too
	tabsOnUI(t, pw, func() { ids = menuIDs(pw) })
	if _, ok := ids["newregular"]; !ok {
		t.Fatal("no New regular window in a private window's menu")
	}
	tabsOnUI(t, pw, func() { ids["newregular"].act() })
	rw := newWindowOf(t, h.b, h.b, pw)
	tabsOnUI(t, rw, func() {
		if rw.cfg.Private || rw.prof != prof || rw.privateWindow() || rw.loader != h.b.app.loader {
			t.Errorf("regular window: private=%v regular profile=%v", rw.cfg.Private, rw.prof == prof)
		}
		ids = menuIDs(rw)
	})
	if _, ok := ids["newregular"]; !ok {
		t.Error("the regular window's menu lost New regular window while the setting is on")
	}

	// the setting changes from a private window's settings page, in the
	// regular profile; the next Ctrl+N follows it
	c := &engine.SettingsContext{Profile: pprof, Prefs: pprof.Prefs()}
	if html := string(renderAlwaysPrivate(c)); !strings.Contains(html, "Always open private windows") || !strings.Contains(html, " checked") {
		t.Errorf("settings row in a private window: %s", html)
	}
	if msg := alwaysPrivateAction(c, url.Values{"op": {"always"}}); !strings.Contains(msg, "regular windows") {
		t.Errorf("action message %q", msg)
	}
	if prof.Prefs().Get().AlwaysPrivate {
		t.Fatal("turning the setting off in a private window did not reach the regular profile")
	}
	tabsOnUI(t, rw, func() {
		ids = menuIDs(rw)
		if _, ok := ids["newwindow"]; !ok {
			t.Error(`"New window" missing with the setting off`)
		}
	})
	h.key("n", "n", accelMod())
	nw := newWindowOf(t, h.b, h.b, pw, rw)
	tabsOnUI(t, nw, func() {
		if nw.cfg.Private || nw.prof != prof {
			t.Error("Ctrl+N opened a private window after the setting was turned off")
		}
	})
}

// With the setting off (the default), the first window is regular and
// Ctrl+N opens a regular window; the settings row is unchecked.
func TestAlwaysPrivateOff(t *testing.T) {
	prof, _ := alwaysPrivateProfile(t, false)
	defer prof.Close()
	h := startTabs(t, Config{Profile: prof}, true)
	h.on(func() {
		if h.b.cfg.Private || h.b.prof != prof || h.b.privateWindow() {
			t.Error("the first window is private with the setting off")
		}
	})
	h.key("n", "n", accelMod())
	nw := newWindowOf(t, h.b, h.b)
	tabsOnUI(t, nw, func() {
		if nw.cfg.Private || nw.prof != prof {
			t.Error("Ctrl+N opened a private window with the setting off")
		}
	})
	c := &engine.SettingsContext{Profile: prof, Prefs: prof.Prefs()}
	if html := string(renderAlwaysPrivate(c)); strings.Contains(html, " checked") || strings.Contains(html, " disabled") {
		t.Errorf("settings row: %s", html)
	}
	if msg := alwaysPrivateAction(c, url.Values{"op": {"always"}, "alwaysprivate": {"on"}}); !strings.Contains(msg, "private") || !prof.Prefs().Get().AlwaysPrivate {
		t.Errorf("turning it on: %q", msg)
	}
	// a -private run has no regular profile: the row is disabled
	priv := profile.OpenPrivate(profile.DefaultPrefs(), nil)
	c = &engine.SettingsContext{Profile: priv, Prefs: priv.Prefs()}
	if html := string(renderAlwaysPrivate(c)); !strings.Contains(html, " disabled") {
		t.Errorf("-private run row: %s", html)
	}
	if alwaysPrivateAction(c, url.Values{"op": {"always"}, "alwaysprivate": {"on"}}); priv.Prefs().Get().AlwaysPrivate {
		t.Error("a -private run saved the setting in its in-memory prefs")
	}
}

// With the setting on, browsing in the private windows writes no history
// or session to the profile directory, and the previous session file is
// left as it was.
func TestAlwaysPrivateWritesNothing(t *testing.T) {
	srv := alwaysPrivateServer(t)
	prof, dir := alwaysPrivateProfile(t, true)
	sessPath := filepath.Join(dir, "session.json")
	histPath := filepath.Join(dir, "history.jsonl")
	before, _ := os.ReadFile(sessPath) // none for a new profile
	h := startTabs(t, Config{Profile: prof, Home: srv.URL + "/set"}, true)
	h.waitFor("page", func() bool { c := h.b.cur(); return c != nil && c.title == "Page /set" })
	h.on(func() { h.b.newTab(srv.URL + "/second") })
	h.waitFor("second page", func() bool { c := h.b.cur(); return c != nil && c.title == "Page /second" })
	h.key("n", "n", accelMod())
	pw := newWindowOf(t, h.b, h.b)
	tabsOnUI(t, pw, func() { pw.navigateInput(pw.cur(), srv.URL+"/third") })
	waitUntil(t, "third page", func() bool {
		ti := ""
		tabsOnUI(t, pw, func() { ti = pw.cur().title })
		return ti == "Page /third"
	})
	h.on(func() {
		h.b.saveSession(false)
		h.b.tickSettings()
	})
	h.stop()
	if err := prof.Close(); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(sessPath); string(after) != string(before) {
		t.Errorf("session.json written with the setting on: %q", after)
	}
	if fi, err := os.Stat(histPath); err == nil && fi.Size() > 0 {
		data, _ := os.ReadFile(histPath)
		t.Errorf("history.jsonl written with the setting on: %q", data)
	}
	cookies, _ := os.ReadFile(filepath.Join(dir, "cookies.json"))
	if strings.Contains(string(cookies), `"sid"`) {
		t.Errorf("a private cookie reached the profile: %s", cookies)
	}
	// reopened, the profile has no history and no session
	p2, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	if p2.History().Len() != 0 {
		t.Errorf("history after the run: %d entries", p2.History().Len())
	}
	if st := p2.LoadSessionState(); len(st.Windows) != 0 {
		t.Errorf("session after the run: %+v", st)
	}
}

// Screenshots of the ☰ menu and the settings row with the setting off
// and on (UI_SHOT_DIR only).
func TestAlwaysPrivateShots(t *testing.T) {
	if os.Getenv("UI_SHOT_DIR") == "" {
		t.Skip("set UI_SHOT_DIR")
	}
	prof, _ := alwaysPrivateProfile(t, false)
	defer prof.Close()
	h := startTabs(t, Config{Profile: prof}, true)
	shots := func(suffix string) {
		h.on(func() { h.b.openPopup(popupMenu, false) })
		h.shot("alwaysprivate-menu-" + suffix + ".png")
		h.on(func() { h.b.closePopup() })
		h.on(func() { h.b.openSettings("about:settings?search=private+windows") })
		h.waitFor("settings", func() bool {
			c := h.b.cur()
			return c != nil && strings.HasPrefix(c.url, "about:settings") && !c.loading
		})
		h.shot("alwaysprivate-settings-" + suffix + ".png")
	}
	shots("off")
	if err := prof.Prefs().Update(func(p *profile.Prefs) { p.AlwaysPrivate = true }); err != nil {
		t.Fatal(err)
	}
	h.on(func() { h.b.cur().page.Reload() })
	shots("on")
	// a private window started with the setting on: its start page
	h.key("n", "n", accelMod())
	pw := newWindowOf(t, h.b, h.b)
	waitUntil(t, "private new tab page", func() bool {
		u := ""
		tabsOnUI(t, pw, func() { u = pw.cur().url })
		return u == newTabURL
	})
	h.mu.Lock()
	win := h.wins[len(h.wins)-1]
	h.mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	if f, err := os.Create(filepath.Join(os.Getenv("UI_SHOT_DIR"), "alwaysprivate-newtab.png")); err == nil {
		defer f.Close()
		png.Encode(f, win.Image())
	}
}

// A private window's about:settings is the regular profile's: the note,
// a change saved in the regular profile and followed by the private
// windows' settings. lendDownloads gives the regular windows' download
// manager, or a temporary one when no regular window has it.
func TestPrivateWindowSettingsAreRegular(t *testing.T) {
	prof, _ := alwaysPrivateProfile(t, false)
	defer prof.Close()
	h := startTabs(t, Config{Profile: prof}, true)
	var pw *Browser
	h.on(func() { pw, _ = h.b.openPrivateWindow() })
	if pw == nil {
		t.Fatal("no private window")
	}
	var pprof *profile.Profile
	tabsOnUI(t, pw, func() {
		pprof = pw.prof
		pw.navigateInput(pw.cur(), "about:settings")
	})
	if pprof.RegularProfile() != prof {
		t.Fatal("the private profile is not linked to the regular one")
	}
	var text string
	waitUntil(t, "private settings page", func() bool {
		tabsOnUI(t, pw, func() {
			if c := pw.cur(); c != nil && !c.loading && strings.HasPrefix(c.url, "about:settings") {
				c.page.Do(t.Context(), func(d *engine.Doc) { text = d.Document().Body().TextContent() })
			}
		})
		return strings.Contains(text, "These are your regular settings")
	})
	if err := prof.Prefs().Update(func(p *profile.Prefs) { p.ShowBookmarksBar = true }); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "private window follows", func() bool {
		on := false
		tabsOnUI(t, pw, func() { on = pw.set.prefs.Get().ShowBookmarksBar })
		return on
	})
	// the regular windows' manager is lent as is
	var m0 *download.Manager
	h.on(func() { m0 = h.b.dl.m })
	if m, rel := lendDownloads(prof); m != m0 || m == nil {
		t.Error("lendDownloads did not lend the regular windows' manager")
	} else {
		rel()
	}
	// a profile without windows: a temporary manager
	other, _ := alwaysPrivateProfile(t, false)
	defer other.Close()
	m, rel := lendDownloads(other)
	if m == nil || m == m0 {
		t.Fatal("no temporary manager")
	}
	rel()
}

// Chrome controls of a private window that change a global setting
// (Force dark from the theme menu or Ctrl+Shift+D, the theme, the
// bookmarks bar, side tabs, cookie-banner lists, print options, spelling,
// caret browsing) write the regular profile, so the private windows
// follow it and a later regular change does not undo them; per-site
// choices stay private.
func TestPrivateChromeWritesRegular(t *testing.T) {
	prof, _ := alwaysPrivateProfile(t, false)
	defer prof.Close()
	h := startTabs(t, Config{Profile: prof}, true)
	var pw *Browser
	h.on(func() { pw, _ = h.b.openPrivateWindow() })
	if pw == nil {
		t.Fatal("no private window")
	}
	var pprof *profile.Profile
	tabsOnUI(t, pw, func() { pprof = pw.prof })
	pw.win.(*headless.Window).Inject(platform.KeyEvent{Key: "d", Text: "d", Mods: accelMod() | platform.ModShift, Down: true})
	pw.win.(*headless.Window).Inject(platform.KeyEvent{Key: "d", Mods: accelMod() | platform.ModShift})
	waitUntil(t, "Ctrl+Shift+D saved", func() bool { return prof.Prefs().Get().ForcedDark })
	tabsOnUI(t, pw, func() {
		pw.setThemePref(profile.ThemeDark)
		pw.toggleBookmarksBar()
		pw.setVerticalTabs(true)
		pw.savePrintOptions(printOptions{Dest: printDestPDF})
		_ = pprof.Prefs().UpdateSite("https://private-only.example/", func(s *profile.SiteSettings) { s.Zoom = 1.5 }) // per-site: stays private
	})
	// the regular store has the section before it notifies the private
	// profile (after writing the file): wait for both
	waitUntil(t, "side tabs saved", func() bool {
		return parseVTabsPrefs(prof.Prefs().Extra(vtabsPrefsKey)).On && parseVTabsPrefs(pprof.Prefs().Extra(vtabsPrefsKey)).On
	})
	g := prof.Prefs().Get()
	if !g.ForcedDark || g.Theme != profile.ThemeDark || !g.ShowBookmarksBar || prof.Prefs().Extra(prefsPrintKey) == nil {
		t.Errorf("regular profile: forced dark %v theme %s bar %v print %s", g.ForcedDark, g.Theme, g.ShowBookmarksBar, prof.Prefs().Extra(prefsPrintKey))
	}
	if _, ok := prof.Prefs().Site("private-only.example"); ok {
		t.Error("a private per-site choice reached the regular profile")
	}
	// a later regular change keeps them in the private windows
	if err := prof.Prefs().Update(func(p *profile.Prefs) { p.Images = false }); err != nil {
		t.Fatal(err)
	}
	pg := pprof.Prefs().Get()
	if !pg.ForcedDark || pg.Theme != profile.ThemeDark || !pg.ShowBookmarksBar || pg.Images {
		t.Errorf("private profile after a regular change: %+v", pg)
	}
	if !parseVTabsPrefs(pprof.Prefs().Extra(vtabsPrefsKey)).On {
		t.Error("the private profile lost side tabs")
	}
	if _, ok := pprof.Prefs().Site("private-only.example"); !ok {
		t.Error("the private per-site choice was lost")
	}
	// the cookie-banner toggle of the shield menu
	var item popItem
	var ok bool
	tabsOnUI(t, pw, func() { item, ok = pw.shieldCookieItem() })
	if ok {
		before := prof.Prefs().Get().BlockLists
		tabsOnUI(t, pw, func() { item.act() })
		if after := prof.Prefs().Get().BlockLists; len(after) == len(before) {
			t.Errorf("cookie-banner toggle did not reach the regular profile: %v -> %v", before, after)
		}
	}
}
