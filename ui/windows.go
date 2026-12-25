package ui

import (
	"errors"
	"slices"
	"sync"
	"time"

	"browser/contentblock"
	"browser/gfx/text"
	"browser/internal/brand"
	"browser/internal/gctune"
	"browser/netload"
	"browser/platform"
	"browser/profile"
)

// Multiple windows. Every platform backend opens independent top-level
// windows (one connection or native window per platform.Open), so each
// browser window is a Browser with its own UI goroutine; the windows of a
// run share the profile, the network loader and the font database
// through app. Ctrl+N opens a window, a tab dragged below the strip (or
// "Move tab to new window") moves with its live page: engine callbacks
// reach the tab's current window through tab.post, and the page's
// clipboard follows the tab (tabClipboard). Run returns when the last
// window is closed; Ctrl+Q closes them all.

// maxWindows bounds the windows of a run.
const maxWindows = 16

type app struct {
	base   Config // configuration of the first window (DPR not yet resolved)
	first  *Browser
	prof   *profile.Profile
	loader *netload.Loader
	fonts  *text.FontDB
	// newWin opens a platform window (nil: single window, e.g. tests
	// that pass Config.Window).
	newWin func(title string, w, h int) (platform.Window, error)
	// newWinAt opens a platform window at a saved placement (nil: newWin;
	// winstate.go)
	newWinAt func(title string, w, h int, o platform.OpenOptions) (platform.Window, error)

	mu           sync.Mutex
	wins         []*Browser
	quitting     bool                               // Ctrl+Q / SIGTERM: every window closes
	unclean      bool                               // a regular-profile window ended with a fatal backend error
	uncleanErr   error                              // first fatal backend error from any window
	quitDeadline time.Time                          // shared page-close deadline across all windows
	endGC        func()                             // releases gctune.BeginShutdown when run ends
	sessions     map[*Browser]profile.SessionWindow // each window's part of the session (tabsession.go)
	sessOrder    []*Browser
	closedWins   []profile.ClosedWindow // recently closed windows, newest first (tabsession.go)
	lastWin      profile.WindowGeometry // placement of the window that last wrote the session (winstate.go)
	wg           sync.WaitGroup         // windows after the first

	muteOnce sync.Once
	mute     *mutedSites

	priv *privateSet // profile of the open private windows (nil: none; guarded by mu)
}

// privateSet is the in-memory profile shared by the private windows of a
// run (Ctrl+Shift+N), as Chromium's off-the-record profile: its own
// cookie jar, HSTS, cache, storage, history and network loader, nothing
// written to disk, all of it dropped when the last private window
// closes. It starts with the regular profile's settings (search engine,
// appearance, site settings), like the -private flag.
type privateSet struct {
	prof   *profile.Profile
	loader *netload.Loader
	wins   int    // private windows open or opening
	cbStop func() // stops the private content blocker's prefs subscription
}

// loaderFor returns the network loader of a new window: the run's shared
// one for windows after the first.
func (c Config) loaderFor(p *profile.Profile) *netload.Loader {
	if a := c.app; a != nil {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.priv != nil && a.priv.prof == p {
			return a.priv.loader // private windows (windows.go)
		}
		return a.loader
	}
	return p.NewLoader()
}

// isPrivateProfile reports whether p is the private windows' profile.
func (a *app) isPrivateProfile(p *profile.Profile) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.priv != nil && a.priv.prof == p
}

// acquirePrivate returns the private windows' profile for a new private
// window, creating it for the first one.
func (a *app) acquirePrivate() *profile.Profile {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.priv == nil {
		prefs, sites := profile.DefaultPrefs(), []profile.SiteEntry(nil)
		if a.prof != nil {
			ps := a.prof.Prefs()
			prefs, sites = ps.Get(), ps.Sites()
		}
		p := profile.OpenPrivate(prefs, sites)
		p.InheritSecureDNS(a.prof) // DNS over HTTPS settings (feature section)
		p.LinkRegular(a.prof)      // bookmarks and settings are the regular profile's, as in Firefox (alwaysprivate.go)
		l := p.NewLoader()
		ps := &privateSet{prof: p, loader: l}
		if a.loader != nil {
			l.Blocker = a.loader.Blocker
			if svc, ok := a.loader.Blocker.(*contentblock.Service); ok {
				// the lists are shared; policy, exceptions and pages are
				// the private profile's own (contentblock.NewPrivate)
				l.Blocker, ps.cbStop = svc.NewPrivate(p)
			}
		}
		a.priv = ps
	}
	a.priv.wins++
	return a.priv.prof
}

