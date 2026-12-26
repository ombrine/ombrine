package tui

import (
	"strconv"
	"sync/atomic"
	"time"

	"browser/dom"
	"browser/engine"
	"browser/internal/i18n"
	"browser/textgrid"
	"browser/tui/vt"
)

// Tabs. Every tab has its own engine page (history, scripts, dialogs)
// and its own copy of the page state below; app embeds the current one,
// so the rest of the TUI reads a.grid, a.page, a.top as before. Engine
// callbacks and background results name their tab: they update it
// whether or not it is current (onTab). Background tabs do not fetch
// grids; they do when they become current.
//
// Keys: t new tab (URL prompt), T open the current link in a new tab, W
// or Ctrl-W close the tab, { } (or Ctrl-PgUp/PgDn) previous / next tab,
// Alt-1..9 tab n, Alt-t the tab list. The tab bar (a line under the title
// bar) shows when there is more than one tab; a click on it switches.

// maxTabs bounds the tabs (each is an engine page).
const maxTabs = 64

// tabState is the per-tab state.
type tabState struct {
	page *engine.Page

	grid        *textgrid.Grid
	docKey      *dom.Document // identity of the grid's document (never dereferenced)
	order       []int         // element indices in visual order
	top         int           // first grid row shown
	left        int           // first grid column shown
	cur         int           // current element (-1: none)
	curNode     *dom.Node     // identity of the current element across grids
	wantCol     int           // desired column across consecutive vertical moves
	hasWantCol  bool          // wantCol is active from a vertical move
	scrollFocus bool          // current element was auto-picked by scrolling (Space keeps paging)
	fetching    bool
	wantGrid    bool
	fetchDue    bool
	lastGrid    time.Time
	engSeen     float64 // engine scroll offset seen at the last fetch
	sentY       float64 // scroll offset last sent to the engine
	scrollT     *time.Timer

	title, url string
	loading    bool
	loadStart  time.Time
	search     search

	touched bool // a key or click since the document loaded (else the first element follows the loading page)
	// noDialogs dismisses the page's further alert/confirm/prompt
	// dialogs (Ctrl-C in a dialog), until the user navigates: userNav is
	// set by the user's navigations (typed address, link or button
	// activation, back/forward/reload keys) and clears noDialogs when the
	// next document arrives. A document the page loads itself (a reload
	// loop) does not end the block.
	noDialogs atomic.Bool
	userNav   bool
	setter    valueSetter
	// waiting is a page dialog that arrived while the tab was in the
	// background: shown when it becomes current.
	waiting *jsDialog
	// cache keeps the tab's scaled image pixels (used on the page loop
	// only, inside Page.Do).
	reader    engine.ReaderState // reader view state of the page (reader.go)
	cache     *textgrid.ImageCache
	cachePage *engine.Page // the page cache belongs to
}

func newTabState() *tabState {
	return &tabState{cur: -1}
}

// onTab runs fn with t as the current tab's state (a background tab's
// engine callback or result); a.bg tells fn that t is not on screen.
func (a *app) onTab(t *tabState, fn func()) {
	if t == a.tabState {
		fn()
		return
	}
	if a.tabIndex(t) < 0 {
		return // closed
	}
	cur, bg := a.tabState, a.bg
	a.tabState, a.bg = t, true
	defer func() { a.tabState, a.bg = cur, bg }()
	fn()
}

func (a *app) tabIndex(t *tabState) int {
	for i, x := range a.tabs {
		if x == t {
			return i
		}
	}
	return -1
}

// newTab opens a tab loading s (typed address; "" about:help) and makes
// it current unless background.
func (a *app) newTab(s string, background bool) {
	t := a.addTab()
	if t == nil {
		return
	}
	if s == "" {
		s = helpPage // an empty tab shows the keys (keytable.go)
	}
	if background {
		a.onTab(t, func() { a.navigate(s) })
		a.setStatus(i18n.T("tui.tabs.opened", "opened in tab {n}", "n", len(a.tabs)), false)
		return
	}
	a.switchTab(len(a.tabs) - 1)
	a.navigate(s)
}

// switchTab makes tab i current.
func (a *app) switchTab(i int) {
	if i < 0 || i >= len(a.tabs) || a.tabs[i] == a.tabState {
		return
	}
	if a.mode == modeEdit {
		a.endEdit()
	}
	a.mode, a.edit, a.area, a.popup, a.prompt, a.hints = modeNormal, nil, nil, nil, nil, nil
	a.quitAsk = false
	a.tabState = a.tabs[i]
	a.status = ""
	a.wantGrid = true
	a.maybeFetch()
	if d := a.waiting; d != nil {
		a.waiting = nil
		a.showDialog(d)
	}
	a.nextAuthDialog() // authprompt.go
}

