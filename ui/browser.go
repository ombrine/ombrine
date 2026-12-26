// Package ui is the browser chrome: tabs, toolbar (back/forward/reload),
// an editable address bar, a loading indicator and a status bubble, drawn
// with gfx + gfx/text around engine pages in a platform window.
package ui

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/contentblock"
	"browser/engine"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/brand"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/netload"
	"browser/platform"
	"browser/profile"
)

// Config configures the GUI browser.
type Config struct {
	Width, Height int     // initial window size (px)
	DPR           float64 // initial page zoom; <= 0: the display scale factor (platform.Scaler), else 1
	Scripting     bool
	SearchURL     string // "internal" (about:search), "ddg", or a search URL prefix; "" = the profile's search engine setting
	// Resolver checks ambiguous address-bar input (default: the profile's secure DNS policy, netload.HostLookup).
	Resolver   HostResolver
	Home       string // initial URL ("" = about:blank)
	Quiet      bool   // do not print console messages
	ForcedDark bool   // forced dark reading mode (toggled with Ctrl+Shift+D)
	// Private marks a private window: the chrome uses the private theme
	// (theme.go). The caller also passes an in-memory Profile.
	Private bool

	// Profile is the user profile (cookies, HSTS, cache, localStorage,
	// history, bookmarks). nil uses a private in-memory profile. The
	// caller opens and closes it (Run does not close it).
	Profile *profile.Profile

	// Window, if set, is used instead of opening a platform window
	// (tests). Run closes it on exit.
	Window platform.Window

	// ContentBlock is the content blocker (shield.go). nil: a real
	// window (Window nil) creates the profile's, with list downloads;
	// tests get none.
	ContentBlock *contentblock.Service

	// AgentStdio, if set, runs the headed stdio MCP mode: an AI agent
	// drives the browser over In/Out (agent_ctl.go).
	AgentStdio *AgentStdioOptions

	// FirstRun lets the window open the welcome page on a profile's
	// first run (firstrun.go). Only a person's window sets it.
	FirstRun bool

	// RestoreGeometry opens the first window with the saved placement
	// (size, position, maximized) of the session's first window when the
	// session is restored, else of the window that last wrote the
	// session (the caller sets it when no size was asked for;
	// winstate.go).
	RestoreGeometry bool

	// Dev drives and observes the run from a developer tool (cmd/soak;
	// devhooks.go). The browser never sets it.
	Dev *DevHooks

	// ProfileInUse: the profile in this directory is held by another
	// instance and the run uses a temporary private profile instead
	// (cmd/browser). The first window says so (profilelocked.go) and
	// offers RetryProfile, which tries to take the profile (called off
	// the UI goroutine) and reports whether it did: Run then closes the
	// windows and returns ErrReopenProfile, and the caller runs again
	// on it.
	ProfileInUse string
	RetryProfile func() bool

	// windows after the first one of a run (windows.go)
	app   *app // shared state of the run
	adopt *tab // tab moved into the new window ("Move tab to new window", drag out)
	// restore: a window of a saved session (sessionrestore.go)
	restore *windowRestore
}

// Chrome geometry in UI px.
const (
	tabH    = 30.0
	toolH   = 40.0
	chromeH = tabH + toolH
	btnW    = 32.0
	starW   = 30.0 // bookmark star right of the address bar
	tabMaxW = 220.0
	tabMinW = 60.0
	statusH = 22.0
	maxTabs = 32
)

type tab struct {
	page      *engine.Page
	mu        sync.Mutex
	snap      *image.RGBA // small snapshot of the page made when hidden (tab switcher; framemem.go)
	shownAt   time.Time   // when switchTab showed the tab (framemem.go holdPage)
	title     string
	url       string
	loading   bool
	back      bool
	fwd       bool
	status    string
	cursor    platform.Cursor
	zoom      float64
	typed     string // address-bar text being edited for this tab
	editing   bool
	loadStart time.Time
	icon      image.Image // favicon (nil: none)
	hung      bool        // page unresponsive notice shown (hang.go)
	engURL    string      // last URL the engine asked to show (guarded by mu)
	engSeq    uint64      // number of OnURL calls (guarded by mu)
	engBack   bool        // last OnHistory state (guarded by mu; syncURL repairs a dropped post)
	engFwd    bool
	optSeq    uint64        // engSeq when the UI last showed a URL ahead of the engine (setAddrOptimistic)
	dialog    *dialogState  // JavaScript dialog waiting for an answer (dialog.go)
	unload    *tabUnload    // close waiting for the page's beforeunload (beforeunload.go)
	print     *printPreview // print preview (print.go)
	zoomSite  string        // site whose zoom the tab uses (settings.go)
	zoomSet   bool
	x         tabExt              // pinned, group, audio, memory saver, owning window (tabs_state.go)
	js        tabJS               // temporary per-site JavaScript choices (jsbutton.go)
	ctr       tabCtr              // container (containers.go)
	priv      bool                // in-window private tab (privatetabs.go)
	xl        *xlTab              // in-page translation (translate.go)
	sec       tabSec              // the engine's security state of the shown URL (siteinfo.go)
	vlayers   []engine.VideoLayer // guarded by mu (videolayer.go)
}

// Browser is the running GUI.
type Browser struct {
	cfg   Config
	win   platform.Window
	clip  platform.Clipboard
	prof  *profile.Profile
	scale float64 // UI scale: device px per chrome px (platform.Scaler)
	ch    int     // chrome height in device px (0 while fullscreen)

	screen atomic.Pointer[platform.ScreenInfo] // monitor geometry for the pages (screen.go)

	fullscreen bool      // the window is fullscreen (chrome hidden)
	xdrag      extDragUI // drag from another application (filedialogs.go)
	primary    platform.PrimarySelection
	textInput  platform.TextInput
	preedit    string // IME preedit shown in the address bar
	caretRect  image.Rectangle
	caretOK    bool
	pageTI     pageTextInput // the focused page editable, for soft keyboards (textinput_page.go)
	lastPrim   string        // last text written to PRIMARY
	primW      uiPrimaryWriter
	loader     *netload.Loader
	fonts      *text.FontDB
	face       text.Face

	tabs    []*tab
	active  int
	closing sync.WaitGroup // pages being closed (closePage)

	ui      chan func()
	wake    chan struct{} // signals userQ
	userMu  sync.Mutex
	userQ   []func() // postUser: never dropped
	quit    bool
	w, h    int
	buf     *image.RGBA
	dirtyCh bool            // chrome needs repaint
	dirtyPg bool            // page area needs repaint
	pgRect  image.Rectangle // part of the page frame that changed (page coordinates)

	// address bar
	addrFocus  bool
	addr       []rune
	caret      int
	anchor     int
	blinkStart time.Time

	mouseX, mouseY int
	inPage         bool
	hoverBtn       string
	pressBtn       string
	cursor         platform.Cursor
	lastTitle      string
	i18nGen        uint64 // i18n.Generation the chrome was painted for (i18nTick)
	navSeq         uint64 // bumped to drop a pending ambiguous-input DNS check

	// fullscreen notice ("Press Esc to exit full screen")
	fsNoticeUntil time.Time
	fsNoticeText  string
	fsNoticeHost  string // host of the page that requested fullscreen ("" for F11)

	zoomAcc float64 // Ctrl+wheel delta (chrome px) not yet turned into a zoom step (wheelzoom.go)

	tch touchUI // touch screens: gestures, touch sequences (touch.go)

	theme themeState // light/dark/private chrome theme (theme.go)

	printUI printUI // print preview notice and window.print() throttling (print.go)

	epick epickUI // element picker over the page (picker.go)

	pop popupState // open menu or site information popup (menu.go, siteinfo.go)
	acc chromeAcc  // chrome keyboard focus and accessibility tree (focus.go, a11y.go)

	siteWarn siteWarnCache // the site icon's warning state (siteinfo_threat.go)

	set settingsState // prefs subscription, session restore (settings.go)

	fx browseState // bookmarks bar, suggestions, find bar, list menus (browse.go)

	a11yp a11yPrefsState // caret browsing, OS accessibility media preferences (a11yprefs.go)

	tx  tabStrip // tab strip interaction, tab overlays (tabstrip.go, tabs_overlay.go)
	app *app     // windows of this run and their shared state (windows.go)

	dl downloadsUI // downloads button, bubble and save dialog (downloads.go)

	ntf notifUI // web notification toasts (notifications.go)

	spell spellUIState // spell checker and page context menu (spellcheck.go)

	privTabs privTabsState // in-window private tabs on single-window platforms (privatetabs.go)

	pw pwUI // password manager: key icon, save bubble (passwords.go)

	ag agentWin // AI agent control: prompts, indicator bar (agent_ui.go, agent_ctl.go)

	as    *assistWin // active AI assistant panel state (&asReg or privTabs.as; assistant_panel.go)
	asReg assistWin  // regular-tab (or private-window) assistant panel state

	perm permUI      // permission prompt, screen picker, capture indicators (permission.go)
	sbar *sessionBar // session infobar (sessionbar.go)

	jsui jsUIState // JavaScript buttons' tooltip and first-run hint (jsbutton.go)

	ctrNext string // container of the next tab newTabWith makes (containers.go withContainer)

	tb toolbarState // toolbar customisation and tooltips (toolbar_layout.go, toolbar_custom.go)

	jsbar  jsBarState  // "This page needs JavaScript" bar (jsinfobar.go)
	gpubar gpuBarState // slow-3D "Use the GPU?" bar (gpuinfobar.go)
	xl     xlWin       // in-page translation bar and popup (translate_bar.go)

	vt vtabsWin // vertical tabs sidebar (vtabs.go)

	winHidden bool // the window is minimized or fully hidden (winstate.go)
	vlStopped bool // mobile lifecycle stopped: hide hardware video layers (videolayer.go)

	frame csdState // client-side window decorations and management (csd.go)

	ph phoneUI // phone layout, tab switcher (phone_layout.go, tabswitcher.go)
}

