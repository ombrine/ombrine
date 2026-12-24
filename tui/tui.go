// Package tui is the text-mode browser (cmd/browser -text): a links /
// w3m / lynx style user interface in a terminal, on the real engine. One
// engine.Page in text mode (cell metrics, see engine/textgrid.go) renders
// documents into textgrid.Grids; the TUI keeps the latest grid, scrolls
// it locally, highlights and activates links and form fields, edits
// fields inline and shows JS dialogs, prompts and a status line.
//
// Everything page-derived that reaches the terminal goes through the
// vt.Screen, which sanitizes every character (tui/vt/safe.go).
package tui

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"time"

	"browser/dom"
	"browser/download"
	"browser/engine"
	"browser/internal/brand"
	"browser/internal/i18n"
	"browser/layout"
	"browser/netload"
	"browser/platform"
	"browser/platform/term"
	"browser/profile"
	"browser/textgrid"
	"browser/tui/vt"
	"browser/ui"
)

// Terminal is the terminal the TUI runs in (platform/term.Term; tests
// use a fake).
type Terminal interface {
	io.Reader
	io.Writer
	Size() (cols, rows int, err error)
	Resized() <-chan struct{}
	Raw() error
	Restore() error
}

// Config configures Run.
type Config struct {
	Home      string           // start page (URL or search text; "" = about:help)
	Profile   *profile.Profile // cookies, history, bookmarks, downloads (nil: in memory)
	Private   bool
	Scripting bool
	SearchURL string // address-prompt search (see ui.ResolveInput); "" = the profile's engine
	Images    bool   // load and show images where the terminal can (else [alt]; toggle: i)
	// ImageProto is the inline image protocol: auto (detect: DA1,
	// XTGETTCAP, XTVERSION, the kitty query, the environment), sixel,
	// kitty, iterm2 or none.
	ImageProto string
	// Reader starts in reader view (the first page's article; v toggles).
	Reader bool
	// Bidi: how lines with right-to-left text are sent: "visual",
	// "logical" (the terminal reorders lines: Terminal.app, Konsole) or
	// "auto"/"" (detected from the environment).
	Bidi string
	// Colors is the colour depth: auto (detect), truecolor, 256, 16 or
	// mono. PageColors starts with the page's own colours (toggle: c).
	Colors     string
	PageColors bool

	// Term is the terminal (nil: the process's, platform/term).
	Term Terminal
	// Getenv replaces os.Getenv (colour detection; tests).
	Getenv func(string) string
	// Loader replaces the profile's loader (tests).
	Loader *netload.Loader
	// ConsoleLog, if set, receives the pages' console errors and warnings
	// (consolelog.go; the GUI's console, about:inspect, has no text-mode
	// counterpart).
	ConsoleLog io.Writer
}

// Run runs the text-mode browser until the user quits.
func Run(cfg Config) (err error) {
	t := cfg.Term
	if t == nil {
		pt, err := term.Open()
		if err != nil {
			return err
		}
		defer pt.Close()
		t = pt
	}
	if err := t.Raw(); err != nil {
		return err
	}
	var restoreStderr func()
	if cfg.Term == nil {
		// T-4: engine log and panic lines must not draw over the screen
		// (or reach the terminal unsanitised): held while the TUI runs,
		// written sanitised after it has left the alternate screen
		restoreStderr = holdStderr()
	}
	defer func() {
		// the terminal settings first (output processing on), then the
		// held lines
		t.Restore()
		if restoreStderr != nil {
			restoreStderr()
		}
	}()
	a := newApp(cfg, t)
	if cfg.Term == nil {
		// a closed terminal, kill or interrupt: leave the alternate screen
		// and restore the terminal settings on the way out
		a.sig = make(chan os.Signal, 1)
		signal.Notify(a.sig, termSignals...)
		defer signal.Stop(a.sig)
		if len(jobSignals) > 0 {
			// Ctrl-Z, kill -TSTP and fg (jobctl.go)
			a.job = make(chan os.Signal, 2)
			signal.Notify(a.job, jobSignals...)
			defer signal.Stop(a.job)
		}
	} else if testJobSignals != nil {
		a.job = testJobSignals
	}
	defer func() {
		if e := recover(); e != nil {
			a.scr.Leave()
			t.Restore()
			panic(e)
		}
	}()
	return a.run()
}

