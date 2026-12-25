package ui

import (
	"bytes"
	"encoding/json"
	"math"
	"net/url"
	"sync"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/profile"
)

// Settings integration (profile.PrefStore): live application of changed
// settings to open tabs, default and per-site zoom, the omnibox search
// engine, startup pages and session restore.

// settingsState is the Browser's settings bookkeeping (UI goroutine,
// except the mutex-guarded parts).
type settingsState struct {
	prefs  *profile.PrefStore
	cancel func()
	last   profile.Prefs // settings last applied

	snap       profile.SessionState // the windows' state at the last tick with tabs (tabsession.go)
	sessLast   []byte               // last session written (skip identical writes)
	sessAt     time.Time            // last periodic write
	sessMu     sync.Mutex           // serializes session writes
	sessWriter sync.WaitGroup
	// openRatio converts the window size (device px) to the units the
	// window was opened in (Config.Width: device px on some window
	// systems, logical px on others): 1 or the display scale
	// (tabsession.go)
	openRatio float64
	// place is the window's placement last read (winstate.go)
	place   platform.Placement
	placeOK bool

	// per-site zoom writes: latest value per site, written in order by
	// one goroutine (a quick Ctrl++ Ctrl++ never stores the older zoom)
	zoomMu      sync.Mutex
	zoomPending map[string]float64
	zoomBusy    bool
	zoomWriter  sync.WaitGroup
}

// sessionSaveEvery is the period of the session snapshot (crash
// resilience: the session is also written on exit).
const sessionSaveEvery = 10 * time.Second

// initSettings subscribes to settings changes. Called by run before the
// first tab opens.
func (b *Browser) initSettings() {
	b.set.prefs = b.prof.Prefs()
	b.set.last = b.set.prefs.Get()
	if b.set.last.ForcedDark {
		b.cfg.ForcedDark = true
	}
	b.set.cancel = b.set.prefs.Subscribe(func(c profile.PrefsChange) {
		// any goroutine (often a page's loop: about:settings)
		b.postUser(func() { b.applyPrefs(c) })
	})
}

// closeSettings unsubscribes and writes the session (Run's exit path).
func (b *Browser) closeSettings() {
	if b.set.cancel != nil {
		b.set.cancel()
	}
	b.saveSession(true)
	b.set.sessWriter.Wait()
	b.set.zoomWriter.Wait()
}

// applyPrefs applies a settings change to the open tabs (UI goroutine).
func (b *Browser) applyPrefs(c profile.PrefsChange) {
	old, cur := b.set.last, b.set.prefs.Get()
	b.set.last = cur
	if old.ForcedDark != cur.ForcedDark {
		b.cfg.ForcedDark = cur.ForcedDark
		for _, t := range b.tabs {
			t.page.SetForcedDark(cur.ForcedDark)
		}
	}
	if old.SmoothScroll != cur.SmoothScroll {
		for _, t := range b.tabs {
			t.page.SetSmoothScroll(cur.SmoothScroll)
		}
	}
	if old.DefaultZoom != cur.DefaultZoom || c.Site != "" {
		// tabs follow a new default zoom, and a site's zoom changed in
		// another tab or on about:settings (as in Chromium)
		b.set.zoomMu.Lock()
		_, pending := b.set.zoomPending[c.Site]
		b.set.zoomMu.Unlock()
		for _, t := range b.tabs {
			if c.Site != "" && old.DefaultZoom == cur.DefaultZoom {
				u, _ := url.Parse(t.url)
				if pending || profile.SiteKey(u) != c.Site {
					continue // a newer zoom of this site is being written
				}
			}
			if z := b.zoomForURL(t.url); math.Abs(z-t.zoom) > 1e-6 {
				t.zoom = z
				t.page.SetZoom(z)
			}
		}
	}
	b.vtReload() // vtabs.go: vertical tabs changed in another window or on about:settings
	b.dirtyCh = true
}

// defaultZoom is the page zoom (DPR) of a site without its own zoom.
func (b *Browser) defaultZoom() float64 {
	if b.set.prefs == nil {
		return b.cfg.DPR
	}
	return b.cfg.DPR * b.set.prefs.Get().DefaultZoom
}

// zoomForURL is the page zoom for a URL: the site's zoom, else the
// default zoom.
func (b *Browser) zoomForURL(s string) float64 {
	if b.set.prefs == nil {
		return b.cfg.DPR
	}
	u, err := url.Parse(s)
	if err != nil {
		u = nil
	}
	return b.cfg.DPR * b.set.prefs.For(u).Zoom
}

// siteZoomOnURL applies the zoom of a new site when a tab's URL changes
// (applyURL); navigations within a site keep the tab's zoom.
func (b *Browser) siteZoomOnURL(t *tab, s string) {
	if b.set.prefs == nil {
		return
	}
	u, _ := url.Parse(s)
	key := profile.SiteKey(u)
	if key == t.zoomSite && t.zoomSet {
		return
	}
	t.zoomSite, t.zoomSet = key, true
	if z := b.zoomForURL(s); math.Abs(z-t.zoom) > 1e-6 {
		t.zoom = z
		t.page.SetZoom(z)
		b.dirtyCh = true
	}
}