// Run opens the window and runs the browser until it is closed.
func Run(cfg Config) error { return run(cfg, nil) }

// run is Run; started (tests) is called with the browser before its
// event loop starts.
func run(cfg Config, started func(*Browser)) error {
	if cfg.Width <= 0 {
		cfg.Width = 1280
	}
	if cfg.Height <= 0 {
		cfg.Height = 800
	}
	var at platform.OpenOptions
	if cfg.Window == nil && cfg.app == nil && cfg.RestoreGeometry {
		cfg.Width, cfg.Height, at = startupPlacement(cfg.Profile, cfg.Width, cfg.Height) // winstate.go: size, position, maximized
	}
	win := cfg.Window
	if win == nil {
		var err error
		win, err = platform.OpenWith(brand.Name, cfg.Width, cfg.Height+int(chromeH), at)
		if err != nil {
			return err
		}
	}
	prof := cfg.Profile
	if prof == nil {
		prof = profile.OpenInMemory()
	}
	b := &Browser{
		cfg:    cfg,
		win:    win,
		prof:   prof,
		scale:  1,
		loader: cfg.loaderFor(prof), // shared by the windows of a run (windows.go)
		fonts:  cfg.fontsFor(),
		ui:     make(chan func(), 4096),
		wake:   make(chan struct{}, 1),
	}
	b.as = &b.asReg
	b.app = newApp(b, cfg)           // windows.go
	b.devStart()                     // devhooks.go
	defer b.setupContentBlocking()() // shield.go: before any page uses the loader
	b.startAlwaysPrivate()           // alwaysprivate.go: "Always open private windows"
	if s, ok := win.(platform.Scaler); ok {
		if f := s.ScaleFactor(); f > 0 && f <= 8 {
			b.scale = f
		}
	}
	if b.cfg.DPR <= 0 {
		b.cfg.DPR = b.scale // default page zoom: the display scale (100%)
	}
	b.initCSD() // csd.go: client-side decorations when no server-side frame
	b.updateChromeHeight()
	b.refreshScreen() // screen.go
	if c, ok := win.(platform.Clipboard); ok {
		b.clip = c
	}
	if ps, ok := win.(platform.PrimarySelection); ok {
		b.primary = ps
	}
	if ti, ok := win.(platform.TextInput); ok {
		b.textInput = ti
		ti.SetPreeditInline(true) // the ui and engine draw the preedit
	}
	b.initTouch() // touch.go: raw touch events on touch screens
	b.face = b.fonts.Match([]string{"sans-serif"}, 400, text.StyleNormal, 100)
	b.w, b.h = win.Size()
	b.initAccessibility() // a11y.go
	b.initA11yPrefs()     // a11yprefs.go
	b.initTheme()         // theme.go: before the first page (prefers-color-scheme)
	b.initToolbar()       // toolbar_custom.go: hidden toolbar buttons
	if started != nil {
		started(b)
	}
	b.initSettings()
	b.initBrowse()           // browse.go: bookmarks bar setting
	b.initDownloads()        // downloads.go
	b.initAgent()            // agent_ctl.go: AI agent control (MCP)
	if !b.openWindowTabs() { // windows.go: a window opened by Ctrl+N or a dragged-out tab
		b.openStartupTabs()  // settings.go: home page, restored session or cfg.Home
		b.openFirstRun()     // firstrun.go: about:welcome once per profile
		b.showProfileInUse() // profilelocked.go: the profile is held by another instance
	}
	b.loop()
	// inspect.go: the console state of the window's tabs
	b.inspectWindowClosed()
	b.closeAgent()  // agent_ctl.go
	b.closeAssist() // assistant_run.go
	b.stopAccessibility()
	b.stopA11yPrefs()
	b.stopTheme()
	b.stopToolbar()   // toolbar_custom.go
	b.stopSpell()     // spellcheck.go
	b.closeSettings() // writes the session
	b.closeDownloads()
	b.stopBrowse() // browse.go
	pages := make([]*engine.Page, 0, len(b.tabs))
	for _, t := range b.tabs {
		if t.page != nil {
			pages = append(pages, t.page)
		}
	}
	b.closeAllPages(pages)
	err := win.Close()
	b.windowDone(err) // windows.go: the first window waits for the others
	b.agentRunDone()
	if b.cfg.app == nil { // the run ends (windows.go)
		if b.app != nil {
			b.app.releaseShutdownGC()
			if err == nil {
				err = b.app.uncleanError()
			}
		}
		releaseProfileRegs(b.app, b.prof)
		if b.app != nil && b.app.prof != b.prof {
			releaseProfileRegs(b.app, b.app.prof)
		}
		if err == nil && reopenRequested(b.app) {
			err = ErrReopenProfile // profilelocked.go
		}
	}
	return err
}

// pageCloseWait bounds how long Run waits for closed pages to shut down.
const pageCloseWait = 3 * time.Second

// closePage shuts a page down without blocking the UI goroutine; Run
// waits for every page closed this way (closeAllPages).
func (b *Browser) closePage(p *engine.Page) {
	if p == nil {
		return
	}
	b.closing.Add(1)
	go func() {
		defer b.closing.Done()
		p.Close()
	}()
}

