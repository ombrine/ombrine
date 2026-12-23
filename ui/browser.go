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
	"strings"
	"sync"
	"time"

	"browser/engine"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/netload"
	"browser/platform"
	"browser/profile"
)

// Config configures the GUI browser.
type Config struct {
	Width, Height int     // initial window size (px)
	DPR           float64 // initial page zoom; <= 0: the display scale factor (platform.Scaler), else 1
	Scripting     bool
	SearchURL     string // "internal" (default, about:search), "ddg", or a search URL prefix
	// Resolver checks ambiguous address-bar input (default net.DefaultResolver).
	Resolver   HostResolver
	Home       string // initial URL ("" = about:blank)
	Quiet      bool   // do not print console messages
	ForcedDark bool   // forced dark reading mode (toggled with Ctrl+Shift+D)

	// Profile is the user profile (cookies, HSTS, cache, localStorage,
	// history, bookmarks). nil uses a private in-memory profile. The
	// caller opens and closes it (Run does not close it).
	Profile *profile.Profile

	// Window, if set, is used instead of opening a platform window
	// (tests). Run closes it on exit.
	Window platform.Window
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
	img       *image.RGBA // last frame (device px of page area)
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
	optSeq    uint64       // engSeq when the UI last showed a URL ahead of the engine (setAddrOptimistic)
	dialog    *dialogState // JavaScript dialog waiting for an answer (dialog.go)
}

// Browser is the running GUI.
type Browser struct {
	cfg   Config
	win   platform.Window
	clip  platform.Clipboard
	prof  *profile.Profile
	scale float64 // UI scale: device px per chrome px (platform.Scaler)
	ch    int     // chrome height in device px (0 while fullscreen)

	fullscreen bool // the window is fullscreen (chrome hidden)
	primary    platform.PrimarySelection
	textInput  platform.TextInput
	preedit    string // IME preedit shown in the address bar
	caretRect  image.Rectangle
	caretOK    bool
	lastPrim   string // last text written to PRIMARY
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
	navSeq         uint64 // bumped to drop a pending ambiguous-input DNS check

	// fullscreen notice ("Press Esc to exit full screen")
	fsNoticeUntil time.Time
	fsNoticeText  string
	fsNoticeHost  string // host of the page that requested fullscreen ("" for F11)

	zoomAcc float64 // Ctrl+wheel delta (chrome px) not yet turned into a zoom step (wheelzoom.go)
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
	win := cfg.Window
	if win == nil {
		var err error
		win, err = platform.Open("Browser", cfg.Width, cfg.Height+int(chromeH))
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
		loader: prof.NewLoader(),
		fonts:  text.NewFontDB(),
		ui:     make(chan func(), 4096),
		wake:   make(chan struct{}, 1),
	}
	if s, ok := win.(platform.Scaler); ok {
		if f := s.ScaleFactor(); f > 0 && f <= 8 {
			b.scale = f
		}
	}
	if b.cfg.DPR <= 0 {
		b.cfg.DPR = b.scale // default page zoom: the display scale (100%)
	}
	b.updateChromeHeight()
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
	b.face = b.fonts.Match([]string{"sans-serif"}, 400, text.StyleNormal, 100)
	b.w, b.h = win.Size()
	if started != nil {
		started(b)
	}
	b.newTab(cfg.Home)
	if cfg.Home == "" {
		b.focusAddress()
	}
	b.loop()
	for _, t := range b.tabs {
		b.closePage(t.page)
	}
	b.waitPagesClosed(pageCloseWait)
	return win.Close()
}

// pageCloseWait bounds how long Run waits for closed pages to shut down.
const pageCloseWait = 5 * time.Second

