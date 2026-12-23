package ui

import (
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// UI flows of the browsing features: suggestions, bookmarks bar, bookmark
// editor, recently closed tabs, back/forward menus, find bar.

func browsePagesServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		name := strings.Trim(r.URL.Path, "/")
		if name == "" {
			name = "root"
		}
		body := "<p>hello " + name + "</p>"
		if name == "find" {
			body = `<p>Alpha beta <b>gam</b>ma alpha.</p><p style="display:none">alpha hidden</p><p>ALPHA end</p>` +
				`<div style="height:3000px"></div><p>alpha far below</p>`
		}
		fmt.Fprintf(w, `<title>Page %s</title><body style="margin:0">%s`, name, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// bh drives a browser on a headless window (own harness: the shared
// test helpers of the package are being reworked by other changes).
type bh struct {
	t    *testing.T
	win  *syncWin
	b    *Browser
	done chan error
}

// syncWin delivers injected events through an unbuffered channel: Inject
// returns once the UI loop took the event, so a following call (which
// runs on the same goroutine) sees its effect.
type syncWin struct {
	*headless.Window
	ev chan platform.Event
}

func (w *syncWin) Events() <-chan platform.Event { return w.ev }

func (w *syncWin) Inject(e platform.Event) {
	select {
	case w.ev <- e:
	case <-time.After(10 * time.Second):
		panic("UI loop not taking events")
	}
}

func startBrowse(t *testing.T, cfg Config) *bh {
	t.Helper()
	h := &bh{t: t, win: &syncWin{Window: headless.New(900, 650), ev: make(chan platform.Event)}, done: make(chan error, 1)}
	cfg.Window, cfg.Width, cfg.Height, cfg.Scripting, cfg.Quiet = h.win, 900, 580, true, true
	started := make(chan *Browser, 1)
	go func() { h.done <- run(cfg, func(b *Browser) { started <- b }) }()
	h.b = <-started
	t.Cleanup(h.quit)
	return h
}

func (h *bh) call(fn func()) {
	h.t.Helper()
	ch := make(chan struct{})
	h.b.postUser(func() { defer close(ch); fn() })
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		h.t.Fatal("UI call timed out")
	}
}

func (h *bh) quit() {
	h.b.postUser(func() { h.b.quit = true })
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		h.t.Error("browser did not quit")
	}
}

func (h *bh) key(k, text string, m platform.Mods) {
	h.win.Inject(platform.KeyEvent{Key: k, Text: text, Mods: m, Down: true})
	h.win.Inject(platform.KeyEvent{Key: k, Mods: m})
	h.call(func() {}) // the loop handled the events
}

func (h *bh) typeURL(u string) {
	h.key("l", "l", platform.ModCtrl)
	h.typeText(u)
	h.key("Enter", "", 0)
}

func (h *bh) clickAt(x, y int) {
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	h.call(func() {})
}

func (h *bh) shown() (addr, title string) {
	h.call(func() {
		addr = string(h.b.addr)
		if t := h.b.cur(); t != nil {
			title = t.title
		}
	})
	return
}

func (h *bh) waitTitle(want string) {
	h.t.Helper()
	waitUntil(h.t, "title "+want, func() bool { _, ti := h.shown(); return ti == want })
}

func shotDir() string { return os.Getenv("UI_SHOT_DIR") }

func (h *bh) browseShot(name string) {
	dir := shotDir()
	if dir == "" {
		return
	}
	time.Sleep(150 * time.Millisecond)
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		h.t.Log(err)
		return
	}
	defer f.Close()
	png.Encode(f, h.win.Image())
}

func (h *bh) typeText(s string) {
	for _, r := range s {
		h.key(string(r), string(r), 0)
	}
}

func (h *bh) rightClickAt(x, y int) {
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonRight, Buttons: platform.ButtonsRight})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonRight})
	h.call(func() {})
}