// releasePrivate is called when a private window closes (or fails to
// open): the last one drops the private profile and everything in it.
func (a *app) releasePrivate(p *profile.Profile) {
	a.mu.Lock()
	ps := a.priv
	if ps == nil || ps.prof != p {
		a.mu.Unlock()
		return
	}
	ps.wins--
	if ps.wins > 0 {
		a.mu.Unlock()
		return
	}
	a.priv = nil
	a.mu.Unlock()
	if ps.cbStop != nil {
		ps.cbStop()
	}
	_ = ps.prof.Close()
	ps.prof.ClearNetworkState()
	releaseProfileRegs(a, ps.prof)
}

// releaseProfileRegs drops the process-wide registry entries of profile
// p that belong to the run of a (nil: a single window without a run):
// when its private windows' profile goes away, and when the run ends.
// They hold the run, its windows and their pages; a later run with the
// same profile creates new ones.
func releaseProfileRegs(a *app, p *profile.Profile) {
	if p == nil {
		return
	}
	releaseAssistApp(a, p)  // assistant_app.go
	releaseVault(a, p)      // passwords.go
	releaseContainers(a, p) // containers.go
}

func (c Config) fontsFor() *text.FontDB {
	if c.app != nil {
		return c.app.fonts
	}
	return text.NewFontDB()
}

// newApp returns the shared state of the run b belongs to (a new one for
// the first window).
func newApp(b *Browser, cfg Config) *app {
	if a := cfg.app; a != nil {
		a.mu.Lock()
		a.wins = append(a.wins, b)
		a.sessOrder = append(a.sessOrder, b) // the session lists windows in the order they opened (tabsession.go)
		a.mu.Unlock()
		return a
	}
	base := cfg
	base.Window = nil
	a := &app{base: base, first: b, prof: b.prof, loader: b.loader, fonts: b.fonts, wins: []*Browser{b}, sessOrder: []*Browser{b}}
	if cfg.Window == nil && !singleWindowPlatform() { // phone_layout.go: Android has one window
		a.newWin = func(title string, w, h int) (platform.Window, error) { return platform.Open(title, w, h) }
		a.newWinAt = platform.OpenWith
	}
	if cfg.Dev != nil && cfg.Dev.NewWindow != nil {
		a.newWin = cfg.Dev.NewWindow // devhooks.go
	}
	runningApp.Store(a) // external.go: QuitAll, OpenExternal
	return a
}

func (a *app) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.wins)
}

func (a *app) windows() []*Browser {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]*Browser(nil), a.wins...)
}

// eachWindow runs fn on every window's UI goroutine.
func (a *app) eachWindow(fn func(w *Browser)) {
	for _, w := range a.windows() {
		w := w
		w.postUser(func() { fn(w) })
	}
}

// quitAll closes every window (Ctrl+Q, SIGTERM).
func (a *app) quitAll() {
	a.mu.Lock()
	a.quitting = true
	if a.quitDeadline.IsZero() {
		a.quitDeadline = time.Now().Add(pageCloseWait)
	}
	if a.endGC == nil {
		a.endGC = gctune.BeginShutdown()
	}
	a.mu.Unlock()
	a.eachWindow(func(w *Browser) { w.quit = true })
}

func (a *app) isQuitting() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.quitting
}

func (a *app) shutdownDeadline() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.quitDeadline
}