// closeTab closes tab i; the last tab quits (after asking).
func (a *app) closeTab(i int) {
	if i < 0 || i >= len(a.tabs) {
		return
	}
	if len(a.tabs) == 1 {
		a.askQuit()
		return
	}
	t := a.tabs[i]
	if t == a.tabState {
		next := i + 1
		if next >= len(a.tabs) {
			next = i - 1
		}
		a.switchTab(next)
	}
	before := a.pageTop()
	a.tabs = append(a.tabs[:i:i], a.tabs[i+1:]...)
	if d := t.waiting; d != nil && d.reply != nil {
		t.waiting = nil
		d.reply <- engine.DialogResult{}
	}
	if t.scrollT != nil {
		t.scrollT.Stop()
	}
	if p := t.page; p != nil {
		go p.Close()
	}
	if a.pageTop() != before {
		a.resizePages()
	}
}

// cycleTab goes to the next (1) or previous (-1) tab.
func (a *app) cycleTab(dir int) {
	n := len(a.tabs)
	if n < 2 {
		a.setStatus(i18n.T("tui.tabs.one", "one tab (t: new tab)"), false)
		return
	}
	a.switchTab(((a.tabIndex(a.tabState)+dir)%n + n) % n)
}

// openLinkInTab opens the current link in a new background tab.
func (a *app) openLinkInTab() {
	e := a.elem(a.cur)
	if e == nil || e.Kind != textgrid.ElemLink || e.URL == "" {
		a.setStatus(i18n.T("tui.keys.no_link", "no link selected"), true)
		return
	}
	from := "about:blank"
	if a.grid != nil && a.grid.URL != "" {
		from = a.grid.URL
	}
	if !openableInTab(e.URL, from) {
		a.setStatus(i18n.T("tui.tabs.cannot_open", "this link cannot open in a new tab"), true)
		return
	}
	a.newTabFrom(e.URL, from)
}

// addTab adds a tab with its page, not yet navigated (nil: too many).
func (a *app) addTab() *tabState {
	if len(a.tabs) >= maxTabs {
		a.setStatus(i18n.T("tui.tabs.max", "at most {n} tabs", "n", maxTabs), true)
		return nil
	}
	if a.mode == modeEdit {
		a.endEdit()
	}
	t := newTabState()
	before := a.pageTop()
	a.tabs = append(a.tabs, t)
	t.page = a.newPage(t)
	if a.pageTop() != before {
		a.resizePages()
	}
	return t
}

// newTabFrom opens a page's link in a new background tab as a
// navigation initiated by that page (from: its URL): the engine's
// top-level navigation policy applies as it does to a click, so a web
// page cannot open file:, internal about: pages or data: documents this
// way. The URL is the link's, never reinterpreted as typed input.
func (a *app) newTabFrom(link, from string) {
	t := a.addTab()
	if t == nil {
		return
	}
	a.onTab(t, func() {
		a.userNav = true
		a.loading, a.loadStart = true, time.Now()
		t.page.NavigateFrom(link, from)
	})
	a.setStatus(i18n.T("tui.tabs.opened", "opened in tab {n}", "n", len(a.tabs)), false)
}

