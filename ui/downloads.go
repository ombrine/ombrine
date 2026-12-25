package ui

import (
	"errors"
	"image"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"browser/a11y"
	"browser/download"
	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/netload"
	"browser/platform"
	"browser/profile"
)

// Downloads in the chrome: the toolbar button (shown once a download
// started in this run, with the progress of the active ones as a ring),
// the downloads bubble under it (recent downloads with pause / resume /
// cancel / retry / keep / discard / open / show in folder, the automatic
// downloads permission prompts and a link to about:downloads), the
// save dialog of Prefs.AskWhereToSave (a path field with a directory
// listing: there is no native file dialog) and Ctrl+J. The manager
// (package download) is shared by the windows of a profile.
//
// Opening a file goes through the OS default handler only
// (platform/shell), never for executable types, and with a confirmation
// for other dangerous types; nothing is ever opened automatically.

const (
	dlBubbleW    = 380.0
	dlRowH       = 74.0
	dlLineH      = 16.0
	dlMaxRows    = 6
	dlAutoClose  = 6 * time.Second
	dlPromptH    = 64.0
	dlHeaderH    = 38.0
	dlFooterH    = 36.0
	saveW        = 560.0
	saveListRows = 9
	saveRowH     = 22.0
	saveMaxList  = 1000
	dlMaxPrompts = 8
)

// dlShared is the download manager of one profile and its windows.
type dlShared struct {
	m      *download.Manager
	dlStop func() // stops publishDownloads goroutine
	mu     sync.Mutex
	wins   []*Browser
}

var dlReg struct {
	mu     sync.Mutex
	byProf map[*profile.Profile]*dlShared
}

// newDownloadManager creates the manager (tests replace it).
var newDownloadManager = download.NewManager

// window returns the window that shows prompts and dialogs (the first
// open window of the profile).
func (s *dlShared) window() *Browser {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.wins) == 0 {
		return nil
	}
	return s.wins[0]
}

func (s *dlShared) each(fn func(w *Browser), user bool) {
	s.mu.Lock()
	ws := append([]*Browser(nil), s.wins...)
	s.mu.Unlock()
	for _, w := range ws {
		w := w
		if user {
			w.postUser(func() { fn(w) })
		} else {
			w.post(func() { fn(w) })
		}
	}
}

// dlPrompt asks whether a site may download files automatically
// (download.Config.AskTabPermission). decide's user=false refuses this
// request only (nothing is remembered): the window or the tab closed.
type dlPrompt struct {
	origin string
	decide func(allow, user bool)
	tab    *tab // the tab whose page asks (nil: shown whatever the tab)
}

// downloadsUI is the window's downloads state (Browser.dl).
type downloadsUI struct {
	s        *dlShared
	m        *download.Manager
	session  map[int64]bool           // downloads started in this run
	states   map[int64]download.State // last seen states of regular downloads
	lastPriv bool                     // whether items/bubble currently show the private session
	items    []download.Item
	open     bool
	auto     bool // opened by a download start: closes by itself
	opened   time.Time
	over     bool   // the pointer is over the bubble
	focus    string // keyboard-focused bubble control id ("" when unfocused)
	hover    string
	press    string
	prompts  []dlPrompt
	waiting  []dlPrompt // prompts of background tabs, shown with their tab
	confirm  int64      // "open anyway?" asked for this download
	msg      string
	unseen   bool // a download finished since the bubble was last open
	dirty    bool
	shown    image.Rectangle
	save     *saveDialog
	saveQ    []saveQueued // waiting file dialogs (filedialogs.go)
	native   bool         // a system file dialog is open (filedialogs.go)
	eatUp    bool
}

func init() {
	menuDownloads = func(b *Browser) { b.openInternal("about:downloads") }
	printSaved = func(b *Browser, t *tab, path string, size int64) {
		if t != nil && t.priv && !b.hasTab(t) {
			return // private tab closed while save was in flight: never write to regular history
		}
		if m := b.tabDownloads(t); m != nil {
			m.AddFile(path, size, "")
		}
	}
}

// initDownloads attaches the window to its profile's download manager.
func (b *Browser) initDownloads() {
	if b.prof == nil {
		return
	}
	dlReg.mu.Lock()
	defer dlReg.mu.Unlock()
	if dlReg.byProf == nil {
		dlReg.byProf = map[*profile.Profile]*dlShared{}
	}
	s := dlReg.byProf[b.prof]
	if s == nil {
		s = &dlShared{}
		prof := b.prof
		var protected []string
		if d := prof.Dir(); d != "" {
			protected = append(protected, d)
		}
		if d, err := profile.DefaultDir(); err == nil {
			protected = append(protected, d)
		}
		if d, err := profile.DefaultCacheDir(); err == nil {
			protected = append(protected, d)
		}
		s.m = newDownloadManager(download.Config{
			Loader:         b.loader,
			Dir:            func() string { return prof.Prefs().Get().DownloadDir },
			AskWhereToSave: func() bool { return prof.Prefs().Get().AskWhereToSave },
			AskSave: func(r download.SaveRequest) {
				if w := s.window(); w != nil {
					w.postUser(func() { w.queueSaveDialog(r) })
				} else {
					r.Reply("", false)
				}
			},
			AskTabPermission: s.askAutoDownload,
			// per-site answers: a container tab's own (Request.Permissions),
			// a private profile's in memory
			Permissions: prof.PermissionPrefs(),
			OneFreeDownload: func() bool {
				ps := prof.Prefs()
				if reg := regularProfileOf(prof); reg != nil {
					ps = reg.Prefs() // a private window follows the regular profile's setting
				}
				return download.OneFreeDownload(ps)
			},
			Store:         prof.DownloadHistory(),
			Private:       prof.InMemory(),
			ProtectedDirs: protected,
			OnStart: func(it download.Item) {
				s.each(func(w *Browser) { w.downloadStarted(it, w == s.window()) }, true)
			},
		})
		s.m.Subscribe(func() { s.each(func(w *Browser) { w.downloadsChanged(false) }, false) })
		s.dlStop = publishDownloads(s.m) // mobile.go: Android's shared Downloads
		dlReg.byProf[prof] = s
	}
	s.mu.Lock()
	s.wins = append(s.wins, b)
	s.mu.Unlock()
	b.dl.s, b.dl.m = s, s.m
	b.dl.session = map[int64]bool{}
}

// closeDownloads detaches the window; the last window of a profile stops
// the manager (running downloads become interrupted, resumable later).
func (b *Browser) closeDownloads() {
	s := b.dl.s
	if s == nil {
		return
	}
	for _, p := range append(b.dl.prompts, b.dl.waiting...) {
		p.decide(false, false)
	}
	b.dl.prompts, b.dl.waiting = nil, nil
	if b.dl.save != nil {
		b.dl.save.cancel()
		b.dl.save = nil
	}
	for _, q := range b.dl.saveQ {
		q.cancel()
	}
	b.dl.saveQ = nil
	dlReg.mu.Lock()
	s.mu.Lock()
	for i, w := range s.wins {
		if w == b {
			s.wins = slices.Delete(s.wins, i, i+1) // (clears the vacated slot)
			break
		}
	}
	last := len(s.wins) == 0
	s.mu.Unlock()
	if last && dlReg.byProf[b.prof] == s {
		delete(dlReg.byProf, b.prof)
	}
	dlReg.mu.Unlock()
	if last {
		if s.dlStop != nil {
			s.dlStop()
			s.dlStop = nil
		}
		s.m.Close()
	}
}

// downloadStarted shows the button (and the bubble in the main window).
func (b *Browser) downloadStarted(it download.Item, main bool) {
	if b.dl.session == nil {
		return
	}
	b.dl.session[it.ID] = true
	if b.dl.states == nil {
		b.dl.states = map[int64]download.State{}
	}
	if _, ok := b.dl.states[it.ID]; !ok {
		b.dl.states[it.ID] = it.State
	}
	if !b.curTabPrivate() {
		b.refreshDownloads()
	}
	if main && !b.curPrivate() && b.chromeShown() && b.dl.save == nil {
		b.openDownloadsBubble(true)
	}
	b.dirtyCh = true
}

// privateDownloadStarted tracks an in-window private tab download and
// shows the button/bubble while a private tab is active.
func (b *Browser) privateDownloadStarted(it download.Item) {
	if b.privTabs.dl == nil {
		return
	}
	if b.privTabs.dlSession == nil {
		b.privTabs.dlSession = map[int64]bool{}
	}
	b.privTabs.dlSession[it.ID] = true
	if b.privTabs.dlStates == nil {
		b.privTabs.dlStates = map[int64]download.State{}
	}
	if _, ok := b.privTabs.dlStates[it.ID]; !ok {
		b.privTabs.dlStates[it.ID] = it.State
	}
	if b.curTabPrivate() {
		b.refreshDownloads()
	}
	if b.curPrivate() && b.chromeShown() && b.dl.save == nil {
		b.openDownloadsBubble(true)
	}
	b.dirtyCh = true
}

// curTabPrivate reports whether the currently active tab is an in-window
// private tab (distinct from a private window).
func (b *Browser) curTabPrivate() bool {
	t := b.cur()
	return t != nil && t.priv
}

func (b *Browser) dlUnseen() bool {
	if b.curTabPrivate() {
		return b.privTabs.dlUnseen
	}
	return b.dl.unseen
}