// waitPagesClosed waits until the pages passed to closePage have shut
// down (their event loops exited), at most d.
func (b *Browser) waitPagesClosed(d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		b.closing.Wait()
		close(done)
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// closeAllPages shuts down pages in parallel (and waits for any pages
// previously passed to closePage) under one shared deadline.
func (b *Browser) closeAllPages(pages []*engine.Page) bool {
	var dl time.Time
	if b.app != nil {
		dl = b.app.shutdownDeadline()
	}
	if dl.IsZero() {
		dl = time.Now().Add(pageCloseWait)
	}
	ctx, cancel := context.WithDeadline(context.Background(), dl)
	defer cancel()
	done := make(chan struct{})
	go func() {
		b.closing.Wait()
		close(done)
	}()
	ok := engine.ClosePages(ctx, pages)
	select {
	case <-done:
		return ok
	case <-ctx.Done():
		return false
	}
}

// updateChromeHeight recomputes the chrome height in device px.
func (b *Browser) updateChromeHeight() {
	b.phoneSync() // phone_layout.go: phone or desktop layout
	if b.fullscreen {
		b.ch = 0
		return
	}
	b.ch = int(math.Round(b.chromeUIH() * b.scale)) // + the bookmarks bar (browse.go)
}

func (b *Browser) chromeShown() bool { return b.ch > 0 }

// uiW and uiH are the window size in chrome px.
func (b *Browser) uiW() float64 { return float64(b.w) / b.scale }
func (b *Browser) uiH() float64 { return float64(b.h) / b.scale }

// postUser runs fn on the UI goroutine (goroutine-safe) and, unlike
// post, never drops it: for the completion of an action the user started
// (the DNS check of ambiguous address-bar input), which a page flooding
// the UI queue must not be able to discard. Bounded by user input.
func (b *Browser) postUser(fn func()) {
	b.userMu.Lock()
	if len(b.userQ) < 1024 {
		b.userQ = append(b.userQ, fn)
	}
	b.userMu.Unlock()
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// runUserQ runs the functions queued by postUser.
func (b *Browser) runUserQ() {
	b.userMu.Lock()
	q := b.userQ
	b.userQ = nil
	b.userMu.Unlock()
	for _, fn := range q {
		fn()
	}
}

// post runs fn on the UI goroutine (goroutine-safe).
func (b *Browser) post(fn func()) {
	select {
	case b.ui <- fn:
	default:
		// UI is saturated: drop non-essential updates
	}
}

func (b *Browser) cur() *tab {
	if b.active < 0 || b.active >= len(b.tabs) {
		return nil
	}
	return b.tabs[b.active]
}

func (b *Browser) pageSize() (int, int) {
	h := b.h - b.ch
	if h < 1 {
		h = 1
	}
	return max(b.w-b.assistPageDevW()-b.vtabsDevW(), 1), h // phone_chrome.go, vtabs.go: the side panels
}

func (b *Browser) newTab(u string) *tab { return b.newTabWith(u, engine.Sandbox{}) }

// newTabWith opens a tab whose top-level browsing context has the
// sandboxing flags sb (a popup of a sandboxed frame keeps its sandbox:
// engine.Config.OnOpenSandboxedTab).
func (b *Browser) newTabWith(u string, sb engine.Sandbox) *tab {
	if len(b.tabs) >= maxTabs {
		return nil
	}
	t := &tab{zoom: b.defaultZoom(), title: "New Tab"} // i18n:ignore: stored placeholder, translated when shown (tabTitle)
	t.x.host.Store(b)
	t.x.sandbox = sb
	if b.privTabs.next && b.canOpenPrivateTabs() {
		if b.acquirePrivateTab() {
			t.priv = true
		}
	} else {
		t.ctr.id = b.ctrNext // containers.go
	}
	t.page = b.newEnginePage(t)
	b.tabs = append(b.tabs, t)
	b.switchTab(len(b.tabs) - 1)
	if u != "" {
		b.navigateInput(t, u)
	}
	return t
}

// newEnginePage creates t's engine page (also when a discarded tab comes
// back, discard.go). Its callbacks reach the window that owns the tab
// when they run (tab.post), so a tab can move to another window.
func (b *Browser) newEnginePage(t *tab) *engine.Page {
	pw, ph := b.pageSize()
	gen := t.x.pageGen.Add(1)
	sw := &sessWatch{t: t, gen: gen} // tabsession.go: the tab's back/forward list for the session
	cfg := engine.Config{
		Width: pw, Height: ph, DPR: t.zoom, DisplayScale: b.cfg.DPR, MobileViewport: b.mobileViewport(), // mobileviewport.go
		Loader: b.tabLoader(t), Profile: b.tabProfile(t), Fonts: b.fonts, ScriptingEnabled: b.cfg.Scripting, Clipboard: b.pageClipboard(t), // containers.go
		Primary: b.pagePrimary(t), ForcedDark: b.cfg.ForcedDark, Sandbox: t.x.sandbox, MediaPrefs: b.a11yp.media, MaxTouchPoints: b.touchPoints(),
		PrefersDark: b.pagesPreferDark(), // theme.go
		Screen:      screenOf(t),         // screen.go
		OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
			if t.x.pageGen.Load() != gen {
				return // a replaced (discarded) page
			}
			// only the changed region (the engine reports what differs
			// from the previous frame); painting reads the pixels from the
			// engine (Page.ReadFrame: framemem.go)
			dirty = dirty.Intersect(img.Rect)
			t.post(func(b *Browser) {
				if b.cur() == t {
					b.pgRect = b.pgRect.Union(dirty)
				}
			})
		},
		OnTitle: func(s string) {
			s = clipRunes(s, maxTitleDisplay)
			t.post(func(b *Browser) { t.title = s; b.dirtyCh = true })
		},
		OnFullscreen:     func(on bool, origin string) { t.post(func(b *Browser) { b.pageFullscreen(t, on, origin) }) },
		OnTextInputState: b.pageTextInputHook(t), // textinput_page.go: soft keyboards
		OnCaretRect: func(r image.Rectangle, ok bool) {
			t.post(func(b *Browser) {
				if b.cur() == t {
					b.caretRect, b.caretOK = r, ok
					b.updateTextInputRect()
				}
			})
		},
		OnFind:           func(r engine.FindResult) { t.post(func(b *Browser) { b.findResult(t, r) }) }, // findbar.go
		OnContentBlocked: func(int) { t.post(func(b *Browser) { b.dirtyCh = true }) },                   // shield badge (shield.go)
		OnFavicon: func(img image.Image) {
			t.post(func(b *Browser) {
				t.icon = img
				if !b.isTabPrivate(t) {
					b.rememberFavicon(t.url, img) // bookmarkbar.go
				}
				b.dirtyCh = true
			})
		},
		// OnURL is the URL the address bar must show: the committed URL,
		// or the URL of a pending browser-initiated navigation. It is
		// also recorded in t.engURL so a dropped post is repaired by the
		// UI ticker (syncURL).
		// OnSecurity comes right before OnURL with the same URL: an
		// error page gets no padlock (siteinfo.go tabSiteKind)
		OnSecurity: func(s string, st engine.PageSecurity) {
			t.mu.Lock()
			t.sec = tabSec{url: s, state: st}
			t.mu.Unlock()
		},
		OnURL: func(s string) {
			t.mu.Lock()
			t.engURL = s
			t.engSeq++
			t.mu.Unlock()
			t.post(func(b *Browser) { b.applyURL(t, s) })
			sw.changed()
		},
		OnLoading: func(l bool) {
			t.post(func(b *Browser) {
				t.loading = l
				if l {
					t.loadStart = time.Now()
				}
				b.dirtyCh = true
			})
		},
		OnHistory: func(bk, fw bool) {
			t.mu.Lock()
			t.engBack, t.engFwd = bk, fw
			t.mu.Unlock()
			t.post(func(b *Browser) { t.back, t.fwd = bk, fw; b.dirtyCh = true })
			sw.changed()
		},
		OnStatus: func(s string) {
			s = clipRunes(s, maxStatusDisplay)
			t.post(func(b *Browser) { t.status = b.pageStatus(s); b.dirtyPg = true }) // phone_chrome.go
		},
		OnCursor: func(c platform.Cursor) { t.post(func(b *Browser) { t.cursor = c; b.updateCursor() }) },
		// the engine calls these only for page-initiated new tabs that
		// passed its policy, sandbox popup and user activation checks
		OnNewTab: func(r engine.NewTabRequest) { t.post(func(b *Browser) { b.openTabFromTab(t, r) }) }, // jstier.go: the opener's container and JavaScript tiers
		OnConsole: func(level, msg string) {
			if !b.cfg.Quiet {
				fmt.Fprintf(os.Stderr, "console.%s: %s\n", level, engine.TerminalSafe(msg))
			}
		},
		OnJSDialog: b.dialogHandler(t),
		OnPrint:    func() { t.post(func(b *Browser) { b.openPrint(t, true) }) },
	}
	audioHooks(&cfg, t)       // tabaudio.go
	b.pwConfigure(t, &cfg)    // passwords.go: saved passwords and autofill
	b.permConfigure(t, &cfg)  // permission.go: capture prompts and indicators
	b.gpuConfigure(t, &cfg)   // gpuinfobar.go: slow-3D hint
	b.hwvConfigure(t, &cfg)   // hwvinfobar.go: hardware video prompt
	b.notifConfigure(t, &cfg) // notifications.go: web notifications
	b.dlConfigure(t, &cfg)    // downloads.go
	b.popupConfigure(t, &cfg) // popup.go: window.close() / focus() from scripts
	b.spellConfigure(t, &cfg) // spellcheck.go: spell checker, context menu
	b.touchConfigure(t, &cfg) // touchsel.go: touch selection, overlay scrollbars, picker sheets
	b.agentConfigure(t, &cfg) // agent_ctl.go: recorder tracer
	b.jsConfigure(t, &cfg)    // jsbutton.go: the tab's temporary JavaScript choices
	b.authConfigure(t, &cfg)  // authdialog.go: HTTP authentication prompts
	// passkey.go: passkey (WebAuthn) prompts
	b.passkeyConfigure(t, &cfg)
	b.fileChooserConfigure(t, &cfg) // filedialogs.go
	// reader.go: reader view button
	b.readerConfigure(t, &cfg)
	// pdfzoom.go: PDF viewer zoom updates
	b.pdfZoomConfigure(t, &cfg)
	// translate.go: page language, in-page translation
	b.xlConfigure(t, &cfg)
	// inspect.go: about:inspect, the console for people
	b.inspectConfigure(t, &cfg)
	// videolayer.go: hardware video layers (Android)
	b.videoLayerConfigure(t, &cfg)
	p := engine.NewPage(cfg)
	sw.page.Store(p)
	b.agentPageCreated(t, p)
	b.inspectPageCreated(t, p)
	if b.a11yp.caret {
		p.SetCaretBrowsing(true) // a11yprefs.go
	}
	return p
}

func (b *Browser) closeTab(i int) {
	if i < 0 || i >= len(b.tabs) {
		return
	}
	t := b.tabs[i]
	b.answerDialog(t, engine.DialogResult{Abort: true})
	b.forgetPrint(t)
	b.rememberClosed(t, i) // closedtabs.go
	b.dlTabClosed(t)       // downloads.go
	b.agentTabClosed(t)    // agent_ctl.go
	b.inspectTabClosed(t)  // inspect.go
	b.forgetTab(t)         // tabforget.go
	b.closePage(t.page)
	if t.priv {
		b.releasePrivateTab()
	}
	// (slices.Delete clears the vacated slot: a stale pointer there kept
	// the closed tab and its page alive)
	b.tabs = slices.Delete(b.tabs, i, i+1)
	b.tabRemoved(t) // tabs_state.go
	if len(b.tabs) == 0 {
		b.syncSecureWindow()
		b.quit = true
		return
	}
	if i < b.active {
		b.active-- // the active tab stays active
	}
	if b.active >= len(b.tabs) {
		b.active = len(b.tabs) - 1
	}
	b.switchTab(b.active)
}

func (b *Browser) switchTab(i int) {
	if i < 0 || i >= len(b.tabs) {
		return
	}
	b.navSeq++
	old := b.cur()
	if old != nil && b.addrFocus {
		old.typed, old.editing = string(b.addr), true
	}
	b.active = i
	t := b.tabs[i]
	b.tabActivated(old, t) // tabs_state.go: restores a discarded tab's page
	// background tabs stop painting and free their frame and tile
	// buffers, pause animations and report visibilityState "hidden"
	if old != nil && old != t {
		if b.fullscreen {
			b.escapeFullscreen()
		}
		b.snapTab(old) // framemem.go: before the engine frees its frame
		old.page.SetVisible(false)
		t.shownAt = time.Now()
	}
	t.page.SetVisible(!b.winHidden) // winstate.go: a minimized window's tab stays hidden
	if t.editing {
		b.addr = []rune(t.typed)
	} else {
		b.addr = addrText(t.url)
		b.addrFocus = false
	}
	// the caret and anchor belong to the previous tab's text: keep them
	// inside the new text (slicing b.addr[:b.caret] must never panic)
	b.anchor, b.caret = len(b.addr), len(b.addr)
	b.syncAssistSession()
	pw, ph := b.pageSize()
	t.page.SendInput(platform.ResizeEvent{W: pw, H: ph})
	b.dirtyCh, b.dirtyPg = true, true
	b.updateCursor()
	b.caretOK = false
	b.syncVideoLayers()
	b.syncSecureWindow()
	b.syncDownloadsSession()
	if b.curPrivate() && b.as != nil && b.as.history {
		b.as.history = false
		b.as.dirty = true
	}
	if (old != nil && old.priv) != (t != nil && t.priv) && b.as != nil {
		b.as.dirty = true
	}
}

func displayURL(s string) string {
	if isNewTabURL(s) { // newtab.go
		return ""
	}
	return s
}

// navigateInput navigates t to address-bar input. Ambiguous input (a
// single word, an unknown suffix) is resolved by a short DNS lookup on a
// goroutine; the result is dropped if the user edits the address, switches
// tabs or types again meanwhile.
func (b *Browser) navigateInput(t *tab, text string) {
	b.navSeq++
	c := ClassifyInput(text)
	if c.Kind != InputAmbiguous {
		u := c.URL
		if c.Kind == InputSearch {
			u = b.searchFor(c.Text)
		}
		if b.redirectToContainer(t, u) { // containers.go: a site assigned to a container
			return
		}
		b.setAddrOptimistic(t, displayURL(u))
		b.userAction(t).Navigate(u)
		return
	}
	seq := b.navSeq
	b.setAddrOptimistic(t, c.Text)
	resolver := b.cfg.Resolver
	if tp := b.tabProfile(t); resolver == nil && tp != nil {
		resolver = netload.HostLookup{State: tp.NetworkState()} // the profile's secure DNS policy
	}
	engine.FirstRunUserNavigated() // the user's input opens a new profile's network gate (firstrun.go)
	go func() {
		ok := HostResolves(context.Background(), resolver, c.Host, ambiguousLookupTimeout)
		b.postUser(func() {
			if b.navSeq != seq || !b.hasTab(t) {
				return
			}
			u := c.URL
			if !ok {
				u = b.searchFor(c.Text)
			}
			if b.redirectToContainer(t, u) { // containers.go
				return
			}
			if !b.addrFocus {
				b.setAddrOptimistic(t, displayURL(u))
				b.dirtyCh = true
			}
			b.userAction(t).Navigate(u)
		})
	}()
}

func (b *Browser) hasTab(t *tab) bool {
	for _, x := range b.tabs {
		if x == t {
			return true
		}
	}
	return false
}

func (b *Browser) focusAddress() {
	b.navSeq++
	b.addrFocus = true
	b.fx.findFocus = false // one focused field: the find bar stays open, unfocused
	b.anchor, b.caret = 0, len(b.addr)
	b.blinkStart = time.Now()
	b.dirtyCh = true
	b.updateTextInputRect()
}

func (b *Browser) updateCursor() {
	c := platform.CursorDefault
	if b.frame.resizeEdge != platform.ResizeEdgeNone {
		c = resizeEdgeCursor(b.frame.resizeEdge)
	} else if b.inPage {
		if t := b.cur(); t != nil {
			c = t.cursor
		}
	} else if b.chromeShown() && float64(b.mouseY)/b.scale >= tabH && b.inAddressBar(b.mouseX, b.mouseY) {
		c = platform.CursorText
	}
	if c != b.cursor {
		b.cursor = c
		b.win.SetCursor(c)
	}
}

// loop is the UI event loop.
func (b *Browser) loop() {
	events := b.win.Events()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	b.render()
	for !b.quit {
		select {
		case ev, ok := <-events:
			if !ok {
				return
			}
			b.handle(ev)
		case fn := <-b.ui:
			fn()
		case <-b.wake:
			b.runUserQ()
		case <-ticker.C:
			b.checkHung()
			b.syncURL()
			b.blinkTick() // browse.go
			b.tickSettings()
			b.i18nTick()
			b.tickTabs() // tabs_overlay.go: hover cards, memory saver, audio
			b.tickFullscreenNotice()
			b.downloadsTick() // downloads.go
			b.permTick()      // permission.go
			b.notifTick()     // notifications.go
			b.assistTick()    // assistant_panel.go
			if t := b.cur(); t != nil && t.loading {
				b.dirtyCh = true
			}
			if b.addrFocus {
				b.dirtyCh = true
			}
		}
		// drain queued work before painting
		for drained := false; !drained && !b.quit; {
			select {
			case fn := <-b.ui:
				fn()
			case <-b.wake:
				b.runUserQ()
			case ev, ok := <-events:
				if !ok {
					return
				}
				b.handle(ev)
			default:
				drained = true
			}
		}
		if !b.quit && (b.dirtyCh || b.dirtyPg || !b.pgRect.Empty() || b.overlayDirty()) {
			b.render()
		}
	}
}

// overlayDirty reports whether an overlay with its own dirty flag (the
// assistant panel, the save dialog or downloads bubble, an open popup,
// the vertical tab list) needs a render although neither the chrome nor
// the page changed: a key typed into the save dialog must show at once.
func (b *Browser) overlayDirty() bool {
	// (the panel's flag is also set while it is closed, by a language
	// change, and only painting the panel clears it: without the test
	// the loop rendered at every tick from then on)
	return b.as != nil && b.as.dirty && !b.assistDev().Empty() ||
		b.dl.dirty && (b.dl.save != nil || b.dl.open) ||
		b.pop.dirty && b.popupOpen() ||
		b.vt.dirty && !b.vtabsDev().Empty()
}

func (b *Browser) handle(ev platform.Event) {
	defer b.chromeIMESync(ev) // phone_chrome.go: soft keyboards for the chrome's text fields
	defer b.saveIMESync(ev)   // phone_savefield.go: and for the file dialog's field
	switch e := ev.(type) {
	case platform.CloseEvent:
		b.closeWindowAsk() // beforeunload.go
	case platform.ResizeEvent:
		if e.W > 0 && e.H > 0 {
			oldW, oldH := b.w, b.h
			b.w, b.h = e.W, e.H
			b.syncFullscreen()
			b.syncWindowFrame()    // csd.go
			b.updateChromeHeight() // phone_layout.go: a rotation may switch layouts
			b.resizePage()
			b.refreshScreen()                   // screen.go
			b.revealFocusedOnShrink(oldW, oldH) // textinput_page.go: a soft keyboard opened
		}
	case platform.ScaleEvent:
		b.rescale(e.Scale)
		b.refreshScreen()
	case platform.ScreenEvent:
		b.refreshScreen()
	case platform.WindowStateEvent:
		b.setWindowHidden(e.Hidden) // winstate.go
	case platform.WindowFrameEvent:
		b.handleWindowFrame(e.State) // csd.go
	case platform.ExposeEvent:
		b.dirtyCh, b.dirtyPg = true, true
	case platform.FocusEvent:
		if !e.Focused {
			b.frame.drag = csdDragState{}
		}
		if e.Focused {
			b.refreshScreen() // screen.go: a move the backend did not report
		}
		if t := b.cur(); t != nil {
			t.page.SendInput(e)
		}
	case platform.MouseEvent:
		b.handleMouse(e)
	case platform.WheelEvent:
		if b.tabSwitcherWheel(e) { // tabswitcher.go
			break
		}
		if b.popupOpen() {
			b.popupWheel(e) // menu.go: scroll overflowing popups; the page under stays put
			break
		}
		if !b.browseWheel(e) { // browse.go: open menus
			b.handleWheel(e)
		}
	case platform.KeyEvent:
		if e.Login != 0 && !b.loginPage() { // textinput_page.go
			break
		}
		b.handleKey(e)
	case platform.CompositionEvent:
		b.handleComposition(e)
	case platform.TextEditEvent:
		b.handleTextEdit(e) // textinput_page.go
	case platform.LoginFillEvent:
		b.handleLoginFill(e) // textinput_page.go
	case platform.DragEvent:
		b.handleDrag(e) // filedialogs.go
	case platform.CommandEvent:
		b.handleCommand(e) // appmenu.go
	case platform.LifecycleEvent:
		b.handleLifecycle(e) // mobile.go
	case platform.OpenURLEvent:
		b.handleOpenURL(e) // mobile.go
	case platform.MemoryPressureEvent:
		b.handleMemoryPressure(e) // mempressure.go
	case platform.TouchEvent:
		b.handleTouch(e) // touch.go
	}
}

// resizePage tells the current tab its page size and repaints everything.
func (b *Browser) resizePage() {
	pw, ph := b.pageSize()
	if t := b.cur(); t != nil {
		t.page.SendInput(platform.ResizeEvent{W: pw, H: ph})
	}
	b.dirtyCh, b.dirtyPg = true, true
}

// rescale applies a new display scale factor (platform.ScaleEvent): the
// chrome is redrawn at the new scale and every tab's zoom is rescaled by
// new/old, so a user zoom level is kept.
func (b *Browser) rescale(scale float64) {
	if scale <= 0 || scale > 8 || math.Abs(scale-b.scale) < 1e-6 {
		return
	}
	f := scale / b.scale
	b.scale = scale
	b.cfg.DPR *= f
	for _, t := range b.tabs {
		t.zoom *= f
		t.page.SetDisplayScale(b.cfg.DPR)
		t.page.SetZoom(t.zoom)
	}
	b.updateChromeHeight()
	b.resizePage()
}

// accelMods reports the platform accelerator modifier (Cmd on macOS).
func accelMods(m platform.Mods) bool {
	if runtime.GOOS == "darwin" {
		return m.Meta()
	}
	return m.Ctrl()
}

// toggleDark switches the forced dark reading mode of every tab (and of
// tabs opened later).
func (b *Browser) toggleDark() {
	b.cfg.ForcedDark = !b.cfg.ForcedDark
	for _, t := range b.tabs {
		t.page.SetForcedDark(b.cfg.ForcedDark)
	}
}

func (b *Browser) zoom(dir int) {
	t := b.cur()
	if t == nil {
		return
	}
	if t.page != nil && t.page.ShowsPDFViewer() {
		t.page.PDFZoomStep(dir) // pdfzoom.go: zoom PDF pages, not the viewer UI
		return
	}
	// steps are relative to the default zoom (the display scale), so
	// "100%" is always the default
	steps := []float64{0.25, 0.33, 0.5, 0.67, 0.75, 0.8, 0.9, 1, 1.1, 1.25, 1.5, 1.75, 2, 2.5, 3, 4, 5}
	base := b.cfg.DPR
	rel := t.zoom / base
	i := 0
	for j, s := range steps {
		if math.Abs(s-rel) < math.Abs(steps[i]-rel) {
			i = j
		}
	}
	switch {
	case dir > 0 && i < len(steps)-1:
		i++
	case dir < 0 && i > 0:
		i--
	}
	t.zoom = steps[i] * base
	if dir == 0 {
		t.zoom = b.defaultZoom() // the settings' default zoom
	}
	t.page.SetZoom(t.zoom)
	b.rememberSiteZoom(t) // per-site zoom (settings.go)
	b.dirtyCh = true
}

// ---------------------------------------------------------------------------
// Layout of chrome hit regions

// toolbar_layout.go places the toolbar's buttons and the address bar.
func (b *Browser) buttonRect(name string) geom.Rect { return b.toolbarNavRect(name) }

func (b *Browser) addressRect() geom.Rect { return b.toolbarLayout().addr }

// inAddressBar reports whether the window point (device px) is over the
// address bar.
func (b *Browser) starRect() geom.Rect { return b.toolbarItemRect(tbStar) }

func (b *Browser) inAddressBar(x, y int) bool {
	pt := geom.Pt(float64(x)/b.scale, float64(y)/b.scale)
	return b.chromeShown() && b.addressRect().Contains(pt) && !(b.siteIconShown() && b.siteIconRect().Contains(pt))
}

func (b *Browser) buttonAt(x, y float64) string {
	pt := geom.Pt(x, y)
	if b.phoneLayout() {
		return b.phoneButtonAt(pt) // phone_layout.go
	}
	for _, n := range []string{"back", "forward", "reload"} {
		if b.buttonRect(n).Contains(pt) {
			return n
		}
	}
	if b.starRect().Contains(pt) {
		return "star"
	}
	if b.menuButtonRect().Contains(pt) {
		return "menu"
	}
	if b.downloadsButtonShown() && b.downloadsButtonRect().Contains(pt) {
		return "downloads" // downloads.go
	}
	if b.assistButtonRect().Contains(pt) {
		return "assistant" // assistant_panel.go
	}
	if b.shieldShown() && b.shieldRect().Contains(pt) {
		return "shield" // shield.go
	}
	if n := b.jsButtonAt(pt); n != "" {
		return n // jsbutton.go: JavaScript, pin, theme
	}
	if b.siteIconShown() && b.siteIconRect().Contains(pt) {
		return "siteinfo"
	}
	return b.stripHit(pt) // tabstrip.go
}

func (b *Browser) handleMouse(e platform.MouseEvent) {
	b.mouseX, b.mouseY = e.X, e.Y
	if b.csdResizeMouse(e) { // csd.go: edge/corner resize
		return
	}
	if b.csdDragMouse(e) { // csd.go: deferred title-bar move drag
		return
	}
	if b.tabSwitcherMouse(e) { // tabswitcher.go: full-screen, modal
		return
	}
	if b.agentMouse(e) { // agent_ui.go: agent prompt (modal), agent bar
		return
	}
	if b.sessionBarMouse(e) { // sessionbar.go
		return
	}
	if b.popupMouse(e) {
		return
	}
	if b.epickMouse(e) { // picker.go: the page gets no pointer events while picking
		return
	}
	if b.downloadsMouse(e) { // downloads.go: bubble, save dialog
		return
	}
	if b.jsHintMouse(e) { // jsbutton.go: first-run hint over the page
		return
	}
	if b.browseMouse(e) { // browse.go: menus, bookmarks bar, suggestions, find bar
		return
	}
	if b.assistMouse(e) { // assistant_panel.go: AI assistant side panel
		return
	}
	if b.vtabsMouse(e) { // vtabs.go: vertical tabs sidebar
		return
	}
	b.chromeFocusMouse(e) // focus.go
	t := b.cur()
	inPage := e.Y >= b.ch && e.Kind != platform.MouseLeave
	if b.pressBtn == "page" && e.Kind != platform.MouseDown {
		inPage = true // keep sending to the page while a button is held
	}
	if inPage != b.inPage && t != nil {
		if inPage {
			t.page.SendInput(platform.MouseEvent{X: e.X - b.pageX(), Y: e.Y - b.ch, Kind: platform.MouseEnter, Mods: e.Mods})
		} else {
			t.page.SendInput(platform.MouseEvent{X: e.X - b.pageX(), Y: e.Y - b.ch, Kind: platform.MouseLeave, Mods: e.Mods})
		}
	}
	b.inPage = inPage
	if b.tabMouse(e, inPage) { // tabstrip.go: tab strip, drags, tab overlays
		return
	}
	if inPage && t != nil && t.dialog != nil {
		b.dialogMouse(t, e)
		return
	}
	if inPage && t != nil && t.print != nil {
		b.printMouse(t, e) // print.go
		return
	}
	if inPage && t != nil {
		if e.Kind == platform.MouseDown {
			b.pressBtn = "page"
			if b.addrFocus {
				b.addrFocus = false
				b.addr = addrText(t.url)
				t.editing = false
				b.dirtyCh = true
			}
		}
		if e.Kind == platform.MouseUp && e.Buttons == 0 {
			b.pressBtn = ""
		}
		e.X -= b.pageX() // vtabs.go: the sidebar left of the page
		e.Y -= b.ch
		t.page.SendInput(e)
		b.updateCursor()
		return
	}
	x, y := float64(e.X)/b.scale, float64(e.Y)/b.scale // chrome px
	btn := b.buttonAt(x, y)
	if btn != b.hoverBtn {
		b.hoverBtn = btn
		b.dirtyCh = true
	}
	b.updateCursor()
	switch e.Kind {
	case platform.MouseDown:
		b.pressBtn = btn
		if e.Button == platform.ButtonLeft && b.inAddressBar(e.X, e.Y) {
			if !b.addrFocus {
				b.focusAddress()
			} else {
				b.caret = b.addrIndexAt(x)
				if !e.Mods.Shift() {
					b.anchor = b.caret
				}
				b.blinkStart = time.Now()
			}
			b.pressBtn = "addr"
			b.dirtyCh = true
			return
		}
		if e.Button == platform.ButtonMiddle && b.inAddressBar(e.X, e.Y) {
			b.pastePrimaryIntoAddress(x)
			return
		}
		if e.Button == platform.ButtonRight && b.inAddressBar(e.X, e.Y) {
			b.pressBtn = ""
			b.openAddressMenu(x, y, false) // omniboxmenu.go
			return
		}
		if e.Button == platform.ButtonRight && b.toolbarContextMenu(x, y) {
			return // toolbar_custom.go: show/hide toolbar buttons
		}
		if b.addrFocus && btn != "" {
			b.blurAddress()
		}
	case platform.MouseMove:
		if b.pressBtn == "addr" && e.Buttons&platform.ButtonsLeft != 0 {
			b.caret = b.addrIndexAt(x)
			b.dirtyCh = true
		}
	case platform.MouseUp:
		pressed := b.pressBtn
		b.pressBtn = ""
		if pressed == "addr" {
			b.addrSelectionChanged()
			return
		}
		if pressed != btn || e.Button != platform.ButtonLeft {
			return
		}
		switch {
		case btn == "back" && t != nil:
			b.userAction(t).Back()
		case btn == "forward" && t != nil:
			b.userAction(t).Forward()
		case btn == "reload" && t != nil:
			if b.stopHung(t) {
				break
			}
			if t.loading {
				b.userAction(t).Stop()
			} else {
				b.userAction(t).Reload()
			}
		case btn == "star":
			b.starClicked(false) // bmedit.go
		case btn == "tabs":
			b.openTabSwitcher() // tabswitcher.go
		case btn == "menu":
			b.togglePopup(popupMenu)
		case btn == "downloads":
			b.toggleDownloadsBubble() // downloads.go
		case btn == "assistant":
			b.toggleAssistant() // assistant_panel.go
		case btn == "siteinfo":
			b.togglePopup(popupSiteInfo)
		case btn == "shield":
			b.togglePopup(popupShield) // shield.go
		case btn == "js" || btn == "jspin" || btn == "theme":
			b.jsActivate(btn) // jsbutton.go
		}
		b.dirtyCh = true
	}
}

func (b *Browser) blurAddress() {
	b.addrFocus = false
	b.preedit = ""
	defer b.updateTextInputRect()
	if t := b.cur(); t != nil {
		t.editing = false
		b.addr = addrText(t.url)
	}
	b.dirtyCh = true
}

func (b *Browser) addrTextX() float64 { return b.addressRect().Min.X + 32 } // after the site icon

// addrTextRight is where the address bar's text must end: before the
// zoom level and the icons inside the bar's right end (reader, capture,
// password key), with a gap, so that no glyph runs under them.
func (b *Browser) addrTextRight() float64 {
	ar := b.addressRect()
	right := ar.Max.X - 14
	kr := b.pwKeyRect() // passwords.go: left of the zoom level
	if kr.Max.X < ar.Max.X-8 {
		right = math.Min(right, kr.Max.X-2) // a zoom level is shown
	}
	if b.pwKeyShown() {
		right = math.Min(right, kr.Min.X-4)
	}
	if b.captureIconShown() {
		right = math.Min(right, b.captureIconRect().Min.X-4)
	}
	if b.readerShown() {
		right = math.Min(right, b.readerRect().Min.X-4)
	}
	if b.xlChipShown() {
		right = math.Min(right, b.xlChipRect().Min.X-4) // translate.go
	}
	return right
}

func (b *Browser) addrIndexAt(x float64) int {
	p := b.painter(nil)
	x -= b.addrTextX()
	best, bd := 0, math.Inf(1)
	for i := 0; i <= len(b.addr); i++ {
		w := p.measure(string(b.addr[:i]))
		if d := math.Abs(w - x); d < bd {
			best, bd = i, d
		}
		if w > x+40 {
			break
		}
	}
	return best
}

// ---------------------------------------------------------------------------
// Keyboard

func (b *Browser) handleKey(e platform.KeyEvent) {
	if e.Key == "Escape" && b.fullscreen {
		// before every overlay: a hidden find bar, print preview or
		// bubble must not keep the user in fullscreen (a page can open
		// print preview right after requestFullscreen)
		if e.Down {
			b.escapeFullscreen()
		}
		return
	}
	if b.agentKey(e) { // agent_ui.go: agent prompt (modal)
		return
	}
	if b.tabSwitcherKey(e) { // tabswitcher.go
		return
	}
	if b.popupKey(e) {
		return
	}
	if b.assistKey(e) { // assistant_panel.go: side panel focused, confirmation
		return
	}
	if b.epickKey(e) { // picker.go
		return
	}
	if b.downloadsKey(e) { // downloads.go: bubble, save dialog
		return
	}
	if b.browseKey(e) { // browse.go: menus, bookmark editor, find bar, suggestions
		return
	}
	if b.tabOverlayKey(e) { // tabs_overlay.go: group editor, tab search
		return
	}
	if b.chromeFocusKey(e) { // focus.go
		return
	}
	t := b.cur()
	if t != nil && t.dialog != nil && !b.addrFocus && !(e.Key == "Escape" && b.fullscreen) && b.dialogKey(t, e) {
		return
	}
	if t != nil && t.dialog == nil && t.print != nil && !b.addrFocus && b.printKey(t, e) {
		return
	}
	if e.Down && b.shortcut(e) {
		return
	}
	if !e.Down && b.copilotBound(e) {
		return
	}
	if t != nil && (t.dialog != nil || t.print != nil) && !b.addrFocus {
		return // the page is blocked by its dialog or print preview
	}
	if b.addrFocus {
		if e.Down && (e.Key == "ContextMenu" || e.Key == "F10" && e.Mods.Shift()) {
			b.openAddressMenu(0, 0, true) // omniboxmenu.go
		} else if e.Down {
			b.addrKey(e)
		}
		return
	}
	if t != nil {
		t.page.SendInput(e)
	}
}

// escapeFullscreen is Escape in fullscreen: it always leaves fullscreen
// (there is no keyboard lock), whatever has focus.
func (b *Browser) escapeFullscreen() {
	if b.addrFocus {
		b.blurAddress()
	}
	b.setFullscreen(false)
	// the page leaves element fullscreen too (also when the window
	// cannot change state)
	for _, x := range b.tabs {
		x.page.SetFullscreenState(false)
	}
}

// shortcut handles browser-level shortcuts; true if consumed.
func (b *Browser) shortcut(e platform.KeyEvent) bool {
	t := b.cur()
	ctrl, alt, shift := accelMods(e.Mods), e.Mods.Alt(), e.Mods.Shift()
	tabCtrl := e.Mods.Ctrl() // Ctrl+Tab stays Ctrl on macOS
	if b.browseShortcut(e) { // browse.go: find, bookmarks bar, reopen tab, Ctrl+D
		return true
	}
	key := strings.ToLower(e.Key)
	if b.tabShortcut(e) { // tabs_menu.go: tab search, new window, Ctrl+1..9, move tab
		return true
	}
	if b.jsShortcut(e) { // jstier.go: Ctrl+Shift+S, the JavaScript tier popup
		return true
	}
	if b.readerShortcut(e) { // reader.go: F9, Ctrl+Alt+R
		return true
	}
	if b.macShortcut(e) { // appmenu.go: ⌘, and ⌘Y
		return true
	}
	if b.copilotShortcut(e) { // copilot.go: Shift+Meta+F23
		return true
	}
	switch {
	case e.Key == "F11", runtime.GOOS == "darwin" && e.Mods.Ctrl() && e.Mods.Meta() && key == "f":
		b.toggleFullscreen()
	case e.Key == "Escape" && b.fullscreen:
		b.escapeFullscreen()
	case ctrl && !shift && key == "p":
		b.openPrint(t, false) // print.go
	case ctrl && !shift && key == "d":
		b.toggleBookmark()
	case ctrl && !shift && !alt && key == "s":
		b.savePage(t) // ctxmenu.go
	case ctrl && !shift && !alt && key == "u":
		b.viewSource(t) // ctxmenu.go
	case historyKey(runtime.GOOS, e):
		b.openInternal("about:history") // macOS: ⌘Y (appmenu.go); ⌘H is the system's Hide
	case ctrl && !shift && key == "j":
		b.openInternal("about:downloads")
	case ctrl && shift && key == "o":
		b.openInternal("about:bookmarks")
	case ctrl && shift && (e.Key == "Delete" || e.Key == "Backspace"):
		b.openSettings("about:settings#clear-data") // opens the Clear browsing data dialog
	case addressKey(runtime.GOOS, e): // F6 is the pane cycle (focus.go)
		b.focusAddress()
	case ctrl && key == "q":
		b.app.quitAll() // every window (windows.go)
	case ctrl && key == "t":
		b.openNewTab() // newtab.go
	case ctrl && key == "w":
		b.closeTabAsk(b.active) // beforeunload.go
	case tabCtrl && e.Key == "Tab":
		if len(b.tabs) > 1 {
			d := 1
			if shift {
				d = len(b.tabs) - 1
			}
			b.switchTab((b.active + d) % len(b.tabs))
		}
	case tabCtrl && (e.Key == "PageDown" || e.Key == "PageUp"):
		if len(b.tabs) > 1 {
			d := 1
			if e.Key == "PageUp" {
				d = len(b.tabs) - 1
			}
			b.switchTab((b.active + d) % len(b.tabs))
		}
	// Back/Forward: Alt+←/→ elsewhere; on macOS ⌘[ / ⌘] (as Chrome), so
	// that ⌥←/→ reaches page text fields as word movement.
	case runtime.GOOS != "darwin" && alt && e.Key == "ArrowLeft",
		runtime.GOOS == "darwin" && ctrl && !shift && e.Key == "[":
		if t != nil {
			b.userAction(t).Back()
		}
	case runtime.GOOS != "darwin" && alt && e.Key == "ArrowRight",
		runtime.GOOS == "darwin" && ctrl && !shift && e.Key == "]":
		if t != nil {
			b.userAction(t).Forward()
		}
	case e.Key == "F5", ctrl && key == "r":
		if t != nil {
			b.userAction(t).Reload()
		}
	case e.Key == "Escape" && t != nil && t.hung && !b.addrFocus:
		b.stopHung(t)
	case e.Key == "Escape" && t != nil && t.loading && !b.addrFocus:
		b.userAction(t).Stop()
	case ctrl && (key == "+" || key == "=" || e.Code == "NumpadAdd"):
		b.zoom(1)
	case ctrl && (key == "-" || key == "_" || e.Code == "NumpadSubtract"):
		b.zoom(-1)
	case ctrl && (key == "0" || e.Code == "Numpad0"):
		b.zoom(0)
	case ctrl && shift && key == "d":
		b.setForcedDark(!b.cfg.ForcedDark) // themebutton.go: saved, like the Theme menu
	case ctrl && shift && !alt && key == "y":
		b.toggleAssistant() // assistant_panel.go
	case e.Key == "F7" && !ctrl && !alt && !shift:
		b.toggleCaretBrowsing() // a11yprefs.go
	case b.inspectShortcut(e): // inspect.go: F12, Ctrl+Shift+I (⌘⌥I)
	default:
		return false
	}
	return true
}

func (b *Browser) addrKey(e platform.KeyEvent) {
	b.clampAddrSel()
	s0, s1 := b.anchor, b.caret
	if s0 > s1 {
		s0, s1 = s1, s0
	}
	replace := func(s string) {
		r := append([]rune{}, b.addr[:s0]...)
		r = append(r, []rune(s)...)
		r = append(r, b.addr[s1:]...)
		if len(r) > 8192 {
			return
		}
		b.addr = r
		b.caret = s0 + len([]rune(s))
		b.anchor = b.caret
	}
	move := func(i int) {
		i = max(0, min(i, len(b.addr)))
		b.caret = i
		if !e.Mods.Shift() {
			b.anchor = i
		}
	}
	b.blinkStart = time.Now()
	b.dirtyCh = true
	b.navSeq++ // editing drops a pending ambiguous-input lookup
	ctrl := accelMods(e.Mods)
	defer b.updateTextInputRect()
	defer b.addrSelectionChanged()
	defer b.addrChanged(e) // suggest.go
	switch {
	case e.Key == "Process" || e.Key == "Dead" || e.Key == "Compose":
		// consumed by the input method / a compose sequence
	case e.Key == "Enter":
		t := b.cur()
		if t == nil {
			return
		}
		b.addrFocus = false
		t.editing = false
		b.navigateInput(t, addrInput(t, string(b.addr)))
	case e.Key == "Escape":
		b.blurAddress()
	case e.Key == "Backspace":
		if s0 == s1 && s0 > 0 {
			s0--
		}
		replace("")
	case e.Key == "Delete":
		if s0 == s1 && s1 < len(b.addr) {
			s1++
		}
		replace("")
	case e.Key == "ArrowLeft":
		if s0 != s1 && !e.Mods.Shift() {
			move(s0)
		} else {
			move(b.caret - 1)
		}
	case e.Key == "ArrowRight":
		if s0 != s1 && !e.Mods.Shift() {
			move(s1)
		} else {
			move(b.caret + 1)
		}
	case e.Key == "Home":
		move(0)
	case e.Key == "End":
		move(len(b.addr))
	case e.Key == "Tab":
		b.blurAddress()
	case ctrl && strings.EqualFold(e.Key, "a"):
		b.anchor, b.caret = 0, len(b.addr)
	case ctrl && (strings.EqualFold(e.Key, "c") || strings.EqualFold(e.Key, "x")):
		if b.clip != nil && s0 != s1 {
			_ = b.clip.WriteClipboard(string(b.addr[s0:s1]))
			if strings.EqualFold(e.Key, "x") {
				replace("")
			}
		}
	case ctrl && strings.EqualFold(e.Key, "v"):
		if b.clip != nil {
			if s, err := b.clip.ReadClipboard(); err == nil {
				s = strings.Map(func(r rune) rune {
					if r == '\n' || r == '\r' || r == '\t' {
						return ' '
					}
					return r
				}, s)
				replace(strings.TrimSpace(s))
			}
		}
	case e.Text != "" && !ctrl && !e.Mods.Alt():
		r := []rune(e.Text)
		if len(r) > 0 && r[0] >= 0x20 && r[0] != 0x7f {
			replace(e.Text)
		}
	}
}

// ---------------------------------------------------------------------------
// Painting

func (b *Browser) painter(img *image.RGBA) *painter {
	p := &painter{face: b.face, size: b.uiFontSize(), scale: b.scale} // phone_layout.go
	if img != nil {
		p.c = gfx.NewCanvas(img)
		p.c.SetTransform(geom.Scale(b.scale, b.scale)) // chrome px → device px
	}
	return p
}

func (b *Browser) render() {
	b.a11ySync() // a11y.go
	w, h := b.win.Size()
	if w <= 0 || h <= 0 {
		return
	}
	if w != b.w || h != b.h {
		b.w, b.h = w, h
		pw, ph := b.pageSize()
		if t := b.cur(); t != nil {
			t.page.SendInput(platform.ResizeEvent{W: pw, H: ph})
		}
		b.dirtyCh, b.dirtyPg = true, true
	}
	if b.buf == nil || b.buf.Rect.Dx() != w || b.buf.Rect.Dy() != h {
		b.buf = image.NewRGBA(image.Rect(0, 0, w, h))
		b.dirtyCh, b.dirtyPg = true, true
	}
	b.agentPreRender() // agent_ui.go
	// chrome painting reads the theme slots (theme.go)
	themeMu.Lock()
	themeHeld := true
	defer func() {
		// a panic while painting must not leave themeMu locked for
		// every other window
		if themeHeld {
			themeMu.Unlock()
		}
	}()
	useTheme(b.chromeTheme())
	b.prepareTabOverlays() // tabs_overlay.go
	var dirty image.Rectangle
	if b.dirtyPg {
		b.paintPage()
		dirty = dirty.Union(image.Rect(0, b.ch, w, h))
	} else if !b.pgRect.Empty() {
		// only the region of the page frame that changed
		dirty = dirty.Union(b.paintPageRect(b.pgRect))
	}
	b.pgRect = image.Rectangle{}
	if t := b.cur(); t != nil && t.dialog != nil && !dirty.Empty() {
		// the dialog is drawn over the whole page area
		b.paintPage()
		b.paintDialog(t)
		dirty = dirty.Union(image.Rect(0, b.ch, w, h))
	}
	// touchsel_paint.go: selection handles, scroll indicators, picker sheets
	dirty = dirty.Union(b.paintTouchOverlay(dirty))
	dirty = dirty.Union(b.paintPrint(dirty)) // print.go
	dirty = dirty.Union(b.paintAssist())     // assistant_panel.go
	dirty = dirty.Union(b.paintVTabs())      // vtabs_paint.go
	if r := b.paintFullscreenNotice(); !r.Empty() {
		dirty = dirty.Union(r)
	}
	if b.dirtyCh && b.chromeShown() {
		b.paintChrome()
		dirty = dirty.Union(image.Rect(0, 0, w, b.ch+int(3*b.scale)+1))
	}
	dirty = b.paintTabOverlays(dirty)            // tabs_overlay.go
	dirty = dirty.Union(b.paintJSOverlay(dirty)) // jsbutton.go: tooltip, first-run hint
	dirty = dirty.Union(b.paintEPick(dirty))     // picker.go
	dirty = dirty.Union(b.paintBrowse(dirty))    // browse.go
	dirty = dirty.Union(b.paintPopup(dirty))     // menu.go
	dirty = dirty.Union(b.paintDownloads(dirty)) // downloads.go
	dirty = b.paintTabSwitcher(dirty)            // tabswitcher.go: over everything
	// agent_ui.go: fullscreen indicator, agent prompt
	dirty = dirty.Union(b.paintAgentOverlay(dirty))
	dirty = b.paintCSDBorder(dirty) // csd.go: subtle outer border when windowed
	themeHeld = false
	themeMu.Unlock()
	b.dirtyCh, b.dirtyPg = false, false
	b.syncVideoLayers()
	if !dirty.Empty() {
		_ = b.win.Present(b.buf, dirty)
	}
	if t := b.cur(); t != nil {
		title := b.windowTitleSuffix()[len(" — "):] // private.go
		if singleWindowPlatform() && b.curPrivate() {
			// Android puts SetTitle into Recent Apps TaskDescription, which
			// FLAG_SECURE does not hide: omit the private page title.
		} else if t.title == "New Tab" { // the placeholder of a fresh tab (tabstrip.go)
			title = newTabTitle() + b.windowTitleSuffix()
		} else if t.title != "" {
			title = t.title + b.windowTitleSuffix()
		}
		if title != b.lastTitle {
			b.lastTitle = title
			b.win.SetTitle(title)
		}
	}
}

// i18nTick repaints the chrome after the UI language changed
// (about:settings calls i18n.SetLanguage at once): every string the
// chrome paints is translated when painted, so marking it dirty is
// enough; the window title follows at the next render.
func (b *Browser) i18nTick() {
	g := i18n.Generation()
	if g == b.i18nGen {
		return
	}
	b.i18nGen = g
	b.dirtyCh = true
	b.lastTitle = "" // set again by render
	b.vt.dirty, b.asReg.dirty, b.dl.dirty = true, true, true
	if b.privTabs.as != nil {
		b.privTabs.as.dirty = true
	}
	if b.popupOpen() {
		b.pop.dirty = true
	}
}

func (b *Browser) paintPage() {
	defer b.blitAssist() // assistant_panel.go: the page never covers the panel
	defer b.blitVTabs()  // vtabs_paint.go: nor the vertical tabs
	t := b.cur()
	px := b.pageX() // vtabs.go
	area := image.Rect(px, b.ch, b.w, b.h)
	if t == nil {
		fill(b.buf, area, color.RGBA(colPageBg))
		return
	}
	drawn := false
	t.page.ReadFrame(func(img *image.RGBA, _ image.Rectangle) { // framemem.go
		if img == nil {
			return
		}
		drawn = true
		blit(b.buf, img, px, b.ch)
		// clear what the frame does not cover
		if px+img.Rect.Dx() < b.w {
			fill(b.buf, image.Rect(px+img.Rect.Dx(), b.ch, b.w, b.h), color.RGBA(colPageBg))
		}
		if b.ch+img.Rect.Dy() < b.h {
			fill(b.buf, image.Rect(px, b.ch+img.Rect.Dy(), b.w, b.h), color.RGBA(colPageBg))
		}
	})
	if !drawn && !b.pagePlaceholder(t, area) && !b.holdPage(t) { // phone_chrome.go: the tab's snapshot
		fill(b.buf, area, color.RGBA(colPageBg))
	}
	if t.status != "" {
		p := b.painter(b.buf)
		s := t.status
		tw := math.Min(p.measure(s)+16, b.uiW()*0.6)
		r := geom.RectXYWH(float64(px)/b.scale, b.uiH()-statusH, tw, statusH)
		p.rect(r, colToolbar)
		p.c.StrokeRect(r.Inset(0.5, 0.5, -1, -1), gfx.StrokeStyle{Width: 1}, colBorder)
		p.text(s, r.Min.X+8, p.baseline(r.Min.Y, r.H()), tw-14, colTextDim)
	}
}

// paintPageRect copies region r (page frame coordinates) of the current
// tab's frame to the window buffer and returns the window rectangle to
// present. The status bubble is redrawn when r touches it.
func (b *Browser) paintPageRect(r image.Rectangle) image.Rectangle {
	t := b.cur()
	if t == nil {
		b.paintPage()
		return image.Rect(0, b.ch, b.w, b.h)
	}
	area := image.Rect(0, b.ch, b.w, b.h)
	org := b.pageOrigin() // vtabs.go: r may reach into the sidebar (overlays closing)
	dst := r.Add(org).Intersect(area)
	// framemem.go: read from the engine's frame
	t.page.ReadFrame(func(img *image.RGBA, changed image.Rectangle) {
		if img == nil {
			return
		}
		// (also what changed since the last read: an OnFrame post the
		// ui dropped, or a frame presented after the posted one)
		dst = r.Union(changed).Add(org).Intersect(area)
		src := dst.Sub(org).Intersect(img.Rect)
		for y := src.Min.Y; y < src.Max.Y; y++ {
			so := img.PixOffset(src.Min.X, y)
			do := b.buf.PixOffset(src.Min.X+org.X, y+org.Y)
			copy(b.buf.Pix[do:do+4*src.Dx()], img.Pix[so:so+4*src.Dx()])
		}
	})
	if t.status != "" {
		sr := image.Rect(0, b.h-int(math.Ceil(statusH*b.scale))-1, b.w, b.h)
		if dst.Overlaps(sr) {
			b.paintPage()
			return area
		}
	}
	b.blitAssistRect(dst) // assistant_panel.go
	b.blitVTabsRect(dst)  // vtabs_paint.go
	return dst
}

func (b *Browser) paintChrome() {
	p := b.painter(b.buf)
	w := b.uiW()
	t := b.cur()
	if !b.phoneLayout() { // phone_layout.go: no tab strip
		p.rect(geom.RectXYWH(0, 0, w, tabH), colChrome)
		b.paintTabStrip(p) // tabstrip.go
	}

	// toolbar
	tbTop, tbH := b.toolbarBand() // phone_layout.go
	p.rect(geom.RectXYWH(0, tbTop, w, tbH), colToolbar)
	p.rect(geom.RectXYWH(0, tbTop+tbH-1, w, 1), colBorder)
	for _, name := range b.navButtons() {
		r := b.buttonRect(name)
		enabled := t != nil && (name == "reload" || name == "back" && t.back || name == "forward" && t.fwd)
		if b.hoverBtn == name && enabled {
			p.round(r.Inset(1, 1, 1, 1), 15, colHover)
		}
		col := colIcon
		if !enabled {
			col = colIconOff
		}
		cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
		switch name {
		case "back":
			p.arrow(cx, cy, -1, col)
		case "forward":
			p.arrow(cx, cy, 1, col)
		case "reload":
			if t != nil && (t.loading || t.hung) {
				p.cross(cx, cy, 5, 1.8, col)
			} else {
				p.reloadIcon(cx, cy, col)
			}
		}
	}
	// address bar
	ar := b.addressRect()
	p.round(ar, ar.H()/2, colField)
	if b.addrFocus {
		p.strokeRound(ar.Inset(1, 1, 1, 1), ar.H()/2-1, 2, colFocus)
	} else {
		p.strokeRound(ar.Inset(0.5, 0.5, 0.5, 0.5), ar.H()/2, 1, colBorder)
	}
	p.c.Save()
	tx := b.addrTextX()
	tr := b.addrTextRight()
	// left of the text: the site icon; right of it: the in-bar icons
	p.c.ClipRect(geom.Rect{Min: geom.Pt(ar.Min.X+30, ar.Min.Y+2), Max: geom.Pt(math.Max(ar.Min.X+30, tr), ar.Max.Y-2)})
	base := p.baseline(ar.Min.Y, ar.H())
	str := string(b.addr)
	maxW := math.Max(1, tr-tx) // unfocused text ends with an ellipsis, never a cut glyph
	if str == "" && !b.addrFocus {
		p.text(addrPlaceholder(), tx, base, maxW, colTextDim) // a11y.go
	}
	// keep the caret visible
	off := b.addrScroll()
	if b.addrFocus {
		s0, s1 := min(b.anchor, b.caret), max(b.anchor, b.caret)
		if s0 != s1 {
			x0 := tx - off + p.measure(string(b.addr[:s0]))
			x1 := tx - off + p.measure(string(b.addr[:s1]))
			p.rect(geom.Rect{Min: geom.Pt(x0, ar.Min.Y+6), Max: geom.Pt(x1, ar.Max.Y-6)}, colSel)
		}
	}
	caretX := tx - off + p.measure(string(b.addr[:min(b.caret, len(b.addr))]))
	if b.addrFocus && b.preedit != "" {
		// IME preedit: drawn (underlined) at the caret, not yet inserted
		before, after := string(b.addr[:b.caret]), string(b.addr[b.caret:])
		p.text(before+b.preedit+after, tx-off, base, 0, colText)
		pw := p.measure(b.preedit)
		p.rect(geom.RectXYWH(caretX, base+2, pw, 1.2), colText)
		caretX += pw
	} else if b.addrFocus {
		p.text(str, tx-off, base, 0, colText) // scrolled to the caret, clipped
	} else {
		b.paintAddrUnfocused(p, str, tx, base, maxW) // addr_elide.go: the registrable domain stays visible
	}
	if b.addrFocus && (time.Since(b.blinkStart)/(530*time.Millisecond))%2 == 0 {
		p.rect(geom.RectXYWH(caretX, ar.Min.Y+7, 1.2, ar.H()-14), colText)
	}
	p.c.Restore()
	b.paintStarButton(p)      // toolbar_layout.go: bookmark star
	b.paintMenuButton(p)      // menu.go
	b.paintPhoneButtons(p)    // phone_layout.go: tab count
	b.paintDownloadsButton(p) // downloads.go
	b.paintAssistButton(p)    // assistant_panel.go
	b.paintShield(p)          // shield.go
	b.paintJSButtons(p)       // jsbutton.go
	b.paintPrivateLabel(p)    // private.go
	b.paintSiteIcon(p)        // siteinfo.go
	b.paintKeyIcon(p)         // passwords.go
	b.paintCaptureIcon(p)     // capturebar.go
	b.paintReaderButton(p)    // reader.go
	b.paintXLChip(p)          // translate.go
	b.paintBookmarkBar(p)     // bookmarkbar.go
	b.paintAgentBar(p)        // agent_ui.go
	b.paintSessionBar(p)      // sessionbar.go
	b.paintFocusRing(p)       // focus.go
	// zoom indicator
	if pct := b.tabZoomPercent(t); t != nil && pct != 100 {
		z := i18n.Format(i18n.Percent(pct))
		zw := p.measure(z)
		p.text(z, ar.Max.X-zw-14, base, 0, colTextDim)
	}
	// loading progress bar
	if t != nil && t.loading {
		el := time.Since(t.loadStart).Seconds()
		frac := 1 - math.Exp(-el/1.5)
		p.rect(geom.RectXYWH(0, tbTop+tbH-2, w*(0.1+0.85*frac), 2), colProgress)
	}
}

func (b *Browser) spinner(p *painter, cx, cy float64, start time.Time) {
	a := math.Mod(time.Since(start).Seconds()*2*math.Pi, 2*math.Pi)
	var path gfx.Path
	path.Arc(cx, cy, 5.5, a, a+math.Pi*1.4, false)
	p.c.Stroke(&path, gfx.StrokeStyle{Width: 2, Cap: gfx.RoundCap}, colProgress)
}
