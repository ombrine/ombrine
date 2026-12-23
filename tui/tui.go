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
	"sync/atomic"
	"syscall"
	"time"

	"browser/dom"
	"browser/download"
	"browser/engine"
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
	Home      string           // start page (URL or search text; "" = about:blank)
	Profile   *profile.Profile // cookies, history, bookmarks, downloads (nil: in memory)
	Private   bool
	Scripting bool
	SearchURL string // address-prompt search (see ui.ResolveInput); "" = the profile's engine
	Images    bool   // load images (else [alt])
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
	defer t.Restore()
	if cfg.Term == nil {
		// T-4: engine log and panic lines must not draw over the screen
		// (or reach the terminal unsanitised): held while the TUI runs,
		// written sanitised after it has left the alternate screen
		if restore := holdStderr(); restore != nil {
			defer restore()
		}
	}
	a := newApp(cfg, t)
	if cfg.Term == nil {
		// a closed terminal or kill: leave the alternate screen and
		// restore the terminal settings on the way out
		a.sig = make(chan os.Signal, 1)
		signal.Notify(a.sig, syscall.SIGTERM, syscall.SIGHUP)
		defer signal.Stop(a.sig)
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
	os.Stderr = w
	log.SetOutput(w)
	done := make(chan []byte, 1)
	go func() {
		var kept []byte
		tmp := make([]byte, 4096)
		for {
			n, err := r.Read(tmp)
			kept = append(kept, tmp[:n]...)
			if len(kept) > 64<<10 {
				kept = append([]byte("[...]\n"), kept[len(kept)-32<<10:]...)
			}
			if err != nil {
				break
			}
		}
		done <- kept
	}()
	return func() {
		os.Stderr = orig
		log.SetOutput(origLog)
		w.Close()
		var kept []byte
		select {
		case kept = <-done:
		case <-time.After(time.Second):
		}
		r.Close()
		if len(kept) > 0 {
			orig.WriteString(engine.TerminalSafe(string(kept)))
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
	touched bool // a key or click since the document loaded (else the first element follows the loading page)
	sig     chan os.Signal
	// noDialogs dismisses the page's further alert/confirm/prompt
	// dialogs (Ctrl-C in a dialog), until the user navigates: userNav is
	// set by the user's navigations (typed address, link or button
	// activation, back/forward/reload keys) and clears noDialogs when the
	// next document arrives. A document the page loads itself (a reload
	// loop) does not end the block.
	noDialogs atomic.Bool
	userNav   bool
	js        siteJS // J: per-site JavaScript for the session (jssite.go)
	cfg       Config
	t         Terminal
	scr       *vt.Screen
	dec       vt.Decoder
	prof      *profile.Profile

	page   *engine.Page
	loader *netload.Loader
	dl     *download.Manager

	cols, rows int

	mu    sync.Mutex
	queue []func()
	wake  chan struct{}
	input chan []byte
	inErr chan error
	quit  bool

	grid     *textgrid.Grid
	docKey   *dom.Document // identity of the grid's document (never dereferenced)
	order    []int         // element indices in visual order
	top      int           // first grid row shown
	left     int           // first grid column shown
	cur      int           // current element (-1: none)
	curNode  *dom.Node     // identity of the current element across grids
	fetching bool
	wantGrid bool
	fetchDue bool
	lastGrid time.Time
	engSeen  float64 // engine scroll offset seen at the last fetch
	sentY    float64 // scroll offset last sent to the engine
	scrollT  *time.Timer

	title, url string
	loading    bool
	loadStart  time.Time
	status     string
	statusErr  bool
	statusTill time.Time

	pageColors bool
	mode       mode
	prompt     *prompt
	edit       *fieldEdit
	area       *areaEdit
	popup      *selectPopup
	dialog     *jsDialog
	search     search
	quitAsk    bool
	setter     valueSetter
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
		inErr: make(chan error, 1), cur: -1, pageColors: cfg.PageColors}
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
func (a *app) pageRows() int { return max(1, a.rows-2) }

func (a *app) viewportPx() (w, h int) {
	return a.cols * int(textgrid.CellW), a.pageRows() * int(textgrid.CellH)
}

func (a *app) run() error {
	if err := a.scr.Enter(); err != nil {
		return err
	}
	defer a.scr.Leave()
	layout.ScrollbarSize = 0 // no gutter eating grid columns
	a.startEngine()
	defer a.closeEngine()
	go a.readInput()
	home := strings.TrimSpace(a.cfg.Home)
	if home == "" {
		home = "about:blank"
		a.setStatus("g: go to URL, /: search, q: quit, ?: help", false)
	}
	a.navigate(home)
	escT := time.NewTimer(time.Hour)
	escT.Stop()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	resized := a.t.Resized()
	for !a.quit {
		a.draw()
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
		case <-resized:
			a.resize()
		case <-a.sig:
			return nil
		case <-tick.C:
			if a.status != "" && !a.statusTill.IsZero() && time.Now().After(a.statusTill) {
				a.status = ""
			}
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
	a.page = a.newPage()
}

// newPage makes the engine page (text mode, the TUI's callbacks).
func (a *app) newPage() *engine.Page {
	w, h := a.viewportPx()
	return engine.NewPage(engine.Config{
		Width: w, Height: h, DPR: 1,
		Loader: a.loader, Profile: a.prof, Fonts: engine.TextFonts(), ScriptingEnabled: a.cfg.Scripting,
		TextMode: true, TextImages: a.cfg.Images, Downloads: a.dl, SiteJavaScript: a.js.lookup,
		OnTextFrame: func() { a.post(a.gridChanged) },
		OnTitle:     func(s string) { a.post(func() { a.title = s }) },
		OnURL:       func(s string) { a.post(func() { a.url = s }) },
		OnLoading: func(l bool) {
			a.post(func() {
				if l && !a.loading {
					a.loadStart = time.Now()
				}
				a.loading = l
			})
		},
		OnJSDialog: a.jsDialogRequest,
		OnConsole:  func(level, msg string) {},
		OnDownloadInEmptyTab: func() {
			a.post(func() { a.setStatus("download started (D: downloads)", false) })
		},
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
	a.page = a.newPage()
	a.docKey, a.grid, a.order, a.cur, a.curNode = nil, nil, nil, -1, nil
	if u == "" {
		u = "about:blank"
	}
	a.navigate(u)
	if a.cfg.Scripting {
		a.setStatus("JavaScript on", false)
	} else {
		a.setStatus("JavaScript off", false)
	}
}

func (a *app) closeEngine() {
	done := make(chan struct{})
	go func() {
		a.page.Close()
		if a.dl != nil {
			a.dl.Close()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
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
		OnStart: func(it download.Item) {
			a.post(func() { a.setStatus("downloading "+it.Name, false) })
		},
	})
	m.Subscribe(func() { a.post(a.downloadsChanged) })
	return m
}

func (a *app) downloadsChanged() {
	for _, it := range a.dl.List() {
		if it.State == download.StateComplete && !it.End.IsZero() && time.Since(it.End) < 2*time.Second {
			a.setStatus("downloaded "+it.Path, false)
		}
	}
}

// navigate loads what the user typed (URL, file or search words).
// The host lookup of ambiguous input runs off the UI goroutine.
func (a *app) navigate(s string) {
	a.userNav = true
	search, prefs := a.cfg.SearchURL, a.prof.Prefs().Get()
	p := a.page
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
	w, h := a.viewportPx()
	a.page.SendInput(platform.ResizeEvent{W: w, H: h})
	a.wantGrid = true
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
	if a.fetching || !a.wantGrid || a.fetchDue {
		return
	}
	if d := time.Since(a.lastGrid); d < gridInterval {
		a.fetchDue = true
		time.AfterFunc(gridInterval-d, func() {
			a.post(func() {
				a.fetchDue = false
				a.maybeFetch()
			})
		})
		return
	}
	a.fetching, a.wantGrid = true, false
	a.lastGrid = time.Now()
	p := a.page
	go func() {
		var res gridResult
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		ok := p.Do(ctx, func(d *engine.Doc) {
			res.g = d.TextGrid()
			res.doc = d.Document()
			_, res.scrollY = d.Scroll()
		})
		cancel()
		a.post(func() {
			a.fetching = false
			if ok && res.g != nil {
				a.setGrid(res)
			}
			a.maybeFetch()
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
	if newDoc {
		a.top = int(res.scrollY / textgrid.CellH)
		a.left = 0
		a.engSeen, a.sentY = res.scrollY, res.scrollY
		a.search.matches = nil
		a.cur, a.curNode = -1, nil
		a.touched = false
		if a.userNav {
			a.userNav = false
			a.noDialogs.Store(false)
		}
		if a.mode == modeEdit || a.mode == modeArea || a.mode == modeSelect {
			a.mode = modeNormal
		}
		if g.Focus >= 0 {
			a.setCur(g.Focus) // autofocus (search pages)
		} else {
			a.firstVisible(1)
		}
	} else {
		if res.scrollY != a.engSeen && absF(res.scrollY-a.sentY) >= textgrid.CellH {
			// the page scrolled (fragment, script): follow
			a.top = int(res.scrollY / textgrid.CellH)
			a.sentY = res.scrollY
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
					a.firstVisible(1)
				}
			}
		}
		if a.search.query != "" {
			a.search.find(g)
		}
	}
	a.clampScroll()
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
			a.post(func() { a.setStatus("cannot download this link", true) })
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