func (b *Browser) setDLUnseen(v bool) {
	if b.curTabPrivate() {
		b.privTabs.dlUnseen = v
		return
	}
	b.dl.unseen = v
}

// activeDownloadManager returns the download manager and session ID set
// for the currently shown tab (never lazily creating the private manager).
func (b *Browser) activeDownloadManager() (*download.Manager, map[int64]bool) {
	if b.curTabPrivate() {
		return b.privTabs.dl, b.privTabs.dlSession
	}
	return b.dl.m, b.dl.session
}

// syncDownloadsSession aligns the downloads bubble, items and prompts
// with the currently active tab's session (regular vs in-window private).
func (b *Browser) syncDownloadsSession() {
	priv := b.curTabPrivate()
	if priv != b.dl.lastPriv {
		b.dl.lastPriv = priv
		b.closeDownloadsBubble()
		b.refreshDownloads()
	}
	b.syncDownloadPrompts()
}

// downloadsChanged refreshes the snapshot after a manager change for the
// regular (priv=false) or in-window private (priv=true) session.
func (b *Browser) downloadsChanged(priv bool) {
	var m *download.Manager
	var sess map[int64]bool
	var states *map[int64]download.State
	if priv {
		m, sess, states = b.privTabs.dl, b.privTabs.dlSession, &b.privTabs.dlStates
	} else {
		m, sess, states = b.dl.m, b.dl.session, &b.dl.states
	}
	if m == nil {
		return
	}
	if *states == nil {
		*states = map[int64]download.State{}
	}
	active := priv == b.curTabPrivate()
	nextStates := make(map[int64]download.State, len(*states))
	enteredWarning := false
	for _, it := range m.List() {
		if !sess[it.ID] && !it.State.Active() {
			continue
		}
		prev, ok := (*states)[it.ID]
		if ok && prev != it.State && it.State == download.StateComplete && !(b.dl.open && active) {
			if priv {
				b.privTabs.dlUnseen = true
			} else {
				b.dl.unseen = true
			}
		}
		if it.State == download.StateWarning && (!ok || prev != download.StateWarning) {
			enteredWarning = true
		}
		nextStates[it.ID] = it.State
	}
	*states = nextStates
	if !active {
		return
	}
	if enteredWarning && b.dl.open {
		// Newly rendered Keep buttons need a fresh permInputDelay even if
		// the bubble was already open while the download was in progress.
		b.dl.opened = time.Now()
	}
	b.refreshDownloads()
	b.dirtyCh = true
	b.dl.dirty = true
}

// refreshDownloads takes the snapshot of this run's downloads for the
// active tab's session (regular or in-window private).
func (b *Browser) refreshDownloads() {
	b.dl.lastPriv = b.curTabPrivate()
	m, sess := b.activeDownloadManager()
	b.dl.items = b.dl.items[:0]
	if m == nil {
		return
	}
	all := m.List()
	for _, it := range all {
		if sess[it.ID] || it.State.Active() {
			b.dl.items = append(b.dl.items, it)
		}
	}
}

func (b *Browser) downloadsButtonShown() bool {
	return b.downloadsButtonWanted() && !b.downloadsButtonRect().Empty() // toolbar_layout.go: hidden or collapsed
}

// downloadsButtonWanted reports whether there is something for the button
// to show.
func (b *Browser) downloadsButtonWanted() bool { return len(b.dl.items) > 0 || len(b.dl.prompts) > 0 }

// downloadsButtonW is the toolbar width the button takes (addressRect).
func (b *Browser) downloadsButtonW() float64 {
	if b.downloadsButtonShown() {
		return btnW + 2
	}
	return 0
}

func (b *Browser) downloadsButtonRect() geom.Rect { return b.toolbarItemRect(tbDownloads) } // toolbar_layout.go

// downloadsAX is the accessibility node of the toolbar button (a11y.go):
// in the Tab order (focus.go toolbarItems), Enter or Space opens the
// bubble.
func (b *Browser) downloadsAX(btn func(id a11y.NodeID, item, name string, enabled bool, r geom.Rect) a11y.Node) a11y.Node {
	name := i18n.T("downloads.ax_name", "Downloads")
	if frac, active := b.downloadsProgress(); active && frac >= 0 {
		name = i18n.T("downloads.ax_percent", "Downloads: {pct} complete", "pct", i18n.Percent(int(frac*100+0.5)))
	} else if active {
		name = i18n.T("downloads.ax_active", "Downloads: in progress")
	}
	n := btn(axDownloads, "downloads", name, true, b.downloadsButtonRect())
	n.KeyShortcuts = accelLabel(false, "J")
	n.HasPopup = "dialog"
	n.States |= a11y.StateHasPopup
	if b.dl.open {
		n.States |= a11y.StateExpanded
	} else {
		n.States |= a11y.StateCollapsed
	}
	return n
}

// downloadsProgress is the overall progress of the active downloads
// (-1: none active, or sizes unknown).
func (b *Browser) downloadsProgress() (frac float64, active bool) {
	var got, total int64
	known := true
	for _, it := range b.dl.items {
		if it.State == download.StateInProgress || it.State == download.StatePaused {
			active = true
			if it.Total > 0 {
				got += it.Received
				total += it.Total
			} else {
				known = false
			}
		}
	}
	if !active || !known || total <= 0 {
		return -1, active
	}
	return float64(got) / float64(total), true
}