func (a *app) releaseShutdownGC() {
	a.mu.Lock()
	fn := a.endGC
	a.endGC = nil
	a.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// canOpenWindows reports whether another window can be opened.
func (b *Browser) canOpenWindows() bool {
	return b.app != nil && b.app.newWin != nil && b.app.count() < maxWindows
}

var errNoWindows = errors.New("ui: cannot open another window")

// openWindow opens a new browser window (UI goroutine of b). With move !=
// nil the tab moves there with its live page, in group g of the new
// window (nil: none); otherwise the window opens with a new tab. The new
// window runs Run's code on its own goroutine.
func (b *Browser) openWindow(move *tab, g *tabGroup) (*Browser, error) {
	return b.openWindowAs(move, g, false)
}

// openPrivateWindow opens a private window (Ctrl+Shift+N): the private
// windows' in-memory profile, the private chrome theme. In a run that is
// private as a whole (-private) every window already is.
func (b *Browser) openPrivateWindow() (*Browser, error) {
	return b.openWindowAs(nil, nil, true)
}

// privateWindow reports whether b is a private window of a regular run
// (it has the private windows' profile).
func (b *Browser) privateWindow() bool {
	return b.app != nil && b.app.isPrivateProfile(b.prof)
}

// openWindowAs is openWindow; private opens a private window. A moved tab
// keeps its page, so its new window has b's profile; Ctrl+N from a
// private window opens a regular window, as in Chromium.
func (b *Browser) openWindowAs(move *tab, g *tabGroup, private bool) (*Browser, error) {
	return b.openWindowWith(move, g, private, nil)
}

// openWindowWith is openWindowAs; restore != nil opens a window of a
// saved session with its size and tabs (sessionrestore.go).
func (b *Browser) openWindowWith(move *tab, g *tabGroup, private bool, restore *windowRestore) (*Browser, error) {
	if !b.canOpenWindows() {
		return nil, errNoWindows
	}
	a := b.app
	cfg := a.base
	cfg.Profile = a.prof
	switch {
	case move != nil && b.privateWindow():
		cfg.Profile, cfg.Private = a.acquirePrivate(), true // == b.prof
	case private && !a.base.Private:
		cfg.Profile, cfg.Private = a.acquirePrivate(), true
	case private:
		cfg.Private = true // a -private run: every window shares its in-memory profile
	}
	ww, wh := a.base.Width, a.base.Height
	var at platform.OpenOptions
	switch {
	case restore != nil && restore.sw.Width > 0 && restore.sw.Height > 0:
		ww, wh, at = openPlacement(restore.sw.Geometry(), ww, wh) // winstate.go: size, position, maximized
	case restore == nil:
		if g, ok := b.cascadeGeometry(); ok { // winstate.go: like this window, offset, or maximized
			ww, wh, at = openPlacement(g, ww, wh)
		}
	}
	win, err := a.openWin(brand.Name, ww, wh+int(chromeH), at)
	if err != nil {
		if cfg.Profile != a.prof {
			a.releasePrivate(cfg.Profile)
		}
		return nil, err
	}
	cfg.Window, cfg.Home = win, ""
	cfg.Width, cfg.Height = ww, wh
	cfg.ForcedDark = b.cfg.ForcedDark
	cfg.app, cfg.adopt, cfg.restore = a, move, restore
	started := make(chan *Browser, 1)
	handed := make(chan struct{})
	done := make(chan struct{})
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer close(done)
		_ = run(cfg, func(nb *Browser) {
			started <- nb
			<-handed // b hands the moved tab over before nb opens its tabs
		})
	}()
	var nb *Browser
	select {
	case nb = <-started:
	case <-done:
		return nil, errNoWindows // run returned: windowDone released a private profile
	}
	if move != nil {
		b.detachTab(move, nb, g)
	}
	close(handed)
	return nb, nil
}

// openWindowTabs opens the first tab of a window after the first: the
// moved tab, or a new tab. False for the first window (startup tabs).
func (b *Browser) openWindowTabs() bool {
	if b.cfg.app == nil {
		return false
	}
	if r := b.cfg.restore; r != nil {
		b.cfg.restore = nil
		b.restoreWindowTabs(r.sw, r.crashed) // sessionrestore.go
		return true
	}
	if t := b.cfg.adopt; t != nil && t.owner() == b {
		b.cfg.adopt = nil
		b.adoptTab(t)
		return true
	}
	b.cfg.adopt = nil
	b.openNewTab() // newtab.go
	return true
}

// uncleanError returns the first fatal backend error recorded by any window.
func (a *app) uncleanError() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.uncleanErr
}