// openableInTab: links that load a document (not javascript:, which
// would run in an empty page, or mailto: and other schemes).
func openableInTab(u, from string) bool {
	has := func(s, p string) bool { return len(s) >= len(p) && equalFoldASCII(s[:len(p)], p) }
	if has(u, "http:") || has(u, "https:") {
		return true
	}
	// local and internal pages only from local and internal pages (the
	// engine checks again: navigationAllowed)
	local := has(from, "file:") || has(from, "about:")
	return local && (has(u, "file:") || has(u, "about:") || has(u, "data:"))
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if x >= 'A' && x <= 'Z' {
			x += 'a' - 'A'
		}
		if y >= 'A' && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// tabKey handles the tab keys in normal mode; false if ev is not one.
func (a *app) tabKey(ev vt.Event) bool {
	if ev.Kind != vt.EvKey {
		return false
	}
	switch {
	case ev.Key == vt.KeyRune && ev.Mod == 0 && ev.Rune == 't':
		a.openPrompt(i18n.T("tui.tabs.url_prompt", "New tab URL: "), "", func(s string) { a.newTab(s, false) })
	case ev.Key == vt.KeyRune && ev.Mod == 0 && ev.Rune == 'T':
		a.openLinkInTab()
	case ev.Key == vt.KeyRune && (ev.Mod == 0 && ev.Rune == 'W' || ev.Mod == vt.ModCtrl && ev.Rune == 'w'):
		a.closeTab(a.tabIndex(a.tabState))
	case ev.Key == vt.KeyRune && ev.Mod == 0 && ev.Rune == '}', ev.Key == vt.KeyPgDn && ev.Mod == vt.ModCtrl:
		a.cycleTab(1)
	case ev.Key == vt.KeyRune && ev.Mod == 0 && ev.Rune == '{', ev.Key == vt.KeyPgUp && ev.Mod == vt.ModCtrl:
		a.cycleTab(-1)
	case ev.Key == vt.KeyRune && ev.Mod == vt.ModAlt && ev.Rune >= '1' && ev.Rune <= '9':
		i := int(ev.Rune - '1')
		if ev.Rune == '9' {
			i = len(a.tabs) - 1 // Alt-9: the last tab, as in other browsers
		}
		a.switchTab(i)
	case ev.Key == vt.KeyRune && ev.Mod == vt.ModAlt && ev.Rune == 't':
		a.openTabList()
	default:
		return false
	}
	return true
}

// tabNeedsAuth reports whether tab t has an HTTP sign-in prompt waiting
// in authQueue.
func (a *app) tabNeedsAuth(t *tabState) bool {
	for _, d := range a.authQueue {
		if d.auth != nil && d.auth.tab == t {
			return true
		}
	}
	return false
}

// tabLabel is the bar and list text of tab t.
func tabLabel(t *tabState) string {
	s := t.title
	if s == "" {
		s = t.url
	}
	if s == "" || s == "about:blank" {
		s = i18n.T("tui.tabs.new_tab", "New tab")
	}
	if t.loading {
		s = "… " + s
	}
	return s
}

// tabBarLabel adds a marker when tab t has a waiting sign-in prompt.
func (a *app) tabBarLabel(t *tabState) string {
	s := tabLabel(t)
	if a.tabNeedsAuth(t) {
		return "! " + s
	}
	return s
}

// drawTabBar draws the tab bar row (pageTop() == 2): each tab as
// " n:label ", the current one highlighted, cut to fit; tabs left of the
// window are dropped so that the current one shows.
func (a *app) drawTabBar() {
	if a.pageTop() < 2 {
		return
	}
	s := a.scr
	for x := 0; x < a.cols; x++ {
		s.Set(x, 1, vt.Cell{R: ' ', W: 1, Attr: vt.AttrDim | vt.AttrReverse})
	}
	cur := a.tabIndex(a.tabState)
	n := len(a.tabs)
	w := max(8, min(28, a.cols/max(1, n)))
	first := 0
	if per := max(1, a.cols/w); cur >= per {
		first = cur - per + 1
	}
	x := 0
	for i := first; i < n && x < a.cols; i++ {
		label := truncate(strconv.Itoa(i+1)+":"+a.tabBarLabel(a.tabs[i]), w-2)
		attr := vt.AttrReverse
		if i == cur {
			attr = vt.AttrBold
		}
		cell := " " + label + " "
		for c := 0; c < w && x+c < a.cols; c++ {
			s.Set(x+c, 1, vt.Cell{R: ' ', W: 1, Attr: attr})
		}
		s.Text(x, 1, cell, 0, 0, attr)
		x += w
	}
	if first > 0 {
		s.Set(0, 1, vt.Cell{R: '<', W: 1, Attr: vt.AttrReverse | vt.AttrBold})
	}
}

// tabAt returns the tab under screen column x of the tab bar (-1).
func (a *app) tabAt(x int) int {
	n := len(a.tabs)
	w := max(8, min(28, a.cols/max(1, n)))
	cur := a.tabIndex(a.tabState)
	first := 0
	if per := max(1, a.cols/w); cur >= per {
		first = cur - per + 1
	}
	i := first + x/w
	if i < 0 || i >= n {
		return -1
	}
	return i
}

// openTabList shows the tabs in a list box (the select popup): Enter
// switches, W or Delete closes, Esc leaves.
func (a *app) openTabList() {
	opts := make([]textgrid.Option, len(a.tabs))
	cur := a.tabIndex(a.tabState)
	for i, t := range a.tabs {
		label := strconv.Itoa(i+1) + ": " + a.tabBarLabel(t)
		if t.url != "" && t.title != "" {
			label += "  (" + originText(t.url) + ")"
		}
		opts[i] = textgrid.Option{Label: label, Selected: i == cur}
	}
	a.popup = &selectPopup{idx: -1, opts: opts, sel: cur, chosen: make([]bool, len(opts)), tabs: true}
	a.mode = modeSelect
}

// closeTabFromList closes tab i from the tab list and shows the list
// again (unless that was the last tab).
func (a *app) closeTabFromList(i int) {
	if len(a.tabs) == 1 {
		a.popup, a.mode = nil, modeNormal
		a.askQuit()
		return
	}
	a.popup, a.mode = nil, modeNormal
	a.closeTab(i)
	a.openTabList()
	if a.popup != nil {
		a.popup.sel = min(i, len(a.popup.opts)-1)
	}
}