// holdStderr points os.Stderr and the log package at a pipe whose
// output is kept (the last 32-64 KiB) and returns the function that
// restores them and writes what was kept through engine.TerminalSafe.
func holdStderr() (restore func()) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil
	}
	orig, origLog := os.Stderr, log.Writer()
	// os.Stderr stays the pipe for the rest of the process: goroutines
	// that outlive Run (pages closing, profile writes) may still read the
	// variable, so it is written once, here. After restore the reader
	// passes everything on, sanitised, to the original stderr.
	os.Stderr = w
	log.SetOutput(w)
	var mu sync.Mutex
	var kept []byte
	pass := false
	go func() {
		tmp := make([]byte, 4096)
		for {
			n, err := r.Read(tmp)
			mu.Lock()
			if pass {
				orig.WriteString(engine.TerminalSafe(string(tmp[:n])))
			} else {
				kept = append(kept, tmp[:n]...)
				if len(kept) > 64<<10 {
					kept = append([]byte("[...]\n"), kept[len(kept)-32<<10:]...)
				}
			}
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return func() {
		log.SetOutput(origLog)
		mu.Lock()
		defer mu.Unlock()
		pass = true
		if len(kept) > 0 {
			orig.WriteString(engine.TerminalSafe(string(kept)))
			kept = nil
		}
	}
}

type mode int

const (
	modeNormal mode = iota
	modePrompt
	modeEdit   // inline text field editing
	modeArea   // textarea editor
	modeSelect // select popup
	modeDialog // JS dialog
	modeHelp
)

// app is the TUI state. Everything runs on the UI goroutine (run);
// engine callbacks and background results are posted (post).
type app struct {
	// *tabState is the current tab (tabs.go): its page, grid, scroll
	// position, title... The other tabs keep theirs in tabs.
	*tabState
	tabs []*tabState
	// bg is set while a background tab's result is applied (onTab)
	bg bool

	sig chan os.Signal
	js  siteJS // J: per-site JavaScript for the session (jssite.go)
	cfg Config
	t   Terminal
	scr *vt.Screen
	dec vt.Decoder
	// prof is the profile (cookies, history, bookmarks, downloads)
	prof *profile.Profile

	loader *netload.Loader
	dl     *download.Manager

	cols, rows int

	mu    sync.Mutex
	queue []func()
	wake  chan struct{}
	input chan []byte
	inErr chan error
	quit  bool

	status     string
	statusErr  bool
	statusTill time.Time

	pageColors    bool
	mode          mode
	prompt        *prompt
	edit          *fieldEdit
	area          *areaEdit
	popup         *selectPopup
	dialog        *jsDialog
	quitAsk       bool
	hints         *hintMode       // f / F: link hints (hints.go)
	img           imageState      // inline images (images.go)
	dlLine        string          // active downloads, for the status line (downloads.go)
	jsHinted      map[string]bool // sites told that JavaScript is off (jshint.go)
	readerStarted bool            // Config.Reader applied (reader.go)
	job           chan os.Signal  // SIGTSTP/SIGCONT (jobctl.go); nil: no job control
	suspended     bool

	// authQueue: sign-in prompts waiting (authprompt.go)
	authQueue []*jsDialog
}

func newApp(cfg Config, t Terminal) *app {
	getenv := cfg.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	prof := cfg.Profile
	if prof == nil {
		prof = profile.OpenInMemory()
	}
	a := &app{cfg: cfg, t: t, prof: prof, wake: make(chan struct{}, 1), input: make(chan []byte, 16),
		inErr: make(chan error, 1), pageColors: cfg.PageColors}
	a.tabState = newTabState()
	a.tabs = []*tabState{a.tabState}
	a.cols, a.rows = 80, 24
	if c, r, err := t.Size(); err == nil && c > 0 && r > 0 {
		a.cols, a.rows = c, r
	}
	a.scr = vt.NewScreen(t, a.cols, a.rows, colorProfile(cfg.Colors, getenv))
	if runtime.GOOS != "windows" && !utf8Locale(getenv) {
		// T-5: not a UTF-8 terminal (Windows consoles are switched to UTF-8
		// by platform/term)
		a.scr.SetASCII(true)
	}
	if m, auto, ok := vt.ParseBidiMode(cfg.Bidi); ok {
		if auto {
			m = vt.DetectBidi(getenv)
		}
		a.scr.SetBidi(m) // vt/bidi.go
	}
	return a
}

// colorProfile resolves the -colors setting.
func colorProfile(s string, getenv func(string) string) vt.Profile {
	switch strings.ToLower(s) {
	case "truecolor", "24bit", "true":
		return vt.TrueColor
	case "256":
		return vt.Colors256
	case "16", "8":
		return vt.Colors16
	case "mono", "none", "0", "2":
		return vt.Mono
	}
	return vt.DetectProfile(getenv)
}

// post queues fn to run on the UI goroutine. Goroutine-safe, never
// blocks.
func (a *app) post(fn func()) {
	a.mu.Lock()
	a.queue = append(a.queue, fn)
	a.mu.Unlock()
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *app) runQueued() {
	a.mu.Lock()
	q := a.queue
	a.queue = nil
	a.mu.Unlock()
	for _, fn := range q {
		fn()
	}
}

// pageRows is the height of the page area (between the title bar and
// the status line).
func (a *app) pageRows() int { return max(1, a.rows-1-a.pageTop()) }

// pageTop is the screen row of the first page row: below the title bar
// and, with more than one tab, the tab bar.
func (a *app) pageTop() int {
	if len(a.tabs) > 1 && a.rows >= 8 {
		return 2
	}
	return 1
}

func (a *app) viewportPx() (w, h int) {
	return a.cols * int(textgrid.CellW), a.pageRows() * int(textgrid.CellH)
}

func (a *app) run() error {
	if err := a.scr.Enter(); err != nil {
		return err
	}
	defer a.scr.Leave()
	layout.ScrollbarSize = 0 // no gutter eating grid columns
	a.startProbe()           // images.go: before the first repaint clears the screen
	a.startEngine()
	defer a.closeEngine()
	go a.readInput()
	home := strings.TrimSpace(a.cfg.Home)
	if home == "" {
		home = helpPage // the keys and a few links (keytable.go)
		a.setStatus(i18n.T("tui.tui.start", "{brand} · g: go to URL, /: search, q: quit, ?: help", "brand", brand.Name), false)
	}
	if engine.FirstRunTextHintDue(a.prof) {
		// a new profile: one line instead of the GUI's welcome page
		// (engine/firstrun.go)
		a.setStatus(engine.FirstRunTextHint, false)
		a.statusTill = time.Now().Add(12 * time.Second)
		go engine.MarkFirstRunTextHint(a.prof)
	}
	a.navigateFirst(home) // images.go: after the terminal answered
	escT := time.NewTimer(time.Hour)
	escT.Stop()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	resized := a.t.Resized()
	defer a.imagesLeave()
	for !a.quit {
		if !a.suspended { // (stopped: the screen is the shell's until SIGCONT)
			a.draw()
		}
		select {
		case <-a.wake:
			a.runQueued()
		case b := <-a.input:
			for _, ev := range a.dec.Feed(b) {
				a.handle(ev)
			}
			if a.dec.Pending() {
				escT.Reset(40 * time.Millisecond)
			}
		case <-escT.C:
			for _, ev := range a.dec.Flush() {
				a.handle(ev)
			}
			if a.dec.Pending() {
				// an unterminated bracketed paste ends after enough idle
				// flushes (vt.Decoder): keep flushing
				escT.Reset(40 * time.Millisecond)
			}
		case <-resized:
			a.resize()
		case s := <-a.sig:
			return &SignalError{Sig: s} // (deferred: the terminal is restored)
		case s := <-a.job:
			a.jobSignal(s) // jobctl.go
		case <-tick.C:
			if a.status != "" && !a.statusTill.IsZero() && time.Now().After(a.statusTill) {
				a.status = ""
			}
			a.probeTimeout()
		case err := <-a.inErr:
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
	return nil
}

func (a *app) readInput() {
	buf := make([]byte, 4096)
	for {
		n, err := a.t.Read(buf)
		if n > 0 {
			b := make([]byte, n)
			copy(b, buf[:n])
			a.input <- b
		}
		if err != nil {
			a.inErr <- err
			return
		}
	}
}

func (a *app) startEngine() {
	a.loader = a.cfg.Loader
	if a.loader == nil {
		a.loader = a.prof.NewLoader()
	}
	a.dl = a.newDownloads()
	a.page = a.newPage(a.tabState)
}

// newPage makes the engine page of tab t (text mode, the TUI's
// callbacks, which update t whether or not it is the current tab).
func (a *app) newPage(t *tabState) *engine.Page {
	w, h := a.viewportPx()
	return engine.NewPage(engine.Config{
		Width: w, Height: h, DPR: 1,
		Loader: a.loader, Profile: a.prof, Fonts: engine.TextFonts(), ScriptingEnabled: a.cfg.Scripting,
		TextMode: true, TextImages: a.imagesWanted(), Downloads: a.dl, SiteJSTier: a.js.lookup,
		HelpKeys:    keyTableIn(true), // about:help (keytable.go)
		OnTextFrame: func() { a.post(func() { a.onTab(t, a.gridChanged) }) },
		OnTitle:     func(s string) { a.post(func() { t.title = s }) },
		OnURL:       func(s string) { a.post(func() { t.url = s }) },
		OnLoading: func(l bool) {
			a.post(func() {
				if l && !t.loading {
					t.loadStart = time.Now()
				}
				t.loading = l
				if !l {
					a.readerAutostart(t) // reader.go
				}
			})
		},
		OnReader:   func(st engine.ReaderState) { a.post(func() { t.reader = st }) },
		OnJSDialog: func(r engine.DialogRequest) engine.DialogResult { return a.jsDialogRequest(t, r) },
		OnConsole:  consoleLogger(a.cfg.ConsoleLog), // consolelog.go
		OnDownloadInEmptyTab: func() {
			a.post(func() { a.setStatus(i18n.T("tui.tui.download_started", "download started (D: downloads)"), false) })
		},
		// HTTP authentication (authprompt.go)
		OnAuthPrompt: func(r engine.AuthRequest) engine.AuthResult { return a.authPromptRequest(t, r) },
	})
}

// toggleScripts turns JavaScript on or off: a new page loads the
// current address (the old page's history is dropped).
func (a *app) toggleScripts() {
	if a.toggleSiteScripts() { // jssite.go
		return
	}
	old, u := a.page, a.url
	go old.Close()
	a.cfg.Scripting = !a.cfg.Scripting
	a.page = a.newPage(a.tabState)
	a.docKey, a.grid, a.order, a.cur, a.curNode = nil, nil, nil, -1, nil
	a.scrollFocus, a.hasWantCol = false, false
	if u == "" {
		u = "about:blank"
	}
	a.navigate(u)
	if a.cfg.Scripting {
		a.setStatus(i18n.T("tui.tui.js_on", "JavaScript on"), false)
	} else {
		a.setStatus(i18n.T("tui.tui.js_off", "JavaScript off"), false)
	}
}

func (a *app) closeEngine() {
	pages := make([]*engine.Page, 0, len(a.tabs))
	for _, t := range a.tabs {
		if t.page != nil {
			pages = append(pages, t.page)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	engine.ClosePages(ctx, pages)
	if a.dl != nil {
		done := make(chan struct{})
		go func() {
			a.dl.Close()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}

// newDownloads starts the download manager of the profile.
func (a *app) newDownloads() *download.Manager {
	prof := a.prof
	var protected []string
	if d := prof.Dir(); d != "" {
		protected = append(protected, d)
	}
	if d, err := profile.DefaultDir(); err == nil {
		protected = append(protected, d)
	}
	m := download.NewManager(download.Config{
		Loader:        a.loader,
		Dir:           func() string { return prof.Prefs().Get().DownloadDir },
		Store:         prof.DownloadHistory(),
		Private:       prof.InMemory(),
		ProtectedDirs: protected,
		// automatic downloads: the GUI's per-site answers and setting
		// apply; with no prompt here, other page-initiated downloads
		// without a gesture are refused
		Permissions:     prof.PermissionPrefs(),
		OneFreeDownload: func() bool { return download.OneFreeDownload(prof.Prefs()) },
		OnStart: func(it download.Item) {
			a.post(func() { a.setStatus(i18n.T("tui.tui.downloading", "downloading {name}", "name", it.Name), false) })
		},
	})
	m.Subscribe(func() { a.post(a.downloadsChanged) })
	return m
}

func (a *app) downloadsChanged() {
	a.dlLine = progressLine(a.dl.List()) // downloads.go
	for _, it := range a.dl.List() {
		if it.State == download.StateComplete && !it.End.IsZero() && time.Since(it.End) < 2*time.Second {
			a.setStatus(i18n.T("tui.tui.downloaded", "downloaded {path}", "path", it.Path), false)
		}
	}
}

// navigate loads what the user typed (URL, file or search words).
// The host lookup of ambiguous input runs off the UI goroutine.
func (a *app) navigate(s string) {
	a.userNav = true
	search, prefs := a.cfg.SearchURL, a.prof.Prefs().Get()
	p, t, curURL, readerActive := a.page, a.tabState, a.url, a.reader.Active
	a.loading, a.loadStart = true, time.Now()
	go func() {
		c := ui.ClassifyInput(s)
		u := c.URL
		switch {
		case c.Kind == ui.InputAmbiguous && ui.HostResolves(context.Background(), nil, c.Host, time.Second):
		case c.Kind == ui.InputSearch || c.Kind == ui.InputAmbiguous:
			u = ""
			if search == "" {
				u = profile.SearchURL(prefs, c.Text)
				search = "internal"
			}
			if u == "" {
				u = ui.SearchFor(c.Text, search)
			}
		}
		if u == "" || (!readerActive && sameDocLink(u, curURL)) {
			// Same-document fragment navigation (and empty input) does not
			// fire OnLoading(false), so clear the optimistic loading flag.
			a.post(func() { a.onTab(t, func() { a.loading = false }) })
		}
		if u != "" {
			p.Navigate(u)
		}
	}()
}

func (a *app) setStatus(s string, isErr bool) {
	a.status, a.statusErr = s, isErr
	a.statusTill = time.Now().Add(4 * time.Second)
}

func (a *app) resize() {
	c, r, err := a.t.Size()
	if err != nil || c <= 0 || r <= 0 {
		return
	}
	if c == a.cols && r == a.rows {
		return
	}
	a.cols, a.rows = c, r
	a.scr.Resize(c, r)
	a.resizePages()
	a.imagesResized()
}

// resizePages gives every tab's page the size of the page area (after a
// terminal resize or when the tab bar appears or goes).
func (a *app) resizePages() {
	w, h := a.viewportPx()
	for _, t := range a.tabs {
		if t.page != nil {
			t.page.SendInput(platform.ResizeEvent{W: w, H: h})
		}
		t.wantGrid = true
	}
	a.maybeFetch()
}

// gridChanged is the engine's OnTextFrame.
func (a *app) gridChanged() {
	a.wantGrid = true
	a.maybeFetch()
}

const gridInterval = 50 * time.Millisecond

type gridResult struct {
	g       *textgrid.Grid
	doc     *dom.Document
	scrollY float64
}

// maybeFetch renders a fresh grid on the page's loop (off the UI
// goroutine: a busy page never blocks the UI), at most every
// gridInterval.
func (a *app) maybeFetch() {
	if a.bg || a.fetching || !a.wantGrid || a.fetchDue {
		return // (a background tab fetches when it becomes current)
	}
	if d := time.Since(a.lastGrid); d < gridInterval {
		a.fetchDue = true
		t := a.tabState
		time.AfterFunc(gridInterval-d, func() {
			a.post(func() {
				t.fetchDue = false
				a.onTab(t, a.maybeFetch)
			})
		})
		return
	}
	a.fetching, a.wantGrid = true, false
	a.lastGrid = time.Now()
	p, t := a.page, a.tabState
	opts := a.gridOptions(t)
	go func() {
		var res gridResult
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		ok := p.Do(ctx, func(d *engine.Doc) {
			res.g = d.TextGridWith(opts)
			res.doc = d.Document()
			_, res.scrollY = d.Scroll()
		})
		cancel()
		a.post(func() {
			a.onTab(t, func() {
				a.fetching = false
				if ok && res.g != nil && t.page == p {
					a.setGrid(res)
				}
				a.maybeFetch()
			})
		})
	}()
}

// setGrid installs a freshly rendered grid.
func (a *app) setGrid(res gridResult) {
	g := res.g
	newDoc := res.doc != a.docKey
	a.grid, a.docKey = g, res.doc
	a.order = visualOrder(g)
	if a.url == "" {
		a.url = g.URL
	}
	if g.Title != "" {
		a.title = g.Title
	}
	scrolled := false
	if newDoc {
		a.top = int(res.scrollY / textgrid.CellH)
		a.left = 0
		a.engSeen, a.sentY = res.scrollY, res.scrollY
		a.search.active = false
		a.search.matches = nil
		a.search.idx = -1
		a.cur, a.curNode = -1, nil
		a.scrollFocus, a.hasWantCol = false, false
		a.touched = false
		// values typed into the old document are not sent to the new one
		a.setter = valueSetter{busy: a.setter.busy, then: a.setter.then}
		if a.userNav {
			a.userNav = false
			a.noDialogs.Store(false)
		}
		if !a.bg {
			if a.mode == modeEdit || a.mode == modeArea || a.mode == modeSelect {
				a.mode = modeNormal
				a.edit, a.area, a.popup = nil, nil, nil
			}
			if a.hints != nil {
				a.hints = nil
			}
			if strings.HasPrefix(a.status, i18n.T("tui.keys.loading", "loading {url}", "url", "")) {
				a.status = "" // the link's document is here
			}
			a.jsOffHint(g.URL) // jshint.go
		}
		if g.Focus >= 0 {
			a.setCur(g.Focus) // autofocus (search pages)
			a.reveal(g.Focus)
		} else {
			a.initialFocus()
		}
	} else {
		if res.scrollY != a.engSeen && absF(res.scrollY-a.sentY) >= textgrid.CellH {
			// the page scrolled (fragment, script): follow
			a.top = int(res.scrollY / textgrid.CellH)
			a.sentY = res.scrollY
			scrolled = true
		}
		a.engSeen = res.scrollY
		a.cur = -1
		if a.curNode != nil {
			for i := range g.Elems {
				if g.Elems[i].Node == a.curNode {
					a.cur = i
					break
				}
			}
		}
		if a.cur < 0 {
			a.curNode = nil
			if !a.touched {
				if g.Focus >= 0 {
					a.setCur(g.Focus)
				} else {
					a.initialFocus()
				}
			}
		}
		if a.search.active && a.search.query != "" {
			a.search.find(g)
		}
		if !a.bg {
			a.followEdits(g)
			a.refreshHints(g) // hints.go
		}
	}
	if !a.bg && !a.loading {
		a.readerAutostart(a.tabState) // reader.go
	}
	a.clampScroll()
	if scrolled && (a.cur < 0 || !a.visible(a.cur)) {
		a.firstVisible(1)
		if a.cur >= 0 {
			a.scrollFocus = true
		}
	}
}

func absF(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func (a *app) clampScroll() {
	if a.grid == nil {
		a.top, a.left = 0, 0
		return
	}
	a.top = max(0, min(a.top, a.grid.Rows-a.pageRows()))
	a.left = max(0, min(a.left, a.grid.Cols-a.cols))
}

// scrollTo shows grid row top and tells the engine (debounced).
func (a *app) scrollTo(top int) {
	a.top = top
	a.clampScroll()
	y := float64(a.top) * textgrid.CellH
	if y == a.sentY {
		return
	}
	a.sentY = y
	if a.scrollT != nil {
		a.scrollT.Stop()
	}
	p := a.page
	if p == nil {
		return
	}
	a.scrollT = time.AfterFunc(120*time.Millisecond, func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			p.Do(ctx, func(d *engine.Doc) { d.TextScrollTo(y) })
		}()
	})
}

// do runs fn on the page's loop without blocking the UI.
func (a *app) do(fn func(d *engine.Doc)) {
	p := a.page
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		p.Do(ctx, fn)
	}()
}

// download saves the target of link e through the engine (Doc.TextDownload:
// the engine's link-download rules apply, as for the GUI's Alt+click).
func (a *app) download(e *textgrid.Elem) {
	n := e.Node
	a.do(func(d *engine.Doc) {
		if !d.TextDownload(n) {
			a.post(func() { a.setStatus(i18n.T("tui.tui.cannot_download", "cannot download this link"), true) })
		}
	})
}

func (a *app) back()    { a.userNav = true; a.page.Back() }
func (a *app) forward() { a.userNav = true; a.page.Forward() }
func (a *app) reload() {
	a.userNav = true
	a.loading = true
	a.page.Reload()
}