// rememberSiteZoom stores a tab's zoom (after Ctrl+/-/0) for its site;
// the default zoom removes the site's entry.
func (b *Browser) rememberSiteZoom(t *tab) {
	if b.set.prefs == nil || b.cfg.DPR <= 0 || b.isTabPrivate(t) || t.page != nil && t.page.ShowsPDFViewer() {
		return
	}
	u, _ := url.Parse(t.url)
	key := profile.SiteKey(u)
	if key == "" {
		return
	}
	rel := t.zoom / b.cfg.DPR
	if math.Abs(rel-b.set.prefs.Get().DefaultZoom) < 1e-3 {
		rel = 0
	}
	b.set.zoomMu.Lock()
	defer b.set.zoomMu.Unlock()
	if b.set.zoomPending == nil {
		b.set.zoomPending = map[string]float64{}
	}
	b.set.zoomPending[key] = rel
	if b.set.zoomBusy {
		return
	}
	b.set.zoomBusy = true
	b.set.zoomWriter.Add(1)
	go b.writeSiteZooms() // writes the prefs file: off the UI loop
}

func (b *Browser) writeSiteZooms() {
	defer b.set.zoomWriter.Done()
	for {
		b.set.zoomMu.Lock()
		var key string
		var z float64
		found := false
		for k, v := range b.set.zoomPending {
			key, z, found = k, v, true
			break
		}
		if !found {
			b.set.zoomBusy = false
			b.set.zoomMu.Unlock()
			return
		}
		b.set.zoomMu.Unlock()
		// remove the entry before the write, unless a newer value came
		// meanwhile, so applyPrefs (notified during UpdateSite) knows
		// whether the stored zoom is final
		b.set.zoomMu.Lock()
		if b.set.zoomPending[key] == z {
			delete(b.set.zoomPending, key)
		}
		b.set.zoomMu.Unlock()
		b.set.prefs.UpdateSite(key, func(s *profile.SiteSettings) { s.Zoom = z })
	}
}

// searchFor returns the URL searching for terms: the -search flag if
// given, else the profile's search engine.
func (b *Browser) searchFor(terms string) string {
	if b.cfg.SearchURL != "" || b.set.prefs == nil {
		return SearchFor(terms, b.cfg.SearchURL)
	}
	if u := profile.SearchURL(b.set.prefs.Get(), terms); u != "" {
		return u
	}
	return engine.SearchURL(terms)
}

// openStartupTabs opens the first tabs: the previous session (startup
// mode "restore"), the home page ("home") or a blank tab, followed by
// the URL given on the command line (Config.Home).
func (b *Browser) openStartupTabs() {
	p := profile.DefaultPrefs()
	if b.set.prefs != nil {
		p = b.set.prefs.Get()
	}
	opened := 0
	if b.restoreStartup(p.StartupMode == profile.StartupRestore) { // sessionrestore.go: windows, closed tabs, crash recovery
		opened = len(b.tabs)
	}
	if p.StartupMode == profile.StartupHome && opened == 0 && p.HomePage != "" && b.cfg.Home == "" {
		b.newTab(p.HomePage)
		return
	}
	if b.cfg.Home != "" || opened == 0 {
		t := b.newTab(b.cfg.Home)
		if b.cfg.Home == "" {
			b.loadNewTabPage(t)      // newtab.go
			if b.phoneStartFocus() { // phone_layout.go: no soft keyboard at launch
				b.focusAddress()
			}
		}
		b.fixTabOrder()
	}
}

// sessionSnapshot encodes the window's open tabs (URLs, titles,
// back/forward lists, pinned state and groups).
func (b *Browser) sessionSnapshot() profile.Session {
	var s profile.Session
	groups := map[*tabGroup]int{}
	for i, t := range b.tabs {
		if t.priv || isNewTabURL(t.url) { // privatetabs.go, newtab.go
			continue
		}
		if i == b.active {
			s.Active = len(s.Tabs)
		}
		s.Tabs = append(s.Tabs, b.sessionTab(&s, groups, t)) // tabsession.go: pinned, group
	}
	return s
}

// sessionState returns the state of every window of the run with this
// window's tabs, geometry (pos: with its screen position) and recently
// closed tabs (tabsession.go).
func (b *Browser) sessionState(pos bool) profile.SessionState {
	sw := profile.SessionWindow{Session: b.sessionSnapshot(), Closed: b.closedTabsSession()} // sessionrestore.go
	b.windowGeometry(&sw, pos)
	return b.windowSession(sw)
}

// saveSession writes the session if it changed (never in private
// profiles); final writes synchronously, else on a goroutine. A window
// closed with its last tab keeps the tabs of the last tick, so they are
// restored like Chromium restores the last closed window.
func (b *Browser) saveSession(final bool) {
	if b.prof == nil || b.prof.InMemory() {
		return
	}
	if len(b.tabs) > 0 {
		b.set.snap = b.sessionState(true)
	}
	s := b.set.snap
	// a clean exit: the last window of the run writes the state unmarked
	// (a file still marked running at the next start means a crash)
	s.Running = !final || (b.app != nil && b.app.count() > 1)
	enc, _ := json.Marshal(s)
	if bytes.Equal(enc, b.set.sessLast) {
		return
	}
	b.set.sessLast = enc
	write := func() {
		b.set.sessMu.Lock()
		defer b.set.sessMu.Unlock()
		_ = b.prof.SaveSessionState(s)
	}
	if final {
		b.set.sessWriter.Wait()
		write()
		return
	}
	b.set.sessWriter.Add(1)
	go func() {
		defer b.set.sessWriter.Done()
		write()
	}()
}

// tickSettings runs on the UI ticker: session snapshot (kept every
// tick, written every sessionSaveEvery).
func (b *Browser) tickSettings() {
	if len(b.tabs) > 0 && b.prof != nil && !b.prof.InMemory() {
		b.set.snap = b.sessionState(false)
	}
	if time.Since(b.set.sessAt) < sessionSaveEvery {
		return
	}
	b.set.sessAt = time.Now()
	b.saveSession(false)
}