// paintDownloadsButton draws the toolbar button (paintChrome).
func (b *Browser) paintDownloadsButton(p *painter) {
	if !b.downloadsButtonShown() {
		return
	}
	r := b.downloadsButtonRect()
	if b.hoverBtn == "downloads" || b.dl.open {
		p.round(r.Inset(1, 1, 1, 1), 15, colHover)
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	frac, active := b.downloadsProgress()
	col := colIcon
	if active {
		col = colFocus
	}
	needs := b.downloadsNeedDecision()
	if needs {
		col = colWarn
	}
	// arrow into a tray
	p.line(cx, cy-6, cx, cy+3, 1.8, col)
	p.line(cx-4, cy-1, cx, cy+3, 1.8, col)
	p.line(cx+4, cy-1, cx, cy+3, 1.8, col)
	p.line(cx-6, cy+7, cx+6, cy+7, 1.8, col)
	if active {
		var ring gfx.Path
		ring.Arc(cx, cy, 12, 0, 2*math.Pi, false)
		p.c.Stroke(&ring, gfx.StrokeStyle{Width: 2}, withAlpha(colFocus, 50))
		var arc gfx.Path
		if frac < 0 {
			a := math.Mod(float64(time.Now().UnixMilli())/1000*2*math.Pi, 2*math.Pi)
			arc.Arc(cx, cy, 12, a, a+math.Pi/2, false)
		} else {
			arc.Arc(cx, cy, 12, -math.Pi/2, -math.Pi/2+2*math.Pi*math.Max(0.02, frac), false)
		}
		p.c.Stroke(&arc, gfx.StrokeStyle{Width: 2, Cap: gfx.RoundCap}, colProgress)
	}
	if needs {
		// warning badge: a decision is pending (Keep/Discard, permission)
		bx, by := r.Max.X-8, r.Min.Y+8
		var dot gfx.Path
		dot.Arc(bx, by, 5.5, 0, 2*math.Pi, false)
		p.c.Fill(&dot, gfx.NonZero, colWarn)
		p.line(bx, by-3, bx, by+0.5, 1.6, colOnBadge)
		p.line(bx, by+2.2, bx, by+2.8, 1.6, colOnBadge)
	} else if !active && b.dlUnseen() {
		var dot gfx.Path
		dot.Arc(r.Max.X-7, r.Min.Y+7, 3.5, 0, 2*math.Pi, false)
		p.c.Fill(&dot, gfx.NonZero, colFocus)
	}
}

// downloadsNeedDecision reports whether a download waits for Keep or
// Discard, or a site waits for the multiple-downloads permission: the
// automatic bubble then stays open and the button shows a warning badge.
func (b *Browser) downloadsNeedDecision() bool {
	if len(b.dl.prompts) > 0 {
		return true
	}
	for _, it := range b.dl.items {
		if it.NeedsDecision() {
			return true
		}
	}
	return false
}

// downloadsTick animates the button and closes the automatic bubble
// (UI ticker).
func (b *Browser) downloadsTick() {
	if _, active := b.downloadsProgress(); active {
		b.dirtyCh = true
	}
	b.syncDownloadPrompts()
	if b.dl.open && b.dl.auto && !b.dl.over && time.Since(b.dl.opened) > dlAutoClose && !b.downloadsNeedDecision() {
		b.closeDownloadsBubble()
	}
}

func (b *Browser) openDownloadsBubble(auto bool) {
	if b.popupOpen() {
		b.closePopup()
	}
	if b.addrFocus && !auto {
		b.blurAddress()
	}
	if m, _ := b.activeDownloadManager(); m != nil {
		go m.Refresh()
	}
	b.refreshDownloads()
	b.dl.open, b.dl.auto, b.dl.opened = true, auto, time.Now()
	b.dl.confirm, b.dl.msg, b.dl.focus = 0, "", ""
	if !auto {
		b.setDLUnseen(false)
		b.acc.kfocus = ""
		b.dlFocusFirst()
	}
	b.dl.dirty, b.dirtyCh = true, true
}

func (b *Browser) closeDownloadsBubble() {
	if !b.dl.open {
		return
	}
	b.dl.open, b.dl.over, b.dl.hover, b.dl.press, b.dl.focus = false, false, "", "", ""
	b.dl.confirm = 0
	b.dirtyCh, b.dirtyPg = true, true
}

// dlFocusHits returns the keyboard-focusable controls of the downloads
// bubble in Tab order (safe default Block before Allow on prompts).
func dlFocusHits(l dlLayout) []string {
	var out []string
	// pacts stores [allow, block] per prompt; present Block before Allow.
	for i := 0; i+1 < len(l.pacts); i += 2 {
		out = append(out, l.pacts[i+1].id, l.pacts[i].id)
	}
	for _, r := range l.rows {
		for _, h := range r.acts {
			if h.r == r.nameHit {
				continue
			}
			out = append(out, h.id)
		}
	}
	return append(out, "all", "close")
}

// dlFocusFirst moves keyboard focus to the first control of the downloads
// bubble.
func (b *Browser) dlFocusFirst() {
	if !b.dl.open {
		return
	}
	b.dl.auto = false
	hits := dlFocusHits(b.dlLayout(b.painter(nil)))
	if len(hits) > 0 {
		b.dl.focus = hits[0]
	} else {
		b.dl.focus = ""
	}
	b.dl.dirty, b.dirtyCh = true, true
}

func (b *Browser) toggleDownloadsBubble() {
	if b.dl.open && !b.dl.auto {
		b.closeDownloadsBubble()
		return
	}
	b.openDownloadsBubble(false)
}

// askAutoDownload routes a page's automatic-download prompt to the
// window holding its tab (download.Config.AskTabPermission): each window
// looks for the page among its tabs; a page in no tab is refused.
func (s *dlShared) askAutoDownload(page any, origin string, decide func(allow, user bool)) {
	s.mu.Lock()
	ws := append([]*Browser(nil), s.wins...)
	s.mu.Unlock()
	p, _ := page.(*engine.Page)
	if p == nil || len(ws) == 0 {
		decide(false, false)
		return
	}
	var mu sync.Mutex
	left, claimed := len(ws), false
	for _, w := range ws {
		w.postUser(func() {
			t := w.tabOfPage(p)
			mu.Lock()
			left--
			mine := t != nil && !claimed
			claimed = claimed || mine
			none := left == 0 && !claimed
			mu.Unlock()
			switch {
			case mine:
				w.addTabDownloadPrompt(t, origin, decide)
			case none:
				decide(false, false)
			}
		})
	}
}

// tabOfPage returns the tab showing page, nil if none.
func (b *Browser) tabOfPage(p *engine.Page) *tab {
	for _, t := range b.tabs {
		if t.page == p {
			return t
		}
	}
	return nil
}

// addDownloadPrompt asks whether origin may download files automatically,
// whatever tab is shown.
func (b *Browser) addDownloadPrompt(origin string, reply func(bool)) {
	b.addTabDownloadPrompt(nil, origin, func(allow, user bool) { reply(allow) })
}

// addTabDownloadPrompt asks for t's page: the prompt shows while t is the
// shown tab (a background tab's request waits, as other permission
// prompts do).
func (b *Browser) addTabDownloadPrompt(t *tab, origin string, decide func(allow, user bool)) {
	if len(b.dl.prompts)+len(b.dl.waiting) >= dlMaxPrompts {
		decide(false, false)
		return
	}
	pr := dlPrompt{origin: origin, decide: decide, tab: t}
	if t != nil && t != b.cur() {
		b.dl.waiting = append(b.dl.waiting, pr)
		return
	}
	b.dl.prompts = append(b.dl.prompts, pr)
	if b.fullscreen {
		b.escapeFullscreen()
	}
	b.openDownloadsBubble(false)
}

// dlTabNavigated dismisses automatic-download prompts belonging to t when
// t navigates to a different origin.
func (b *Browser) dlTabNavigated(t *tab, newURL string) {
	if len(b.dl.prompts) == 0 && len(b.dl.waiting) == 0 {
		return
	}
	newOrigin := urlOriginKey(newURL)
	filter := func(in []dlPrompt) ([]dlPrompt, bool) {
		var out []dlPrompt
		changed := false
		for _, pr := range in {
			prOrigin := urlOriginKey(pr.origin)
			if pr.tab == t && (prOrigin == "" || newOrigin == "" || prOrigin != newOrigin) {
				pr.decide(false, false)
				changed = true
				continue
			}
			out = append(out, pr)
		}
		return out, changed
	}
	var c1, c2 bool
	b.dl.prompts, c1 = filter(b.dl.prompts)
	b.dl.waiting, c2 = filter(b.dl.waiting)
	if c1 || c2 {
		if len(b.dl.prompts) == 0 && len(b.dl.items) == 0 {
			b.closeDownloadsBubble()
		}
		b.dl.dirty, b.dirtyCh = true, true
	}
}

func urlOriginKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return ""
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host
}

// syncDownloadPrompts shows the prompts of the shown tab and puts those
// of other tabs back to waiting (UI ticker).
func (b *Browser) syncDownloadPrompts() {
	if len(b.dl.prompts) == 0 && len(b.dl.waiting) == 0 {
		return
	}
	cur := b.cur()
	var shown, waiting []dlPrompt
	in, out := false, false
	for _, pr := range b.dl.prompts {
		if pr.tab != nil && pr.tab != cur {
			waiting, out = append(waiting, pr), true
		} else {
			shown = append(shown, pr)
		}
	}
	for _, pr := range b.dl.waiting {
		if pr.tab == cur {
			shown, in = append(shown, pr), true
		} else {
			waiting = append(waiting, pr)
		}
	}
	if !in && !out {
		return
	}
	b.dl.prompts, b.dl.waiting = shown, waiting
	switch {
	case in:
		b.openDownloadsBubble(false)
	case len(shown) == 0 && len(b.dl.items) == 0:
		b.closeDownloadsBubble()
	}
	b.dl.dirty, b.dirtyCh = true, true
}

// ---------------------------------------------------------------------------
// Bubble layout

type dlHit struct {
	r  geom.Rect
	id string
}

type dlRowLayout struct {
	it      download.Item
	box     geom.Rect
	warn    []string
	acts    []dlHit
	nameHit geom.Rect
}

type dlLayout struct {
	box     geom.Rect
	prompts []geom.Rect
	pacts   []dlHit
	rows    []dlRowLayout
	all     geom.Rect
	hits    []dlHit
}

// dlActLabel is the label of a download action (dlActions); resume:
// "retry" of a failed download that can resume.
func dlActLabel(act string, resume bool) string {
	switch act {
	case "pause":
		return i18n.T("downloads.pause", "Pause")
	case "resume":
		return i18n.T("downloads.resume", "Resume")
	case "cancel", "openno":
		return i18n.T("common.cancel", "Cancel")
	case "keep":
		return i18n.T("downloads.keep", "Keep")
	case "discard":
		return i18n.T("downloads.discard", "Discard")
	case "open":
		return i18n.T("common.open", "Open")
	case "show":
		return i18n.T("downloads.show_in_folder", "Show in folder")
	case "retry":
		if resume {
			return i18n.T("downloads.resume", "Resume")
		}
		return i18n.T("downloads.retry", "Retry")
	case "openyes":
		return i18n.T("downloads.open_anyway", "Open anyway")
	}
	return ""
}

// dlActions are the actions offered for a download.
func dlActions(it download.Item) [][2]string {
	var a [][2]string
	act := func(id string, resume bool) [2]string { return [2]string{id, dlActLabel(id, resume)} }
	switch it.State {
	case download.StateInProgress:
		if it.Warning != download.WarnNone && !it.Kept {
			return [][2]string{act("keep", false), act("discard", false)}
		}
		if it.CanPause {
			a = append(a, act("pause", false))
		}
		a = append(a, act("cancel", false))
	case download.StatePaused:
		a = append(a, act("resume", false), act("cancel", false))
	case download.StateWarning:
		a = append(a, act("keep", false), act("discard", false))
	case download.StateComplete:
		if !it.Missing {
			if !it.Executable {
				a = append(a, act("open", false))
			}
			if !platform.HasSharedDownloads() { // Android: the browser's copy is private to the app
				a = append(a, act("show", false))
			}
		}
	case download.StateFailed:
		if it.CanResume {
			a = append(a, act("retry", true))
		} else if it.CanRetry {
			a = append(a, act("retry", false))
		}
	case download.StateCancelled:
		if it.CanRetry {
			a = append(a, act("retry", false))
		}
	}
	return a
}