func TestUISuggestionsDropdown(t *testing.T) {
	srv := browsePagesServer(t)
	prof := profile.OpenInMemory()
	hist := prof.History()
	base := strings.TrimPrefix(srv.URL, "http://")
	now := time.Now()
	for i := 0; i < 5; i++ {
		hist.Add(srv.URL+"/alpha", "Alpha page", now.Add(-time.Duration(i)*time.Hour))
	}
	hist.MarkTyped(srv.URL + "/alpha")
	hist.Add(srv.URL+"/alphabet", "Alphabet soup", now.Add(-48*time.Hour))
	hist.Add(srv.URL+"/other", "Other page about alpha", now.Add(-time.Hour))
	prof.Bookmarks().Add(srv.URL+"/starred-alpha", "Starred alpha bookmark")
	h := startBrowse(t, Config{Profile: prof, Home: srv.URL + "/root"})
	h.waitTitle("Page root")

	// inline completion of the typed URL prefix
	h.key("l", "l", platform.ModCtrl)
	h.typeText(base + "/al")
	waitUntil(t, "dropdown", func() bool {
		var ok bool
		h.call(func() { ok = h.b.suggestOpen() })
		return ok
	})
	var addr string
	var sel0, sel1 int
	var rows []suggestItem
	h.call(func() {
		addr = string(h.b.addr)
		sel0, sel1 = min(h.b.anchor, h.b.caret), max(h.b.anchor, h.b.caret)
		rows = append(rows, h.b.fx.sugg.items...)
	})
	if addr != base+"/alpha" || sel0 != len(base)+3 || sel1 != len(addr) {
		t.Errorf("inline completion: %q selection %d-%d", addr, sel0, sel1)
	}
	if len(rows) < 3 || rows[0].url != srv.URL+"/alpha" || rows[len(rows)-1].kind != sSearch {
		t.Fatalf("rows: %+v", rows)
	}
	h.browseShot("suggest-inline.png")
	// typing over the completion replaces it; Backspace does not re-complete
	h.key("Backspace", "", 0)
	h.call(func() { addr = string(h.b.addr) })
	if addr != base+"/al" {
		t.Errorf("backspace removed the completion only: %q", addr)
	}

	// title words: a new query
	h.key("a", "a", platform.ModCtrl)
	h.typeText("alpha")
	waitUntil(t, "title matches", func() bool {
		var n int
		h.call(func() { n = len(h.b.fx.sugg.items) })
		return n >= 4
	})
	h.call(func() { rows = append(rows[:0], h.b.fx.sugg.items...) })
	var urls []string
	starred := false
	for _, r := range rows {
		urls = append(urls, r.url)
		if r.url == srv.URL+"/starred-alpha" && r.starred {
			starred = true
		}
	}
	if !starred {
		t.Errorf("bookmark missing: %v", urls)
	}
	h.browseShot("suggest-dropdown.png")
	// Down selects row 1 and shows its URL
	h.key("ArrowDown", "", 0)
	h.call(func() { addr = string(h.b.addr) })
	if addr != rows[1].fill {
		t.Errorf("selected row text %q, want %q", addr, rows[1].fill)
	}
	// Escape reverts to the typed text, a second Escape closes the dropdown
	h.key("Escape", "", 0)
	h.call(func() { addr = string(h.b.addr) })
	if addr != "alpha" {
		t.Errorf("escape: %q", addr)
	}
	// Shift+Delete removes a history row
	idx := -1
	for i, r := range rows {
		if r.kind == sHistory && r.url == srv.URL+"/other" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("no history row for /other: %v", urls)
	}
	for i := 0; i < idx; i++ {
		h.key("ArrowDown", "", 0)
	}
	h.key("Delete", "", platform.ModShift)
	if v, _, _ := hist.URLInfo(srv.URL + "/other"); v != 0 {
		t.Errorf("Shift+Delete did not remove the entry (%d visits)", v)
	}
	// clicking a row opens it
	var target geom2
	h.call(func() {
		for i, r := range h.b.fx.sugg.items {
			if r.url == srv.URL+"/alphabet" {
				row := h.b.suggestRow(i)
				target = geom2{int(row.Min.X + 60), int(row.Min.Y + row.H()/2)}
			}
		}
	})
	if target.x == 0 {
		t.Fatal("no /alphabet row")
	}
	h.clickAt(target.x, target.y)
	h.waitTitle("Page alphabet")
	if _, typed, _ := hist.URLInfo(srv.URL + "/alphabet"); typed != 1 {
		t.Errorf("picked suggestion not counted as typed: %d", typed)
	}
	// Enter on the inline completion opens the completed URL
	h.key("l", "l", platform.ModCtrl)
	h.typeText(base + "/alp")
	h.key("Enter", "", 0)
	h.waitTitle("Page alpha")
}