// windowDone ends Run for a window: it leaves the window list (and the
// saved session, unless every window closes or the window ended with a
// backend error) and the first window waits for the others to be closed.
func (b *Browser) windowDone(closeErr error) {
	a := b.app
	if a == nil {
		return
	}
	a.mu.Lock()
	if closeErr != nil {
		if a.uncleanErr == nil {
			a.uncleanErr = closeErr
		}
		if b.prof == a.prof {
			a.unclean = true
		}
	}
	for i, w := range a.wins {
		if w == b {
			a.wins = slices.Delete(a.wins, i, i+1) // (clears the vacated slot, which kept the closed window alive)
			break
		}
	}
	if !a.quitting && closeErr == nil && len(a.wins) > 0 {
		a.dropWindowSession(b)
	}
	last := len(a.wins) == 0
	uncleanExit := a.unclean
	a.mu.Unlock()
	if last {
		a.saveExit(uncleanExit) // tabsession.go: clean exit, or running=true on backend error
	}
	b.releaseAllPrivateTabs()
	if b.prof != a.prof {
		a.releasePrivate(b.prof) // the last private window drops the private profile
	}
	if b == a.first {
		a.wg.Wait()
	}
}

// moveTabToNewWindow moves t (with its page) to a new window.
func (b *Browser) moveTabToNewWindow(t *tab) {
	if b.tabIndex(t) < 0 || len(b.tabs) < 2 {
		return
	}
	_, _ = b.openWindow(t, nil)
}

// moveGroupToNewWindow moves the tabs of g to a new window, as a group.
func (b *Browser) moveGroupToNewWindow(g *tabGroup) {
	ts := b.groupTabs(g)
	if len(ts) == 0 || len(ts) == len(b.tabs) {
		return
	}
	ng := &tabGroup{title: g.title, color: g.color}
	nb, err := b.openWindow(ts[0], ng)
	if err != nil {
		return
	}
	for _, t := range ts[1:] {
		t := t
		b.detachTab(t, nb, ng)
		nb.postUser(func() { nb.adoptTab(t) })
	}
}

// detachTab removes t from b without closing its page and hands it to
// dst (UI goroutine of b). The tab keeps pinned state; it joins group g
// in dst (nil: none). After the hand-off b no longer touches t.
func (b *Browser) detachTab(t *tab, dst *Browser, g *tabGroup) {
	i := b.tabIndex(t)
	if i < 0 {
		return
	}
	if b.tx.drag != nil && b.tx.drag.t == t {
		b.tx.drag = nil
	}
	if t.x.group != g {
		t.x.group = g
	}
	t.page.SetVisible(false)
	b.tabs = append(b.tabs[:i:i], b.tabs[i+1:]...)
	if i < b.active {
		b.active--
	}
	b.tabRemoved(t)
	t.x.host.Store(dst)
	if len(b.tabs) == 0 {
		b.quit = true
		return
	}
	if b.active >= len(b.tabs) {
		b.active = len(b.tabs) - 1
	}
	b.switchTab(b.active)
	b.fixTabOrder()
}

// adoptTab adds a tab handed over by another window and shows it.
func (b *Browser) adoptTab(t *tab) {
	if b.tabIndex(t) >= 0 {
		return
	}
	if len(b.tabs) >= maxTabs {
		b.closePage(t.page) // cannot happen: windows open with one tab
		return
	}
	t.x.muteSent = 0
	b.tabs = append(b.tabs, t)
	b.fixTabOrder()
	b.switchTab(b.tabIndex(t))
	b.syncMute(t)
}

// tabClipboard is the clipboard of a tab's page: the clipboard of the
// window that owns the tab now.
type tabClipboard struct{ t *tab }

func (c tabClipboard) ReadClipboard() (string, error) {
	if b := c.t.owner(); b != nil && b.clip != nil {
		return b.clip.ReadClipboard()
	}
	return "", errNoWindows
}

func (c tabClipboard) WriteClipboard(s string) error {
	if b := c.t.owner(); b != nil && b.clip != nil {
		return b.clip.WriteClipboard(s)
	}
	return errNoWindows
}

type tabPrimary struct{ t *tab }

func (c tabPrimary) ReadPrimary() (string, error) {
	if b := c.t.owner(); b != nil && b.primary != nil {
		return b.primary.ReadPrimary()
	}
	return "", errNoWindows
}

func (c tabPrimary) WritePrimary(s string) error {
	if b := c.t.owner(); b != nil && b.primary != nil {
		return b.primary.WritePrimary(s)
	}
	return errNoWindows
}

// pageClipboard returns the engine clipboard for t's pages (nil when the
// window has none).
func (b *Browser) pageClipboard(t *tab) platform.Clipboard {
	if b.clip == nil {
		return nil
	}
	return tabClipboard{t}
}

func (b *Browser) pagePrimary(t *tab) platform.PrimarySelection {
	if b.primary == nil {
		return nil
	}
	return tabPrimary{t}
}