func (b *Browser) dlLayout(p *painter) dlLayout {
	var l dlLayout
	w := math.Min(dlBubbleW, b.uiW()-16)
	br := b.downloadsButtonRect()
	x0 := math.Max(8, math.Min(br.Max.X-w, b.uiW()-8-w))
	y0 := float64(b.ch)/b.scale + 4
	if !b.downloadsButtonShown() {
		x0 = b.uiW() - 8 - w
	}
	y := y0 + dlHeaderH
	inner := w - 32
	for i := range b.dl.prompts {
		r := geom.RectXYWH(x0, y, w, dlPromptH)
		l.prompts = append(l.prompts, r)
		bw := 70.0
		allow := geom.RectXYWH(r.Max.X-16-bw, r.Min.Y+30, bw, 26)
		block := geom.RectXYWH(allow.Min.X-8-bw, r.Min.Y+30, bw, 26)
		l.pacts = append(l.pacts, dlHit{allow, "prompt:" + itoaUI(i) + ":allow"}, dlHit{block, "prompt:" + itoaUI(i) + ":block"})
		y += dlPromptH
	}
	n := 0
	for _, it := range b.dl.items {
		if n >= dlMaxRows {
			break
		}
		n++
		rl := dlRowLayout{it: it}
		h := dlRowH
		if wt := engine.DownloadWarning(it); wt != "" && (it.State == download.StateWarning || it.State == download.StateInProgress) {
			rl.warn = wrapDialogText(p, wt, inner-40)
			if len(rl.warn) > 3 {
				rl.warn = rl.warn[:3]
			}
			h += float64(len(rl.warn)) * dlLineH
		}
		if b.dl.confirm == it.ID {
			h += 30
		}
		rl.box = geom.RectXYWH(x0, y, w, h)
		tx := x0 + 16 + 40
		rl.nameHit = geom.RectXYWH(tx, y+8, w-16-40-16, 18)
		// actions along the bottom of the row
		ax := tx
		ay := y + h - 22
		acts := dlActions(it)
		if b.dl.confirm == it.ID {
			acts = [][2]string{{"openyes", dlActLabel("openyes", false)}, {"openno", dlActLabel("openno", false)}}
		}
		for _, a := range acts {
			aw := p.measure(a[1]) + 12
			r := geom.RectXYWH(ax-6, ay-2, aw, 20)
			rl.acts = append(rl.acts, dlHit{r, "dl:" + itoaUI(int(it.ID)) + ":" + a[0]})
			ax += aw + 6
		}
		if it.State == download.StateComplete && !it.Missing && !it.Executable {
			rl.acts = append(rl.acts, dlHit{rl.nameHit, "dl:" + itoaUI(int(it.ID)) + ":open"})
		}
		l.rows = append(l.rows, rl)
		y += h
	}
	if n == 0 && len(b.dl.prompts) == 0 {
		y += 40 // "No recent downloads"
	}
	l.all = geom.RectXYWH(x0, y, w, dlFooterH)
	y += dlFooterH
	l.box = geom.Rect{Min: geom.Pt(x0, y0), Max: geom.Pt(x0+w, y)}
	for _, r := range l.rows {
		l.hits = append(l.hits, r.acts...)
	}
	l.hits = append(l.hits, l.pacts...)
	l.hits = append(l.hits, dlHit{geom.RectXYWH(x0+16, l.all.Min.Y+8, p.measure(i18n.T("downloads.show_all", "Show all downloads"))+8, 20), "all"})
	l.hits = append(l.hits, dlHit{geom.RectXYWH(l.box.Max.X-34, y0+8, 24, 24), "close"})
	return l
}

func itoaUI(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var buf [20]byte
	n := len(buf)
	for i > 0 {
		n--
		buf[n] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		n--
		buf[n] = '-'
	}
	return string(buf[n:])
}

// paintDownloads draws the bubble or the save dialog over the page
// (render) and returns the window area it changed.
func (b *Browser) paintDownloads(dirty image.Rectangle) image.Rectangle {
	if b.dl.save != nil {
		if !b.dl.dirty && dirty.Empty() {
			return image.Rectangle{}
		}
		b.dl.dirty = false
		b.paintPage()
		// Save as PDF: the print preview stays under the dialog
		b.paintPrint(image.Rect(0, b.ch, b.w, b.h))
		b.paintSaveDialog()
		return image.Rect(0, b.ch, b.w, b.h)
	}
	if !b.dl.open {
		if !b.dl.shown.Empty() {
			r := b.dl.shown
			b.dl.shown = image.Rectangle{}
			b.paintPage()
			return r.Union(image.Rect(0, b.ch, b.w, b.h))
		}
		return image.Rectangle{}
	}
	if !b.chromeShown() || b.popupOpen() {
		// a menu opened over it (or the chrome is hidden): it closes
		b.closeDownloadsBubble()
		b.dl.shown = image.Rectangle{}
		return image.Rectangle{}
	}
	p := b.painter(b.buf)
	l := b.dlLayout(p)
	r := l.box
	dev := image.Rect(int(math.Floor((r.Min.X-6)*b.scale)), int(math.Floor((r.Min.Y-6)*b.scale)),
		int(math.Ceil((r.Max.X+6)*b.scale)), int(math.Ceil((r.Max.Y+8)*b.scale))).Intersect(image.Rect(0, 0, b.w, b.h))
	if !b.dl.dirty && !dirty.Overlaps(dev) {
		return image.Rectangle{}
	}
	under := dev.Union(b.dl.shown)
	b.dl.dirty = false
	b.dl.shown = dev
	drawn := under
	if pg := under.Intersect(image.Rect(0, b.ch, b.w, b.h)); !pg.Empty() {
		drawn = drawn.Union(b.paintPageRect(pg.Sub(b.pageOrigin()))) // vtabs.go
	}
	if under.Min.Y < b.ch+int(3*b.scale)+1 && b.chromeShown() {
		b.paintChrome() // the shadow reaches the toolbar's edge
		drawn = drawn.Union(image.Rect(0, 0, b.w, b.ch+int(3*b.scale)+1))
	}
	for i := 1.0; i <= 4; i++ {
		p.round(r.Inset(-i, -i+1.5, -i, -i-1.5), popRadius+i, colShadow)
	}
	p.round(r, popRadius, colPopup)
	p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), popRadius, 1, colPopupLine)
	x0 := r.Min.X + 16
	inner := r.W() - 32
	p.text(i18n.T("downloads.recent", "Recent downloads"), x0, p.baseline(r.Min.Y+4, dlHeaderH-8), inner-40, colText)
	// close button
	cr := geom.RectXYWH(r.Max.X-34, r.Min.Y+8, 24, 24)
	if b.dl.hover == "close" {
		p.round(cr, 12, colHover)
	}
	if b.dl.focus == "close" {
		p.strokeRound(cr.Inset(-1, -1, -1, -1), 13, 2, colFocus)
	}
	p.cross(cr.Min.X+12, cr.Min.Y+12, 4, 1.4, colTextDim)
	if b.dl.msg != "" {
		p.text(b.dl.msg, x0, p.baseline(r.Min.Y+dlHeaderH-14, 14), inner, colWarn)
	}
	link := func(h dlHit, label string, col gfx.Paint) {
		if b.dl.hover == h.id {
			p.round(h.r, 4, colHover)
		}
		if b.dl.focus == h.id {
			p.strokeRound(h.r.Inset(-1.5, -1.5, -1.5, -1.5), 5, 2, colFocus)
		}
		p.text(label, h.r.Min.X+6, p.baseline(h.r.Min.Y, h.r.H()), 0, col)
	}
	button := func(h dlHit, label string, primary bool) {
		bg, fg := colField, colFocus
		if primary {
			bg, fg = colFocus, colField
		}
		p.round(h.r, 4, bg)
		if !primary {
			p.strokeRound(h.r.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		if b.dl.hover == h.id {
			p.round(h.r, 4, colHover)
		}
		if b.dl.focus == h.id {
			paintOuterFocusRing(p, h.r)
		}
		lw := p.measure(label)
		p.text(label, h.r.Min.X+(h.r.W()-lw)/2, p.baseline(h.r.Min.Y, h.r.H()), h.r.W(), fg)
	}
	for i, pr := range b.dl.prompts {
		box := l.prompts[i]
		p.rect(geom.RectXYWH(box.Min.X, box.Min.Y, box.W(), 1), colPopupLine)
		who := noticeHost(pr.origin)
		msg := i18n.T("downloads.auto_page", "This page wants to download files automatically")
		if who != "" {
			suffix := i18n.T("downloads.auto_site", "{site} wants to download files automatically", "site", "")
			avail := inner - p.measure(suffix)
			if avail < 60 {
				avail = 60
			}
			who = elideHostLeft(p, who, avail)
			msg = i18n.T("downloads.auto_site", "{site} wants to download files automatically", "site", who)
		}
		p.text(msg, x0, p.baseline(box.Min.Y+6, 20), inner, colText)
		button(l.pacts[2*i], i18n.T("common.allow", "Allow"), true)
		button(l.pacts[2*i+1], i18n.T("common.block", "Block"), false)
	}
	for _, rl := range l.rows {
		it := rl.it
		box := rl.box
		p.rect(geom.RectXYWH(box.Min.X, box.Min.Y, box.W(), 1), colPopupLine)
		// file icon with the extension
		ic := geom.RectXYWH(x0, box.Min.Y+10, 30, 38)
		p.round(ic, 3, colSurface)
		p.strokeRound(ic.Inset(0.5, 0.5, 0.5, 0.5), 3, 1, colBorder)
		ext := strings.ToUpper(strings.TrimPrefix(filepath.Ext(it.Name), "."))
		if ext == "" || len(ext) > 4 {
			ext = ""
		}
		if ext != "" {
			old := p.size
			p.size = 9
			ew := p.measure(ext)
			p.text(ext, ic.Min.X+(ic.W()-ew)/2, ic.Min.Y+ic.H()-8, ic.W()-2, colTextDim)
			p.size = old
		}
		name := it.Name
		if name == "" {
			name = it.URL
		}
		nameCol := colText
		off := it.State == download.StateCancelled || it.State == download.StateFailed || it.Missing
		if off {
			nameCol = colTextDim
		}
		p.text(name, rl.nameHit.Min.X, p.baseline(rl.nameHit.Min.Y, rl.nameHit.H()), rl.nameHit.W(), nameCol)
		if off {
			nw := math.Min(p.measure(name), rl.nameHit.W())
			p.rect(geom.RectXYWH(rl.nameHit.Min.X, rl.nameHit.Min.Y+rl.nameHit.H()/2, nw, 1), colTextDim)
		}
		status := engine.DownloadStatus(it)
		stCol := colTextDim
		if it.State == download.StateFailed {
			stCol = colWarn
		}
		sy := rl.nameHit.Max.Y
		p.text(status, rl.nameHit.Min.X, p.baseline(sy, dlLineH), rl.nameHit.W(), stCol)
		sy += dlLineH
		if (it.State == download.StateInProgress || it.State == download.StatePaused) && it.Waiting == "" && it.Warning == download.WarnNone {
			bar := geom.RectXYWH(rl.nameHit.Min.X, sy+1, rl.nameHit.W(), 3)
			p.round(bar, 1.5, colTrack)
			if it.Total > 0 {
				f := math.Min(1, float64(it.Received)/float64(it.Total))
				p.round(geom.RectXYWH(bar.Min.X, bar.Min.Y, bar.W()*f, 3), 1.5, colProgress)
			}
		}
		for _, wl := range rl.warn {
			p.text(wl, rl.nameHit.Min.X, p.baseline(sy, dlLineH), rl.nameHit.W(), colWarn)
			sy += dlLineH
		}
		if b.dl.confirm == it.ID {
			p.text(i18n.T("downloads.harmful", "This type of file can harm your computer."), rl.nameHit.Min.X, p.baseline(box.Max.Y-52, dlLineH), rl.nameHit.W(), colWarn)
		}
		for _, h := range rl.acts {
			if h.r == rl.nameHit {
				continue
			}
			parts := strings.SplitN(h.id, ":", 3)
			label := dlActLabel(parts[2], it.CanResume && it.State == download.StateFailed)
			col := gfx.Paint(colFocus)
			if parts[2] == "discard" || parts[2] == "cancel" && it.Warning != download.WarnNone {
				col = colWarn
			}
			link(h, label, col)
		}
	}
	if len(l.rows) == 0 && len(b.dl.prompts) == 0 {
		p.text(i18n.T("downloads.none", "No recent downloads"), x0, p.baseline(r.Min.Y+dlHeaderH, 40), inner, colTextDim)
	}
	p.rect(geom.RectXYWH(r.Min.X, l.all.Min.Y, r.W(), 1), colPopupLine)
	for _, h := range l.hits {
		if h.id == "all" {
			link(h, i18n.T("downloads.show_all", "Show all downloads"), colFocus)
		}
	}
	return drawn
}

// ---------------------------------------------------------------------------
// Bubble input

// downloadsMouse handles the pointer while the bubble or the save dialog
// is open; true if consumed.
func (b *Browser) downloadsMouse(e platform.MouseEvent) bool {
	if b.dl.save != nil {
		b.saveDialogMouse(e)
		return true
	}
	if b.dl.eatUp && !b.dl.open {
		if e.Kind == platform.MouseUp {
			b.dl.eatUp = false
			b.pressBtn = ""
			return true
		}
		if e.Kind == platform.MouseDown {
			b.dl.eatUp = false
		}
		return false
	}
	if !b.dl.open {
		return false
	}
	pt := geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)
	l := b.dlLayout(b.painter(nil))
	inside := l.box.Contains(pt)
	if inside != b.dl.over {
		b.dl.over = inside
		if inside {
			b.dl.auto = false // the user looks at it: no automatic close
		}
	}
	hit := ""
	if inside {
		for _, h := range l.hits {
			if h.r.Contains(pt) {
				hit = h.id
			}
		}
	}
	if hit != b.dl.hover {
		b.dl.hover = hit
		b.dl.dirty = true
	}
	switch e.Kind {
	case platform.MouseDown:
		if b.dl.focus != "" {
			b.dl.focus = ""
			b.dl.dirty = true
		}
		if !inside {
			if b.downloadsButtonShown() && b.downloadsButtonRect().Contains(pt) {
				b.closeDownloadsBubble() // the button toggles
				b.dl.eatUp = true
				return true
			}
			if b.dl.auto {
				b.closeDownloadsBubble()
				return false // an automatic bubble does not take the click
			}
			b.closeDownloadsBubble()
			b.dl.eatUp = true
			return true
		}
		if b.dlActionEarly(hit) {
			b.dl.press = ""
			return inside
		}
		b.dl.press = hit
	case platform.MouseUp:
		pressed := b.dl.press
		b.dl.press = ""
		if inside && pressed != "" && pressed == hit && e.Button == platform.ButtonLeft {
			if !b.dlActionEarly(hit) {
				b.downloadsAction(hit)
			}
		}
	case platform.MouseLeave:
		b.dl.over = false
		return false
	}
	return inside
}