type geom2 struct{ x, y int }

func TestUIBookmarksBar(t *testing.T) {
	srv := browsePagesServer(t)
	prof := profile.OpenInMemory()
	bm := prof.Bookmarks()
	a, _ := bm.AddIn(profile.BarFolderID, -1, srv.URL+"/a", "Page A")
	bb, _ := bm.AddIn(profile.BarFolderID, -1, srv.URL+"/b", "Page B")
	f, _ := bm.AddFolder(profile.BarFolderID, -1, "Folder")
	bm.AddIn(f.ID, -1, srv.URL+"/c", "Page C")
	for i := 0; i < 30; i++ {
		bm.AddIn(profile.BarFolderID, -1, fmt.Sprintf("%s/n%d", srv.URL, i), fmt.Sprintf("Overflow bookmark %d", i))
	}
	h := startBrowse(t, Config{Profile: prof, Home: srv.URL + "/root"})
	h.waitTitle("Page root")
	var ch0, ch1 int
	h.call(func() { ch0 = h.b.ch })
	h.key("B", "", platform.ModCtrl|platform.ModShift)
	h.call(func() { ch1 = h.b.ch })
	if ch1 != ch0+int(barH) || !prof.Prefs().Get().ShowBookmarksBar {
		t.Fatalf("bar not shown: chrome %d -> %d", ch0, ch1)
	}
	var items []barItem
	var chevron bool
	waitUntil(t, "bar layout", func() bool {
		h.call(func() { items = append(items[:0], h.b.fx.bar.items...); chevron = !h.b.fx.bar.chevron.Empty() })
		return len(items) >= 3
	})
	if items[0].bm.ID != a.ID || items[1].bm.ID != bb.ID || !items[2].bm.Folder || !chevron {
		t.Fatalf("bar items %+v chevron %v", items, chevron)
	}
	h.browseShot("bookmarks-bar.png")
	cy := int(chromeH + barH/2)
	// click opens the bookmark
	h.clickAt(int(items[1].rect.Min.X+20), cy)
	h.waitTitle("Page b")
	// folder: menu with its contents; Enter opens the first row
	h.clickAt(int(items[2].rect.Min.X+20), cy)
	var open bool
	h.call(func() { open = h.b.fx.menu != nil })
	if !open {
		t.Fatal("folder menu not open")
	}
	h.browseShot("bookmarks-folder-menu.png")
	h.key("ArrowDown", "", 0)
	h.key("Enter", "", 0)
	h.waitTitle("Page c")
	// drag A after B
	x0, x1 := int(items[0].rect.Min.X+20), int(items[1].rect.Max.X-4)
	h.win.Inject(platform.MouseEvent{X: x0, Y: cy, Kind: platform.MouseMove})
	h.win.Inject(platform.MouseEvent{X: x0, Y: cy, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	for x := x0; x <= x1; x += 10 {
		h.win.Inject(platform.MouseEvent{X: x, Y: cy, Kind: platform.MouseMove, Buttons: platform.ButtonsLeft})
	}
	h.win.Inject(platform.MouseEvent{X: x1, Y: cy, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	waitUntil(t, "reorder", func() bool {
		k := bm.Children(profile.BarFolderID)
		return len(k) > 2 && k[0].ID == bb.ID && k[1].ID == a.ID
	})
	// the page did not navigate on the drop
	_, title := h.shown()
	if title != "Page c" {
		t.Errorf("drop navigated: %q", title)
	}
	// right click → context menu → Delete (last item group: find it)
	h.call(func() { items = append(items[:0], h.b.fx.bar.items...) })
	h.rightClickAt(int(items[0].rect.Min.X+20), cy)
	var entries []menuEntry
	h.call(func() {
		if h.b.fx.menu != nil {
			entries = h.b.fx.menu.entries
		}
	})
	del := -1
	for i, e := range entries {
		if e.label == "Delete" {
			del = i
		}
	}
	if del < 0 {
		t.Fatalf("context menu: %+v", entries)
	}
	h.browseShot("bookmarks-context-menu.png")
	h.call(func() { h.b.activateEntry(h.b.fx.menu, del) })
	if _, ok := bm.Get(bb.ID); ok {
		t.Error("Delete did not remove the bookmark")
	}
	// overflow chevron menu
	h.call(func() { h.b.fx.bar.gen = 0 })
	h.call(func() {
		p := h.b.painter(nil)
		h.b.layoutBar(p)
		r := h.b.fx.bar.chevron
		h.b.openMenu(h.b.bookmarkEntries(h.b.fx.bar.over), r, false, false)
	})
	h.call(func() { open = h.b.fx.menu != nil && len(h.b.fx.menu.entries) > 3 })
	if !open {
		t.Error("overflow menu")
	}
	h.key("Escape", "", 0)
	h.key("B", "", platform.ModCtrl|platform.ModShift)
	h.call(func() { ch1 = h.b.ch })
	if ch1 != ch0 {
		t.Errorf("bar not hidden: %d", ch1)
	}
}

func TestUIStarEditor(t *testing.T) {
	srv := browsePagesServer(t)
	prof := profile.OpenInMemory()
	bm := prof.Bookmarks()
	work, _ := bm.AddFolder(profile.OtherFolderID, -1, "Work")
	h := startBrowse(t, Config{Profile: prof, Home: srv.URL + "/star"})
	h.waitTitle("Page star")
	h.key("d", "d", platform.ModCtrl)
	var ed *bmEditor
	h.call(func() { ed = h.b.fx.edit })
	if ed == nil || !ed.added {
		t.Fatal("editor not open")
	}
	x, ok := bm.Find(srv.URL + "/star")
	if !ok || x.Title != "Page star" {
		t.Fatalf("not bookmarked: %+v", x)
	}
	h.browseShot("bookmark-editor.png")
	h.key("a", "a", platform.ModCtrl)
	h.typeText("My star")
	// folder picker: pick "Work"
	h.call(func() {
		_, _, fr := h.b.fx.edit.rows()
		h.b.openFolderPicker(h.b.fx.edit, fr)
		for i, e := range h.b.fx.menu.entries {
			if strings.TrimSpace(e.label) == "Work" {
				h.b.activateEntry(h.b.fx.menu, i)
			}
		}
	})
	h.key("Enter", "", 0)
	x, _ = bm.Get(x.ID)
	if x.Title != "My star" || x.Parent != work.ID {
		t.Errorf("edit not saved: %+v", x)
	}
	// the star of a bookmarked page opens "Edit bookmark"; Remove deletes
	var sr geom2
	h.call(func() { r := h.b.starRect(); sr = geom2{int(r.Min.X + r.W()/2), int(r.Min.Y + r.H()/2)} })
	h.clickAt(sr.x, sr.y)
	h.call(func() { ed = h.b.fx.edit })
	if ed == nil || ed.added || ed.title() != "Edit bookmark" {
		t.Fatalf("edit bubble: %+v", ed)
	}
	var lb geom2
	h.call(func() { l, _ := h.b.fx.edit.buttons(); lb = geom2{int(l.Min.X + 10), int(l.Min.Y + 10)} })
	h.clickAt(lb.x, lb.y)
	if _, ok := bm.Find(srv.URL + "/star"); ok {
		t.Error("Remove kept the bookmark")
	}
}

func TestUIReopenClosedTab(t *testing.T) {
	srv := browsePagesServer(t)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/first"})
	h.waitTitle("Page first")
	h.key("t", "t", platform.ModCtrl)
	h.typeURL(srv.URL + "/second")
	h.waitTitle("Page second")
	h.key("w", "w", platform.ModCtrl)
	h.waitTitle("Page first")
	var n int
	h.call(func() { n = len(h.b.tabs) })
	if n != 1 {
		t.Fatalf("%d tabs", n)
	}
	h.key("T", "", platform.ModCtrl|platform.ModShift)
	h.waitTitle("Page second")
	var idx int
	h.call(func() { n, idx = len(h.b.tabs), h.b.active })
	if n != 2 || idx != 1 {
		t.Errorf("reopened: %d tabs, active %d", n, idx)
	}
	h.call(func() { n = len(h.b.fx.closed) })
	if n != 0 {
		t.Errorf("closed list %d", n)
	}
}

func TestUIBackForwardMenu(t *testing.T) {
	srv := browsePagesServer(t)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/one"})
	h.waitTitle("Page one")
	h.typeURL(srv.URL + "/two")
	h.waitTitle("Page two")
	h.typeURL(srv.URL + "/three")
	h.waitTitle("Page three")
	waitUntil(t, "back enabled", func() bool {
		var ok bool
		h.call(func() { ok = h.b.cur().back })
		return ok
	})
	var br geom2
	h.call(func() { r := h.b.buttonRect("back"); br = geom2{int(r.Min.X + 10), int(r.Min.Y + 10)} })
	h.rightClickAt(br.x, br.y)
	var labels []string
	waitUntil(t, "history menu", func() bool {
		h.call(func() {
			labels = labels[:0]
			if h.b.fx.menu != nil {
				for _, e := range h.b.fx.menu.entries {
					labels = append(labels, e.label)
				}
			}
		})
		return len(labels) > 0
	})
	if len(labels) < 4 || labels[0] != "Page two" || labels[1] != "Page one" || labels[len(labels)-1] != "Show full history" {
		t.Fatalf("back menu: %q", labels)
	}
	h.browseShot("back-menu.png")
	h.key("ArrowDown", "", 0)
	h.key("ArrowDown", "", 0)
	h.key("Enter", "", 0)
	h.waitTitle("Page one")
}

func TestUIFindBar(t *testing.T) {
	srv := browsePagesServer(t)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/find"})
	h.waitTitle("Page find")
	h.key("f", "f", platform.ModCtrl)
	var open, focus bool
	h.call(func() { open, focus = h.b.findShown(), h.b.fx.findFocus })
	if !open || !focus {
		t.Fatalf("find bar open %v focus %v", open, focus)
	}
	res := func() (r engineFindResult) {
		h.call(func() {
			if f := h.b.curFind(); f != nil {
				r = engineFindResult{f.res.Active, f.res.Total, f.res.Final, f.countText()}
			}
		})
		return
	}
	h.typeText("alpha")
	waitUntil(t, "4 matches", func() bool { r := res(); return r.final && r.total == 4 && r.active == 1 })
	h.browseShot("find-bar.png")
	h.key("Enter", "", 0)
	waitUntil(t, "next", func() bool { return res().active == 2 })
	h.key("Enter", "", platform.ModShift)
	waitUntil(t, "previous", func() bool { return res().active == 1 })
	h.key("Enter", "", platform.ModShift)
	waitUntil(t, "wrap backwards", func() bool { return res().active == 4 })
	if c := res().count; c != "4/4" {
		t.Errorf("count %q", c)
	}
	// text across an inline element boundary
	h.key("a", "a", platform.ModCtrl)
	h.typeText("gamma")
	waitUntil(t, "gamma", func() bool { r := res(); return r.final && r.total == 1 })
	// no match
	h.typeText("zz")
	waitUntil(t, "no match", func() bool { r := res(); return r.final && r.total == 0 && r.count == "0/0" })
	// typing in the bar never reaches the page; the page click unfocuses it
	h.clickAt(300, 400)
	h.call(func() { focus = h.b.fx.findFocus })
	if focus {
		t.Error("find bar kept the focus after a page click")
	}
	// F3 works without the focus; Escape closes
	h.key("Escape", "", 0)
	h.call(func() { open = h.b.findShown() })
	if open {
		t.Error("Escape did not close the find bar")
	}
	// reopening pre-fills the last search
	h.key("f", "f", platform.ModCtrl)
	var text string
	h.call(func() { text = h.b.curFind().field.text() })
	if text != "gammazz" {
		t.Errorf("prefill %q", text)
	}
}

type engineFindResult struct {
	active, total int
	final         bool
	count         string
}

// F3 with the find bar closed (after Escape) reopens it and moves on from
// the match Escape left selected, as in Chrome (not back to the first
// match in view); Ctrl+F reopens on that same match; Shift+F3 goes back.
func TestUIFindF3AfterEscape(t *testing.T) {
	srv := browsePagesServer(t)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/find"})
	h.waitTitle("Page find")
	res := func() (r engineFindResult) {
		h.call(func() {
			if f := h.b.curFind(); f != nil && f.open {
				r = engineFindResult{f.res.Active, f.res.Total, f.res.Final, f.countText()}
			}
		})
		return
	}
	h.key("f", "f", platform.ModCtrl)
	h.typeText("alpha")
	waitUntil(t, "4 matches", func() bool { r := res(); return r.final && r.total == 4 && r.active == 1 })
	h.key("Enter", "", 0)
	waitUntil(t, "next", func() bool { return res().active == 2 })
	h.key("Escape", "", 0)
	h.key("F3", "", 0)
	waitUntil(t, "F3 after Escape: 3/4", func() bool { r := res(); return r.final && r.total == 4 && r.active == 3 })
	h.key("Escape", "", 0)
	h.key("f", "f", platform.ModCtrl)
	waitUntil(t, "Ctrl+F after Escape keeps 3/4", func() bool { r := res(); return r.final && r.total == 4 && r.active == 3 })
	h.key("Escape", "", 0)
	h.key("F3", "", platform.ModShift)
	waitUntil(t, "Shift+F3 after Escape: 2/4", func() bool { r := res(); return r.final && r.total == 4 && r.active == 2 })
}

// Find, Escape, Enter follows the link the match is in (Chromium focuses
// the active match's focusable ancestor when the find session ends), not
// the button focused before (gov.uk "Menu").
func TestUIFindEscapeEnterFollowsLink(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/dest" {
			fmt.Fprint(w, `<title>Destination</title><p>Destination reached`)
			return
		}
		fmt.Fprint(w, `<title>Start</title><body style="margin:0"><button autofocus>Menu</button>
<p>Some text. <a href="/dest">Benefits</a> and more text.</p>`)
	}))
	t.Cleanup(srv.Close)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/"})
	h.waitTitle("Start")
	h.key("f", "f", platform.ModCtrl)
	h.typeText("Benefits")
	waitUntil(t, "1/1", func() bool {
		ok := false
		h.call(func() { f := h.b.curFind(); ok = f != nil && f.res.Final && f.res.Total == 1 && f.res.Active == 1 })
		return ok
	})
	h.key("Escape", "", 0)
	h.key("Enter", "", 0)
	h.waitTitle("Destination")
}