// closePage shuts a page down without blocking the UI goroutine; Run
// waits for every page closed this way (waitPagesClosed).
func (b *Browser) closePage(p *engine.Page) {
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

// updateChromeHeight recomputes the chrome height in device px.
func (b *Browser) updateChromeHeight() {
	if b.fullscreen {
		b.ch = 0
		return
	}
	b.ch = int(math.Round(chromeH * b.scale))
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
	return max(b.w, 1), h
}

func (b *Browser) newTab(u string) *tab { return b.newTabWith(u, engine.Sandbox{}) }

// newTabWith opens a tab whose top-level browsing context has the
// sandboxing flags sb (a popup of a sandboxed frame keeps its sandbox:
// engine.Config.OnOpenSandboxedTab).
func (b *Browser) newTabWith(u string, sb engine.Sandbox) *tab {
	if len(b.tabs) >= maxTabs {
		return nil
	}
	t := &tab{zoom: b.cfg.DPR, title: "New Tab"}
	pw, ph := b.pageSize()
	t.page = engine.NewPage(engine.Config{
		Width: pw, Height: ph, DPR: t.zoom,
		Loader: b.loader, Profile: b.prof, Fonts: b.fonts, ScriptingEnabled: b.cfg.Scripting, Clipboard: b.clip,
		Primary: b.primary, ForcedDark: b.cfg.ForcedDark, Sandbox: sb,
		OnFrame: func(img *image.RGBA, dirty image.Rectangle) {
			t.mu.Lock()
			if t.img == nil || t.img.Rect != img.Rect {
				t.img = image.NewRGBA(img.Rect)
				dirty = img.Rect
			}
			// only the changed region (the engine reports what differs
			// from the previous frame)
			dirty = dirty.Intersect(img.Rect)
			for y := dirty.Min.Y; y < dirty.Max.Y; y++ {
				o := img.PixOffset(dirty.Min.X, y)
				copy(t.img.Pix[o:o+4*dirty.Dx()], img.Pix[o:o+4*dirty.Dx()])
			}
			t.mu.Unlock()
			b.post(func() {
				if b.cur() == t {
					b.pgRect = b.pgRect.Union(dirty)
				}
			})
		},
		OnTitle: func(s string) {
			s = clipRunes(s, maxTitleDisplay)
			b.post(func() { t.title = s; b.dirtyCh = true })
		},
		OnFullscreen: func(on bool, origin string) { b.post(func() { b.pageFullscreen(t, on, origin) }) },
		OnCaretRect: func(r image.Rectangle, ok bool) {
			b.post(func() {
				if b.cur() == t {
					b.caretRect, b.caretOK = r, ok
					b.updateTextInputRect()
				}
			})
		},
		OnFavicon: func(img image.Image) {
			b.post(func() {
				t.icon = img
				b.dirtyCh = true
				if b.cur() == t {
					b.updateWindowIcon()
				}
			})
		},
		// OnURL is the URL the address bar must show: the committed URL,
		// or the URL of a pending browser-initiated navigation. It is
		// also recorded in t.engURL so a dropped post is repaired by the
		// UI ticker (syncURL).
		OnURL: func(s string) {
			t.mu.Lock()
			t.engURL = s
			t.engSeq++
			t.mu.Unlock()
			b.post(func() { b.applyURL(t, s) })
		},
		OnLoading: func(l bool) {
			b.post(func() {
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
			b.post(func() { t.back, t.fwd = bk, fw; b.dirtyCh = true })
		},
		OnStatus: func(s string) {
			s = clipRunes(s, maxStatusDisplay)
			b.post(func() { t.status = s; b.dirtyPg = true })
		},
		OnCursor: func(c platform.Cursor) { b.post(func() { t.cursor = c; b.updateCursor() }) },
		// the engine calls these only for page-initiated new tabs that
		// passed its policy, sandbox popup and user activation checks
		OnNewTab: func(r engine.NewTabRequest) { b.post(func() { b.openTabFromPage(r) }) },
		OnConsole: func(level, msg string) {
			if !b.cfg.Quiet {
				fmt.Fprintf(os.Stderr, "console.%s: %s\n", level, engine.TerminalSafe(msg))
			}
		},
		OnJSDialog: b.dialogHandler(t),
	})
	b.tabs = append(b.tabs, t)
	b.switchTab(len(b.tabs) - 1)
	if u != "" {
		b.navigateInput(t, u)
	}
	return t
}

func (b *Browser) closeTab(i int) {
	if i < 0 || i >= len(b.tabs) {
		return
	}
	t := b.tabs[i]
	b.answerDialog(t, engine.DialogResult{Abort: true})
	b.closePage(t.page)
	b.tabs = append(b.tabs[:i], b.tabs[i+1:]...)
	if len(b.tabs) == 0 {
		b.quit = true
		return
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
	// background tabs stop painting and free their frame and tile
	// buffers, pause animations and report visibilityState "hidden"
	if old != nil && old != t {
		old.page.SetVisible(false)
	}
	t.page.SetVisible(true)
	if t.editing {
		b.addr = []rune(t.typed)
	} else {
		b.addr = addrText(t.url)
		b.addrFocus = false
	}
	pw, ph := b.pageSize()
	t.page.SendInput(platform.ResizeEvent{W: pw, H: ph})
	b.dirtyCh, b.dirtyPg = true, true
	b.updateCursor()
	b.caretOK = false
	b.updateWindowIcon()
}

func displayURL(s string) string {
	if s == "about:blank" {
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
			u = SearchFor(c.Text, b.cfg.SearchURL)
		}
		b.setAddrOptimistic(t, displayURL(u))
		b.userAction(t).Navigate(u)
		return
	}
	seq := b.navSeq
	b.setAddrOptimistic(t, c.Text)
	resolver := b.cfg.Resolver
	go func() {
		ok := HostResolves(context.Background(), resolver, c.Host, ambiguousLookupTimeout)
		b.postUser(func() {
			if b.navSeq != seq || !b.hasTab(t) {
				return
			}
			u := c.URL
			if !ok {
				u = SearchFor(c.Text, b.cfg.SearchURL)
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
	b.anchor, b.caret = 0, len(b.addr)
	b.blinkStart = time.Now()
	b.dirtyCh = true
	b.updateTextInputRect()
}

func (b *Browser) updateCursor() {
	c := platform.CursorDefault
	if b.inPage {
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
			b.tickFullscreenNotice()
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
		if b.dirtyCh || b.dirtyPg || !b.pgRect.Empty() {
			b.render()
		}
	}
}

func (b *Browser) handle(ev platform.Event) {
	switch e := ev.(type) {
	case platform.CloseEvent:
		b.quit = true
	case platform.ResizeEvent:
		if e.W > 0 && e.H > 0 {
			b.w, b.h = e.W, e.H
			b.syncFullscreen()
			b.resizePage()
		}
	case platform.ScaleEvent:
		b.rescale(e.Scale)
	case platform.ExposeEvent:
		b.dirtyCh, b.dirtyPg = true, true
	case platform.FocusEvent:
		if t := b.cur(); t != nil {
			t.page.SendInput(e)
		}
	case platform.MouseEvent:
		b.handleMouse(e)
	case platform.WheelEvent:
		b.handleWheel(e)
	case platform.KeyEvent:
		b.handleKey(e)
	case platform.CompositionEvent:
		b.handleComposition(e)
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
	// steps are relative to the default zoom (the display scale), so
	// "100%" is always the default
	steps := []float64{0.5, 0.67, 0.75, 0.8, 0.9, 1, 1.1, 1.25, 1.5, 1.75, 2, 2.5, 3}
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
	case dir == 0:
		i = 5
	}
	t.zoom = steps[i] * base
	t.page.SetZoom(t.zoom)
	b.dirtyCh = true
}

// ---------------------------------------------------------------------------
// Layout of chrome hit regions

func (b *Browser) tabRects() ([]geom.Rect, geom.Rect) {
	n := len(b.tabs)
	avail := b.uiW() - 8 - 36
	w := tabMaxW
	if n > 0 && avail/float64(n) < w {
		w = math.Max(tabMinW, avail/float64(n))
	}
	out := make([]geom.Rect, n)
	x := 8.0
	for i := range out {
		out[i] = geom.RectXYWH(x, 4, w-2, tabH-4)
		x += w
	}
	return out, geom.RectXYWH(x+4, 6, 24, tabH-10)
}

func (b *Browser) buttonRect(name string) geom.Rect {
	y := tabH + (toolH-30)/2
	switch name {
	case "back":
		return geom.RectXYWH(6, y, btnW, 30)
	case "forward":
		return geom.RectXYWH(6+btnW, y, btnW, 30)
	case "reload":
		return geom.RectXYWH(6+2*btnW, y, btnW, 30)
	}
	return geom.Rect{}
}

func (b *Browser) addressRect() geom.Rect {
	x := 6 + 3*btnW + 8
	return geom.RectXYWH(x, tabH+6, b.uiW()-x-12-starW, toolH-12)
}

// inAddressBar reports whether the window point (device px) is over the
// address bar.
func (b *Browser) starRect() geom.Rect {
	ar := b.addressRect()
	return geom.RectXYWH(ar.Max.X+2, ar.Min.Y, starW-4, ar.H())
}

func (b *Browser) inAddressBar(x, y int) bool {
	return b.chromeShown() && b.addressRect().Contains(geom.Pt(float64(x)/b.scale, float64(y)/b.scale))
}

func (b *Browser) buttonAt(x, y float64) string {
	pt := geom.Pt(x, y)
	for _, n := range []string{"back", "forward", "reload"} {
		if b.buttonRect(n).Contains(pt) {
			return n
		}
	}
	if b.starRect().Contains(pt) {
		return "star"
	}
	tabs, plus := b.tabRects()
	if plus.Contains(pt) {
		return "newtab"
	}
	for i, r := range tabs {
		if r.Contains(pt) {
			if b.closeRect(r).Inset(-3, -3, -3, -3).Contains(pt) {
				return fmt.Sprintf("close%d", i)
			}
			return fmt.Sprintf("tab%d", i)
		}
	}
	return ""
}

func (b *Browser) closeRect(r geom.Rect) geom.Rect {
	return geom.RectXYWH(r.Max.X-20, r.Min.Y+(r.H()-12)/2, 12, 12)
}

func (b *Browser) handleMouse(e platform.MouseEvent) {
	b.mouseX, b.mouseY = e.X, e.Y
	t := b.cur()
	inPage := e.Y >= b.ch && e.Kind != platform.MouseLeave
	if b.pressBtn == "page" && e.Kind != platform.MouseDown {
		inPage = true // keep sending to the page while a button is held
	}
	if inPage != b.inPage && t != nil {
		if inPage {
			t.page.SendInput(platform.MouseEvent{X: e.X, Y: e.Y - b.ch, Kind: platform.MouseEnter, Mods: e.Mods})
		} else {
			t.page.SendInput(platform.MouseEvent{X: e.X, Y: e.Y - b.ch, Kind: platform.MouseLeave, Mods: e.Mods})
		}
	}
	b.inPage = inPage
	if inPage && t != nil && t.dialog != nil {
		b.dialogMouse(t, e)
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
		if e.Button == platform.ButtonMiddle && strings.HasPrefix(btn, "tab") {
			var i int
			fmt.Sscanf(btn, "tab%d", &i)
			b.closeTab(i)
			return
		}
		if strings.HasPrefix(btn, "tab") {
			var i int
			fmt.Sscanf(btn, "tab%d", &i)
			b.switchTab(i)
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
			b.toggleBookmark()
		case btn == "newtab":
			b.newTab("")
			b.focusAddress()
		case strings.HasPrefix(btn, "close"):
			var i int
			fmt.Sscanf(btn, "close%d", &i)
			b.closeTab(i)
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

func (b *Browser) addrTextX() float64 { return b.addressRect().Min.X + 12 }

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
	t := b.cur()
	if t != nil && t.dialog != nil && !b.addrFocus && !(e.Key == "Escape" && b.fullscreen) && b.dialogKey(t, e) {
		return
	}
	if e.Down && b.shortcut(e) {
		return
	}
	if t != nil && t.dialog != nil && !b.addrFocus {
		return // the page is blocked by its dialog
	}
	if b.addrFocus {
		if e.Down {
			b.addrKey(e)
		}
		return
	}
	if t != nil {
		t.page.SendInput(e)
	}
}

// shortcut handles browser-level shortcuts; true if consumed.
func (b *Browser) shortcut(e platform.KeyEvent) bool {
	t := b.cur()
	ctrl, alt, shift := accelMods(e.Mods), e.Mods.Alt(), e.Mods.Shift()
	tabCtrl := e.Mods.Ctrl() // Ctrl+Tab stays Ctrl on macOS
	key := strings.ToLower(e.Key)
	switch {
	case e.Key == "F11", runtime.GOOS == "darwin" && e.Mods.Ctrl() && e.Mods.Meta() && key == "f":
		b.toggleFullscreen()
	case e.Key == "Escape" && b.fullscreen:
		// Escape always leaves fullscreen (there is no keyboard lock),
		// whatever has focus
		if b.addrFocus {
			b.blurAddress()
		}
		b.setFullscreen(false)
		// the page leaves element fullscreen too (also when the window
		// cannot change state)
		for _, x := range b.tabs {
			x.page.SetFullscreenState(false)
		}
	case ctrl && !shift && key == "d":
		b.toggleBookmark()
	case ctrl && !shift && key == "h":
		b.openInternal("about:history")
	case ctrl && shift && key == "o":
		b.openInternal("about:bookmarks")
	case ctrl && shift && (e.Key == "Delete" || e.Key == "Backspace"):
		b.openInternal("about:settings")
	case ctrl && key == "l", alt && key == "d", e.Key == "F6":
		b.focusAddress()
	case ctrl && key == "q":
		b.quit = true
	case ctrl && key == "t":
		b.newTab("")
		b.focusAddress()
	case ctrl && key == "w":
		b.closeTab(b.active)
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
	case alt && e.Key == "ArrowLeft":
		if t != nil {
			b.userAction(t).Back()
		}
	case alt && e.Key == "ArrowRight":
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
	case ctrl && key == "0":
		b.zoom(0)
	case ctrl && shift && key == "d":
		b.toggleDark()
	default:
		return false
	}
	return true
}

func (b *Browser) addrKey(e platform.KeyEvent) {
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
	p := &painter{face: b.face, size: 13, scale: b.scale}
	if img != nil {
		p.c = gfx.NewCanvas(img)
		p.c.SetTransform(geom.Scale(b.scale, b.scale)) // chrome px → device px
	}
	return p
}

func (b *Browser) render() {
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
	if r := b.paintFullscreenNotice(); !r.Empty() {
		dirty = dirty.Union(r)
	}
	if b.dirtyCh && b.chromeShown() {
		b.paintChrome()
		dirty = dirty.Union(image.Rect(0, 0, w, b.ch+int(3*b.scale)+1))
	}
	b.dirtyCh, b.dirtyPg = false, false
	if !dirty.Empty() {
		_ = b.win.Present(b.buf, dirty)
	}
	if t := b.cur(); t != nil {
		title := "Browser"
		if t.title != "" {
			title = t.title + " — Browser"
		}
		if title != b.lastTitle {
			b.lastTitle = title
			b.win.SetTitle(title)
		}
	}
}

func (b *Browser) paintPage() {
	t := b.cur()
	area := image.Rect(0, b.ch, b.w, b.h)
	if t == nil {
		fill(b.buf, area, color.RGBA{255, 255, 255, 255})
		return
	}
	t.mu.Lock()
	img := t.img
	if img != nil {
		blit(b.buf, img, 0, b.ch)
		// clear what the frame does not cover
		if img.Rect.Dx() < b.w {
			fill(b.buf, image.Rect(img.Rect.Dx(), b.ch, b.w, b.h), color.RGBA{255, 255, 255, 255})
		}
		if b.ch+img.Rect.Dy() < b.h {
			fill(b.buf, image.Rect(0, b.ch+img.Rect.Dy(), b.w, b.h), color.RGBA{255, 255, 255, 255})
		}
	} else {
		fill(b.buf, area, color.RGBA{255, 255, 255, 255})
	}
	t.mu.Unlock()
	if t.status != "" {
		p := b.painter(b.buf)
		s := t.status
		tw := math.Min(p.measure(s)+16, b.uiW()*0.6)
		r := geom.RectXYWH(0, b.uiH()-statusH, tw, statusH)
		p.rect(r, colToolbar)
		p.c.StrokeRect(r.Inset(0.5, 0.5, -1, -1), gfx.StrokeStyle{Width: 1}, colBorder)
		p.text(s, 8, p.baseline(r.Min.Y, r.H()), tw-14, colTextDim)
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
	dst := r.Add(image.Pt(0, b.ch)).Intersect(area)
	t.mu.Lock()
	img := t.img
	if img != nil {
		src := dst.Sub(image.Pt(0, b.ch)).Intersect(img.Rect)
		for y := src.Min.Y; y < src.Max.Y; y++ {
			so := img.PixOffset(src.Min.X, y)
			do := b.buf.PixOffset(src.Min.X, y+b.ch)
			copy(b.buf.Pix[do:do+4*src.Dx()], img.Pix[so:so+4*src.Dx()])
		}
	}
	t.mu.Unlock()
	if t.status != "" {
		sr := image.Rect(0, b.h-int(math.Ceil(statusH*b.scale))-1, b.w, b.h)
		if dst.Overlaps(sr) {
			b.paintPage()
			return area
		}
	}
	return dst
}

func (b *Browser) paintChrome() {
	p := b.painter(b.buf)
	w := b.uiW()
	t := b.cur()
	p.rect(geom.RectXYWH(0, 0, w, tabH), colChrome)
	// tabs
	rects, plus := b.tabRects()
	for i, r := range rects {
		tb := b.tabs[i]
		col := colTabIdle
		if i == b.active {
			col = colTabActive
		}
		var path gfx.Path
		path.RoundRect(r.Min.X, r.Min.Y, r.W(), r.H()+6, gfx.CornerRadii{{X: 7, Y: 7}, {X: 7, Y: 7}, {}, {}})
		p.c.Fill(&path, gfx.NonZero, col)
		if b.hoverBtn == fmt.Sprintf("tab%d", i) && i != b.active {
			p.round(r, 7, colHover)
		}
		title := tb.title
		if title == "" {
			title = clipRunes(displayURL(tb.url), maxTitleDisplay)
			if title == "" {
				title = "New Tab"
			}
		}
		tx := r.Min.X + 10
		if tb.loading {
			b.spinner(p, r.Min.X+14, r.Min.Y+r.H()/2, tb.loadStart)
			tx += 16
		} else if tb.icon != nil {
			ib := tb.icon.Bounds()
			p.c.DrawImage(tb.icon, geom.RectXYWH(float64(ib.Min.X), float64(ib.Min.Y), float64(ib.Dx()), float64(ib.Dy())),
				geom.RectXYWH(r.Min.X+8, r.Min.Y+(r.H()-16)/2, 16, 16), true)
			tx += 20
		}
		p.text(title, tx, p.baseline(r.Min.Y, r.H()), r.Max.X-24-tx, colText)
		cr := b.closeRect(r)
		if b.hoverBtn == fmt.Sprintf("close%d", i) {
			p.round(cr.Inset(-3, -3, -3, -3), 8, colHover)
		}
		p.cross(cr.Min.X+6, cr.Min.Y+6, 3.5, 1.4, colTextDim)
	}
	if b.hoverBtn == "newtab" {
		p.round(plus, 6, colHover)
	}
	p.plus(plus.Min.X+12, plus.Min.Y+plus.H()/2, 5.5, 1.6, colIcon)

	// toolbar
	p.rect(geom.RectXYWH(0, tabH, w, toolH), colToolbar)
	p.rect(geom.RectXYWH(0, chromeH-1, w, 1), colBorder)
	for _, name := range []string{"back", "forward", "reload"} {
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
	p.c.ClipRect(ar.Inset(2, 10, 2, 10))
	tx := b.addrTextX()
	base := p.baseline(ar.Min.Y, ar.H())
	str := string(b.addr)
	if str == "" && !b.addrFocus {
		p.text("Search or enter address", tx, base, 0, colTextDim)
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
	} else {
		p.text(str, tx-off, base, 0, colText)
	}
	if b.addrFocus && (time.Since(b.blinkStart)/(530*time.Millisecond))%2 == 0 {
		p.rect(geom.RectXYWH(caretX, ar.Min.Y+7, 1.2, ar.H()-14), colText)
	}
	p.c.Restore()
	// bookmark star
	if t != nil && bookmarkable(t.url) {
		sr := b.starRect()
		col := colIconOff
		if b.isBookmarked(t) {
			col = colFocus
		}
		p.star(sr.Min.X+sr.W()/2, sr.Min.Y+sr.H()/2, 8, b.isBookmarked(t), col)
	}
	// zoom indicator
	if t != nil && math.Abs(t.zoom-b.cfg.DPR) > 0.01 {
		z := fmt.Sprintf("%d%%", int(math.Round(t.zoom/b.cfg.DPR*100)))
		zw := p.measure(z)
		p.text(z, ar.Max.X-zw-14, base, 0, colTextDim)
	}
	// loading progress bar
	if t != nil && t.loading {
		el := time.Since(t.loadStart).Seconds()
		frac := 1 - math.Exp(-el/1.5)
		p.rect(geom.RectXYWH(0, chromeH-2, w*(0.1+0.85*frac), 2), colProgress)
	}
}

func (b *Browser) spinner(p *painter, cx, cy float64, start time.Time) {
	a := math.Mod(time.Since(start).Seconds()*2*math.Pi, 2*math.Pi)
	var path gfx.Path
	path.Arc(cx, cy, 5.5, a, a+math.Pi*1.4, false)
	p.c.Stroke(&path, gfx.StrokeStyle{Width: 2, Cap: gfx.RoundCap}, colProgress)
}