// dlActionEarly reports whether hit is a security-sensitive download
// confirmation (Allow auto-downloads, Keep dangerous file, Open) arriving
// before permInputDelay has elapsed since the bubble opened.
func (b *Browser) dlActionEarly(hit string) bool {
	if b.dl.opened.IsZero() || time.Since(b.dl.opened) >= permInputDelay {
		return false
	}
	if strings.HasPrefix(hit, "prompt:") && strings.HasSuffix(hit, ":allow") {
		return true
	}
	if strings.HasPrefix(hit, "dl:") && (strings.HasSuffix(hit, ":keep") || strings.HasSuffix(hit, ":open")) {
		return true
	}
	return false
}

// downloadsAction runs a bubble action.
func (b *Browser) downloadsAction(hit string) {
	if b.dlActionEarly(hit) {
		return
	}
	m, _ := b.activeDownloadManager()
	b.dl.dirty, b.dirtyCh = true, true
	switch {
	case hit == "close":
		b.closeDownloadsBubble()
		return
	case hit == "all":
		b.closeDownloadsBubble()
		b.openInternal("about:downloads")
		return
	case strings.HasPrefix(hit, "prompt:"):
		parts := strings.Split(hit, ":")
		i := atoiUI(parts[1])
		if i < 0 || i >= len(b.dl.prompts) {
			return
		}
		pr := b.dl.prompts[i]
		b.dl.prompts = append(b.dl.prompts[:i], b.dl.prompts[i+1:]...)
		pr.decide(parts[2] == "allow", true)
		if len(b.dl.prompts) == 0 && len(b.dl.items) == 0 {
			b.closeDownloadsBubble()
		}
		return
	}
	parts := strings.SplitN(hit, ":", 3)
	if len(parts) != 3 || parts[0] != "dl" || m == nil {
		return
	}
	id := int64(atoiUI(parts[1]))
	var err error
	switch parts[2] {
	case "pause":
		err = m.Pause(id)
	case "resume":
		err = m.Resume(id)
	case "retry":
		err = m.Retry(id)
	case "cancel":
		err = m.Cancel(id)
	case "keep":
		err = m.Keep(id)
	case "discard":
		err = m.Discard(id)
	case "show":
		b.showInFolder(m, id)
	case "open":
		it, ok := m.Get(id)
		if !ok {
			return
		}
		if download.DangerOf(it.Name) != download.DangerNone {
			b.dl.confirm = id // "Open anyway?"
			return
		}
		b.downloadShell(func() error { return m.Open(id, false) })
	case "openyes":
		b.dl.confirm = 0
		b.downloadShell(func() error { return m.Open(id, true) })
	case "openno":
		b.dl.confirm = 0
	}
	if err != nil && !errors.Is(err, download.ErrBusy) {
		b.dl.msg = shortDownloadErr(err)
	}
	b.refreshDownloads()
}

// downloadShell runs an OS file-manager call off the UI goroutine.
func (b *Browser) downloadShell(fn func() error) {
	b.dl.msg = ""
	go func() {
		if err := fn(); err != nil {
			b.postUser(func() {
				b.dl.msg = shortDownloadErr(err)
				b.dl.dirty = true
			})
		}
	}()
}

// showInFolder reveals download id in the OS file manager. When none
// can be reached (no FileManager1 service, no desktop portal) the folder's
// file: listing opens in a new tab and a notice says why, rather than a
// silent console warning.
func (b *Browser) showInFolder(m *download.Manager, id int64) {
	b.dl.msg = ""
	priv := m != nil && m == b.privTabs.dl
	go func() {
		err := m.ShowInFolder(id)
		if err == nil {
			return
		}
		it, ok := m.Get(id)
		b.postUser(func() {
			if !ok || it.Path == "" || errors.Is(err, download.ErrMissing) || errors.Is(err, download.ErrBusy) {
				b.dl.msg = shortDownloadErr(err)
				b.dl.dirty = true
				return
			}
			dir := filepath.Dir(it.Path)
			b.closeDownloadsBubble() // it would cover the notice
			var t *tab
			if priv {
				b.withPrivateTab(func() { t = b.newTab("") })
			} else {
				t = b.newTab("")
			}
			if t != nil {
				u := netload.FilePathToURL(dir)
				b.addrFocus = false
				b.setAddrOptimistic(t, u)
				b.userAction(t).Navigate(u)
			}
			b.showToast(i18n.T("downloads.no_file_manager", "No file manager could be opened, so the folder is shown in a new tab."))
		})
	}()
}

func shortDownloadErr(err error) string {
	s := strings.TrimPrefix(err.Error(), "download: ")
	s = strings.TrimPrefix(s, "shell: ")
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	if s != "" {
		s = strings.ToUpper(s[:1]) + s[1:]
	}
	return s
}

func atoiUI(s string) int {
	n := 0
	if len(s) == 0 || len(s) > 18 {
		return -1
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return -1
		}
		n = n*10 + int(s[i]-'0')
	}
	return n
}

// downloadsKey handles keys while the bubble or the save dialog is open.
func (b *Browser) downloadsKey(e platform.KeyEvent) bool {
	if b.dl.save != nil {
		if accelMods(e.Mods) && strings.ToLower(e.Key) == "q" {
			return false // quitting still works (the request is refused at exit)
		}
		if e.Down {
			b.saveDialogKey(e)
		}
		return true
	}
	if !b.dl.open {
		return false
	}
	if b.dl.focus != "" {
		if e.Key == "F6" && !e.Mods.Alt() && !e.Mods.Meta() || accelMods(e.Mods) {
			return false // F6 pane cycle and browser shortcuts still work
		}
		if !e.Down {
			return true
		}
		b.dl.auto = false
		hits := dlFocusHits(b.dlLayout(b.painter(nil)))
		switch {
		case e.Key == "Escape":
			b.closeDownloadsBubble()
		case e.Key == "Tab", e.Key == "ArrowDown", e.Key == "ArrowUp":
			if len(hits) > 0 {
				i := indexOf(hits, b.dl.focus)
				d := 1
				if e.Key == "ArrowUp" || e.Key == "Tab" && e.Mods.Shift() {
					d = -1
				}
				b.dl.focus = hits[(i+d+len(hits))%len(hits)]
				b.dl.dirty = true
			}
		case !e.Repeat && (e.Key == "Enter" || e.Key == " " || e.Code == "Space"):
			b.downloadsAction(b.dl.focus)
			if b.dl.open {
				next := dlFocusHits(b.dlLayout(b.painter(nil)))
				valid := false
				for _, h := range next {
					if h == b.dl.focus {
						valid = true
						break
					}
				}
				if !valid {
					b.dlFocusFirst()
				}
			}
		}
		return true
	}
	if e.Down && e.Key == "Escape" {
		b.closeDownloadsBubble()
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// Save dialog (Prefs.AskWhereToSave)

type saveEntry struct {
	name string
	dir  bool
}

type saveDialog struct {
	req    download.SaveRequest
	field  []rune
	caret  int
	anchor int // other end of the field's selection (== caret: none)
	// kf is the control with the keyboard: "" the path field, "list",
	// "fmt" (the format chips), "cancel", "save" (Tab cycles them).
	kf       string
	listSel  int     // the listing row the keyboard is on
	fieldTX  float64 // x of the field's text as painted (click to caret)
	listDir  string
	entries  []saveEntry
	more     bool // the listing was cut at saveMaxList
	scroll   int
	err      string
	replace  string // path confirmed for replacement on the next Save
	hover    string
	press    string
	lastPick string
	pickedAt time.Time
	shown    time.Time
	page     *pageSaveChoice // "Save page as": the format row (savepage.go)
	open     *openMode       // an open-file dialog (filedialogs.go)
}

func (d *saveDialog) early() bool {
	return d != nil && d.open != nil && !d.shown.IsZero() && time.Since(d.shown) < permInputDelay
}

// queueSaveDialog asks where to save a file: the system's save dialog
// when there is one, else the browser's own (filedialogs.go).
func (b *Browser) queueSaveDialog(r download.SaveRequest) {
	b.queueDialog(saveQueued{req: r})
}

func (b *Browser) openSaveDialog(r download.SaveRequest) {
	b.closeDownloadsBubble()
	if b.popupOpen() {
		b.closePopup()
	}
	if b.addrFocus {
		b.blurAddress()
	}
	b.acc.kfocus = ""
	b.dirtyCh = true
	dir := r.Dir
	if dir == "" {
		dir = download.DefaultDir()
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		// no such folder (no Downloads folder): start in the home folder,
		// whose listing the user can browse from
		if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
			dir = home
		}
	}
	d := &saveDialog{req: r, shown: time.Now()}
	d.setField(filepath.Join(dir, r.Name))
	b.dl.save = d
	d.refreshList()
	b.dl.dirty, b.dirtyPg = true, true
}

func (d *saveDialog) setField(s string) {
	d.field = []rune(clipRunes(s, 4096))
	d.caret = len(d.field)
	d.anchor = d.caret
	d.err, d.replace = "", ""
}

// sel is the field's selection (start, end; equal when empty).
func (d *saveDialog) sel() (int, int) {
	a, c := min(d.anchor, len(d.field)), min(d.caret, len(d.field))
	return min(a, c), max(a, c)
}

// saveFocusStops are the dialog's keyboard stops in Tab order.
func (d *saveDialog) focusStops() []string {
	stops := []string{"", "list"}
	if d.page != nil {
		stops = append(stops, "fmt")
	}
	return append(stops, "cancel", "save")
}

// refreshList lists the directory of the field's path (bounded).
func (d *saveDialog) refreshList() {
	path := string(d.field)
	dir := path
	if !strings.HasSuffix(path, string(filepath.Separator)) {
		dir = filepath.Dir(path)
	}
	if dir == d.listDir && d.entries != nil {
		return
	}
	d.listDir, d.entries, d.more, d.scroll = dir, []saveEntry{}, false, 0
	if !filepath.IsAbs(dir) {
		return
	}
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	defer f.Close()
	es, _ := f.ReadDir(saveMaxList + 1)
	if len(es) > saveMaxList {
		es, d.more = es[:saveMaxList], true
	}
	for _, e := range es {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue // hidden files, as file dialogs do by default
		}
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			if fi, err := os.Stat(filepath.Join(dir, name)); err == nil {
				isDir = fi.IsDir()
			}
		}
		if !isDir && !d.open.accepts(name) {
			continue // <input accept>; a typed name is still taken
		}
		d.entries = append(d.entries, saveEntry{name: name, dir: isDir})
	}
	sort.Slice(d.entries, func(i, j int) bool {
		a, c := d.entries[i], d.entries[j]
		if a.dir != c.dir {
			return a.dir
		}
		return strings.ToLower(a.name) < strings.ToLower(c.name)
	})
	if filepath.Dir(dir) != dir {
		d.entries = append([]saveEntry{{name: "..", dir: true}}, d.entries...)
	}
}

type saveLayout struct {
	box, field, list, save, cancel geom.Rect
	formats                        geom.Rect // "Save page as" format row
	rows                           []geom.Rect
}

func (b *Browser) saveLayout() saveLayout {
	var l saveLayout
	w := math.Min(saveW, b.uiW()-24)
	x0 := (b.uiW() - w) / 2
	y0 := float64(b.ch)/b.scale + 16
	inner := w - 2*dialogPad
	y := y0 + dialogPad + dialogLineH + 10
	l.field = geom.RectXYWH(x0+dialogPad, y, inner, 28)
	y += 28 + 10
	rows := saveListRows
	if avail := b.uiH() - y - 120; avail < float64(rows)*saveRowH {
		rows = max(3, int(avail/saveRowH))
	}
	l.list = geom.RectXYWH(x0+dialogPad, y, inner, float64(rows)*saveRowH+4)
	for i := 0; i < rows; i++ {
		l.rows = append(l.rows, geom.RectXYWH(l.list.Min.X+2, l.list.Min.Y+2+float64(i)*saveRowH, inner-4, saveRowH))
	}
	y += l.list.H() + 8 + dlLineH + 12
	if d := b.dl.save; d != nil && d.page != nil {
		y += saveFmtLabelH                                          // the "Format" label
		l.formats = geom.RectXYWH(x0+dialogPad, y, inner, saveFmtH) // savepage.go
		y += saveFmtH + 10
	}
	right := x0 + w - dialogPad
	l.save = geom.RectXYWH(right-dialogBtnW, y, dialogBtnW, dialogBtnH)
	l.cancel = geom.RectXYWH(right-2*dialogBtnW-10, y, dialogBtnW, dialogBtnH)
	y += dialogBtnH + dialogPad
	l.box = geom.Rect{Min: geom.Pt(x0, y0), Max: geom.Pt(x0+w, y)}
	return l
}

func (b *Browser) paintSaveDialog() {
	d := b.dl.save
	p := b.painter(b.buf)
	area := geom.Rect{Min: geom.Pt(0, float64(b.ch)/b.scale), Max: geom.Pt(b.uiW(), b.uiH())}
	p.rect(area, colScrim)
	l := b.saveLayout()
	p.round(l.box.Inset(-1, -1, -1, -1), 9, colDialogShadow)
	p.round(l.box, 8, colField)
	x := l.box.Min.X + dialogPad
	inner := l.box.W() - 2*dialogPad
	title := i18n.T("downloads.save_file", "Save file")
	if d.page != nil {
		title = i18n.T("downloads.save_page_as", "Save page as") // savepage.go; the menu's "Save page as…"
	}
	tp := *p
	tp.size = 16 // a dialog title, as the print dialog's
	if d.open != nil {
		title = d.open.titleFit(&tp, inner) // filedialogs.go
	}
	tp.text(title, x, tp.baseline(l.box.Min.Y+dialogPad, dialogLineH), inner, colText)
	ring := func(r geom.Rect, radius float64) { // the keyboard focus ring
		p.strokeRound(r.Inset(-2.5, -2.5, -2.5, -2.5), radius+2, 2, colFocus)
	}
	// path field
	p.round(l.field, 4, colField)
	if d.kf == "" {
		p.strokeRound(l.field.Inset(1, 1, 1, 1), 4, 2, colFocus)
	} else {
		p.strokeRound(l.field.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
	}
	p.c.Save()
	p.c.ClipRect(l.field.Inset(4, 2, 4, 2))
	cx := p.measure(string(d.field[:d.caret]))
	off := math.Max(0, cx-(l.field.W()-20))
	tx := l.field.Min.X + 8 - off
	d.fieldTX = tx
	base := p.baseline(l.field.Min.Y, l.field.H())
	if s0, s1 := d.sel(); s0 != s1 && d.kf == "" {
		x0 := tx + p.measure(string(d.field[:s0]))
		x1 := tx + p.measure(string(d.field[:s1]))
		p.rect(geom.Rect{Min: geom.Pt(x0, l.field.Min.Y+5), Max: geom.Pt(x1, l.field.Max.Y-5)}, colSel)
	}
	p.text(string(d.field), tx, base, 0, colText)
	if d.kf == "" {
		p.rect(geom.RectXYWH(tx+cx, l.field.Min.Y+6, 1.2, l.field.H()-12), colText)
	}
	p.c.Restore()
	// listing
	p.strokeRound(l.list.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
	if d.kf == "list" {
		ring(l.list, 4)
	}
	p.c.Save()
	p.c.ClipRect(l.list.Inset(1, 1, 1, 1))
	for i, rr := range l.rows {
		k := d.scroll + i
		if k >= len(d.entries) {
			break
		}
		e := d.entries[k]
		if d.hover == "row:"+itoaUI(k) || d.kf == "list" && k == d.listSel {
			p.rect(rr, colHover)
		}
		if d.kf == "list" && k == d.listSel {
			p.strokeRound(rr.Inset(0.5, 0.5, 0.5, 0.5), 3, 1, colFocus)
		}
		if d.open != nil && !e.dir && d.open.isPicked(filepath.Join(d.listDir, e.name)) {
			p.rect(rr, colHover) // selected (open dialog with multiple)
			p.strokeRound(rr.Inset(0.5, 0.5, 0.5, 0.5), 3, 1, colFocus)
		}
		ix, iy := rr.Min.X+8, rr.Min.Y+5
		if e.dir {
			// folder glyph
			p.round(geom.RectXYWH(ix, iy+2, 14, 10), 1.5, colFolder)
			p.round(geom.RectXYWH(ix, iy, 6, 4), 1, colFolder)
		} else {
			p.strokeRound(geom.RectXYWH(ix+2, iy, 10, 13), 1, 1, colTextDim)
		}
		col := colText
		if !e.dir {
			col = colTextDim
		}
		name := e.name
		if e.dir && name != ".." {
			name += string(filepath.Separator)
		}
		p.text(name, ix+22, p.baseline(rr.Min.Y, rr.H()), rr.W()-34, col)
	}
	if len(d.entries) == 0 {
		p.text(i18n.T("downloads.no_such_folder", "(no such folder)"), l.list.Min.X+10, p.baseline(l.list.Min.Y+2, saveRowH), inner-20, colTextDim)
	}
	p.c.Restore()
	msg, col := i18n.T("downloads.folder", "Folder: {dir}", "dir", d.listDir), colTextDim
	if d.more {
		msg = i18n.T("downloads.folder_first", "Folder: {dir} (first {n} entries)", "dir", d.listDir, "n", 1000)
	}
	if d.open != nil && len(d.open.picked) > 0 {
		msg = i18n.T("downloads.n_selected", "{n, plural, one {# file selected} other {# files selected}}", "n", len(d.open.picked))
	}
	if d.err != "" {
		msg, col = d.err, colWarn
	}
	p.text(msg, x, p.baseline(l.list.Max.Y+6, dlLineH), inner, col)
	button := func(r geom.Rect, label string, primary bool, id string) {
		bg, fg := colField, colFocus
		if primary {
			bg, fg = colFocus, colField
		}
		p.round(r, 4, bg)
		if !primary {
			p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		if d.hover == id {
			p.round(r, 4, colHover)
		}
		lw := p.measure(label)
		p.text(label, r.Min.X+math.Max(4, (r.W()-lw)/2), p.baseline(r.Min.Y, r.H()), r.W()-8, fg)
		if d.kf == id {
			ring(r, 4)
		}
	}
	label := i18n.T("common.save", "Save")
	if d.replace != "" {
		label = i18n.T("downloads.replace", "Replace")
	}
	if d.open != nil {
		label = i18n.T("common.open", "Open")
	}
	button(l.save, label, true, "save")
	if d.page != nil {
		ls := *p
		ls.size = 12
		ls.text(i18n.T("downloads.format", "Format"), l.formats.Min.X, ls.baseline(l.formats.Min.Y-saveFmtLabelH, saveFmtLabelH), inner, colTextDim)
		b.paintSaveFormats(p, d.page, l.formats) // savepage.go
		if d.kf == "fmt" && d.page.sel >= 0 && d.page.sel < len(d.page.rects) {
			ring(d.page.rects[d.page.sel], 4)
		}
	}
	button(l.cancel, i18n.T("common.cancel", "Cancel"), false, "cancel")
}

func (b *Browser) saveDialogMouse(e platform.MouseEvent) {
	d := b.dl.save
	l := b.saveLayout()
	pt := geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)
	hit := ""
	switch {
	case l.field.Contains(pt):
		hit = "field"
	case l.save.Contains(pt):
		hit = "save"
	case l.cancel.Contains(pt):
		hit = "cancel"
	case d.page != nil && d.page.at(pt) >= 0:
		hit = "fmt:" + itoaUI(d.page.at(pt)) // savepage.go
	default:
		for i, rr := range l.rows {
			if rr.Contains(pt) && d.scroll+i < len(d.entries) {
				hit = "row:" + itoaUI(d.scroll+i)
			}
		}
	}
	if d.page != nil {
		d.page.hover = -1
		if strings.HasPrefix(hit, "fmt:") {
			d.page.hover = atoiUI(hit[4:])
		}
	}
	if hit != d.hover {
		d.hover = hit
		b.dl.dirty = true
	}
	switch e.Kind {
	case platform.MouseDown:
		if e.Button == platform.ButtonLeft {
			if hit == "save" && d.early() {
				d.press = ""
				return
			}
			d.press = hit
			d.kf = "" // the pointer gives the keyboard back to the field
			b.dl.dirty = true
			if hit == "field" {
				d.caret = saveFieldIndex(b.painter(nil), d.field, d.fieldTX, pt.X)
				if !e.Mods.Shift() {
					d.anchor = d.caret
				}
			}
		}
	case platform.MouseUp:
		pressed := d.press
		d.press = ""
		if e.Button != platform.ButtonLeft || pressed == "" || pressed != hit {
			return
		}
		switch {
		case hit == "save":
			if !d.early() {
				b.saveDialogAccept()
			}
		case hit == "cancel":
			b.saveDialogDone("", false)
		case strings.HasPrefix(hit, "fmt:"):
			b.pickSaveFormat(atoiUI(hit[4:])) // savepage.go
		case strings.HasPrefix(hit, "row:"):
			k := atoiUI(hit[4:])
			if k >= 0 && k < len(d.entries) {
				b.saveDialogPick(d.entries[k])
			}
		}
	}
}

// saveDialogWheel scrolls the listing.
func (b *Browser) saveDialogWheel(e platform.WheelEvent) bool {
	d := b.dl.save
	if d == nil {
		return false
	}
	l := b.saveLayout()
	step := 1
	if e.DY < 0 {
		step = -1
	} else if e.DY == 0 {
		return true
	}
	d.scroll = max(0, min(d.scroll+3*step, len(d.entries)-len(l.rows)))
	b.dl.dirty = true
	return true
}

// saveDialogPick handles a click on a listing entry: a folder opens, a
// file takes its name (a double click on a file saves).
func (b *Browser) saveDialogPick(e saveEntry) {
	d := b.dl.save
	if d.open != nil {
		b.openDialogPick(e) // filedialogs.go
		return
	}
	name := filepath.Base(string(d.field))
	if strings.HasSuffix(string(d.field), string(filepath.Separator)) {
		name = d.req.Name
	}
	switch {
	case e.name == "..":
		d.setField(filepath.Join(filepath.Dir(d.listDir), name))
	case e.dir:
		d.setField(filepath.Join(d.listDir, e.name, name))
	default:
		double := d.lastPick == e.name && time.Since(d.pickedAt) < 500*time.Millisecond
		d.setField(filepath.Join(d.listDir, e.name))
		d.lastPick, d.pickedAt = e.name, time.Now()
		if double {
			b.saveDialogAccept()
			return
		}
	}
	d.refreshList()
	b.dl.dirty = true
}

// saveDialogAccept validates the path and answers the request.
func (b *Browser) saveDialogAccept() {
	d := b.dl.save
	if d.open != nil {
		b.openDialogAccept() // filedialogs.go
		return
	}
	p := strings.TrimSpace(string(d.field))
	if strings.HasPrefix(p, "~"+string(filepath.Separator)) {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	b.dl.dirty = true
	if !filepath.IsAbs(p) {
		d.err = i18n.T("downloads.err_full_path", "Enter a full path, such as {path}", "path", filepath.Join(download.DefaultDir(), d.req.Name))
		return
	}
	p = filepath.Clean(p)
	if fi, err := os.Stat(p); err == nil && fi.IsDir() {
		d.setField(filepath.Join(p, d.req.Name)) // a folder: open it
		d.refreshList()
		return
	}
	dir, base := filepath.Split(p)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		d.err = i18n.T("downloads.err_no_folder", "The folder {dir} does not exist.", "dir", filepath.Clean(dir))
		return
	}
	if s := download.SanitizeFilename(base); s != base {
		if s == "" {
			d.err = i18n.T("downloads.err_bad_name", "This file name cannot be used.")
			return
		}
		d.setField(filepath.Join(dir, s))
		d.err = i18n.T("downloads.err_renamed", "The name was changed to a safe one; press Save again.")
		return
	}
	if f := d.page.companionFolder(base); f != "" && d.replace != p { // savepage.go: "Webpage, complete"
		if _, err := os.Lstat(filepath.Join(dir, f)); err == nil {
			d.replace = p
			d.err = i18n.T("downloads.err_folder_exists", "The folder {dir} already exists. Do you want to replace its files?", "dir", f)
			return
		}
	}
	if _, err := os.Lstat(p); err == nil && d.replace != p {
		d.replace = p
		d.err = i18n.T("downloads.err_exists", "{name} already exists. Do you want to replace it?", "name", base)
		return
	}
	b.saveDialogDone(p, true)
}

func (b *Browser) saveDialogDone(path string, ok bool) {
	d := b.dl.save
	b.dl.save = nil
	b.dirtyPg, b.dirtyCh = true, true
	if d.open != nil {
		var paths []string
		if ok {
			paths = []string{path}
		}
		d.open.reply(paths)
	} else {
		d.req.Reply(path, ok)
	}
	b.nextDialog() // filedialogs.go
}

func (b *Browser) saveDialogKey(e platform.KeyEvent) {
	d := b.dl.save
	b.dl.dirty = true
	ctrl := accelMods(e.Mods)
	switch {
	case e.Key == "Escape":
		b.saveDialogDone("", false)
		return
	case e.Key == "Tab" && !ctrl && !e.Mods.Alt():
		stops := d.focusStops()
		i := 0
		for k, s := range stops {
			if s == d.kf {
				i = k
			}
		}
		if e.Mods.Shift() {
			i = (i + len(stops) - 1) % len(stops)
		} else {
			i = (i + 1) % len(stops)
		}
		d.kf = stops[i]
		if d.kf == "list" {
			d.listSel = max(0, min(d.listSel, len(d.entries)-1))
		}
		return
	}
	switch d.kf {
	case "list":
		b.saveListKey(e)
		return
	case "fmt":
		switch e.Key {
		case "ArrowLeft", "ArrowUp":
			b.pickSaveFormat(d.page.sel - 1) // savepage.go
		case "ArrowRight", "ArrowDown":
			b.pickSaveFormat(d.page.sel + 1)
		case "Enter":
			if !e.Repeat && !d.early() {
				b.saveDialogAccept()
			}
		}
		return
	case "cancel", "save":
		if e.Key == "Enter" || e.Key == " " || e.Key == "Space" {
			if d.kf == "cancel" {
				b.saveDialogDone("", false)
			} else if !e.Repeat && !d.early() {
				b.saveDialogAccept()
			}
		}
		return
	}
	s0, s1 := d.sel()
	// replace puts s in place of the selection
	replace := func(s string) {
		ins := []rune(s)
		if len(d.field)-(s1-s0)+len(ins) > 4096 {
			return
		}
		r := append(append(append([]rune{}, d.field[:s0]...), ins...), d.field[s1:]...)
		d.field, d.caret = r, s0+len(ins)
		d.anchor = d.caret
		d.err, d.replace = "", ""
		d.refreshList()
	}
	move := func(i int) {
		d.caret = max(0, min(i, len(d.field)))
		if !e.Mods.Shift() {
			d.anchor = d.caret
		}
	}
	key := strings.ToLower(e.Key)
	switch {
	case e.Key == "Enter":
		if !e.Repeat && !d.early() {
			b.saveDialogAccept()
		}
	case e.Key == "Backspace":
		if s0 == s1 && s0 > 0 {
			s0--
		}
		if s0 != s1 {
			replace("")
		}
	case e.Key == "Delete":
		if s0 == s1 && s1 < len(d.field) {
			s1++
		}
		if s0 != s1 {
			replace("")
		}
	case e.Key == "ArrowLeft":
		if s0 != s1 && !e.Mods.Shift() {
			move(s0)
		} else {
			move(d.caret - 1)
		}
	case e.Key == "ArrowRight":
		if s0 != s1 && !e.Mods.Shift() {
			move(s1)
		} else {
			move(d.caret + 1)
		}
	case e.Key == "Home":
		move(0)
	case e.Key == "End":
		move(len(d.field))
	case ctrl && key == "a":
		d.anchor, d.caret = 0, len(d.field)
	case ctrl && (key == "c" || key == "x"):
		if b.clip != nil && s0 != s1 {
			_ = b.clip.WriteClipboard(string(d.field[s0:s1]))
			if key == "x" {
				replace("")
			}
		}
	case ctrl && key == "v" && b.clip != nil:
		if s, err := b.clip.ReadClipboard(); err == nil {
			replace(cleanDialogText(s, true))
		}
	case ctrl || e.Mods.Alt():
	case e.Text != "":
		if s := cleanDialogText(e.Text, true); s != "" {
			replace(s)
		}
	}
}

// saveListKey moves in the listing (Up/Down/Home/End/PageUp/PageDown)
// and opens the row the keyboard is on (Enter, Space).
func (b *Browser) saveListKey(e platform.KeyEvent) {
	d := b.dl.save
	n := len(d.entries)
	if n == 0 {
		if e.Key == "Enter" && !e.Repeat && !d.early() {
			b.saveDialogAccept()
		}
		return
	}
	rows := len(b.saveLayout().rows)
	i := max(0, min(d.listSel, n-1))
	switch e.Key {
	case "ArrowUp":
		i--
	case "ArrowDown":
		i++
	case "Home":
		i = 0
	case "End":
		i = n - 1
	case "PageUp":
		i -= max(1, rows-1)
	case "PageDown":
		i += max(1, rows-1)
	case "Enter", " ", "Space":
		if e.Repeat {
			return
		}
		b.saveDialogPick(d.entries[i])
		if b.dl.save == d {
			d.listSel = 0
		}
		return
	}
	d.listSel = max(0, min(i, n-1))
	if d.listSel < d.scroll {
		d.scroll = d.listSel
	} else if rows > 0 && d.listSel >= d.scroll+rows {
		d.scroll = d.listSel - rows + 1
	}
}

// saveFieldIndex is the caret position for chrome x in field text
// painted from tx.
func saveFieldIndex(p *painter, field []rune, tx, x float64) int {
	best, bd := 0, math.Inf(1)
	for i := 0; i <= len(field); i++ {
		w := p.measure(string(field[:i]))
		if dd := math.Abs(tx + w - x); dd < bd {
			best, bd = i, dd
		}
		if tx+w > x+40 {
			break
		}
	}
	return best
}

// dlConfigure gives a tab's engine page the download manager.
func (b *Browser) dlConfigure(t *tab, cfg *engine.Config) {
	if t != nil && t.priv {
		pm := b.privateTabDownloads()
		if pm == nil {
			return // never fall back to regular downloads for a private tab
		}
		cfg.Downloads = pm
		if b.prof != nil {
			cfg.RegularDownloads = func() (*download.Manager, func()) { return lendDownloads(b.prof) }
		}
	}
	if cfg.Downloads == nil {
		if b.dl.m == nil {
			return
		}
		cfg.Downloads = b.dl.m
		if reg := regularProfileOf(b.prof); reg != nil {
			cfg.RegularDownloads = func() (*download.Manager, func()) { return lendDownloads(reg) } // alwaysprivate.go
		}
	}
	// a tab a page opened only for a download closes, as in Chromium
	cfg.OnDownloadInEmptyTab = func() {
		t.post(func(b *Browser) {
			if i := b.tabIndex(t); i >= 0 && len(b.tabs) > 1 {
				b.closeTab(i)
				b.dirtyCh, b.dirtyPg = true, true
			}
		})
	}
}

// dlTabClosed drops the automatic-download state and prompts of a closed
// tab (its requests are refused, nothing is remembered).
func (b *Browser) dlTabClosed(t *tab) {
	var drop []dlPrompt
	keep := func(ps []dlPrompt) []dlPrompt {
		out := ps[:0]
		for _, pr := range ps {
			if pr.tab == t {
				drop = append(drop, pr)
			} else {
				out = append(out, pr)
			}
		}
		clear(ps[len(out):])
		return out
	}
	b.dl.prompts, b.dl.waiting = keep(b.dl.prompts), keep(b.dl.waiting)
	for _, pr := range drop {
		pr.decide(false, false)
	}
	if m := b.existingTabDownloads(t); m != nil && t.page != nil {
		m.ForgetTab(t.page)
	}
}
