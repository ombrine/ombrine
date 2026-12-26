package ui

import (
	"context"
	"fmt"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/engine"
	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// Tab management tests: pinned tabs, groups, context menu, drag and
// middle click, tab search, overflow, hover cards, memory saver, windows,
// session restore of pinned tabs and groups, audio state.

type tabsHarness struct {
	t    *testing.T
	win  *headless.Window
	b    *Browser
	done chan error

	mu   sync.Mutex
	wins []*headless.Window // windows opened by Ctrl+N / move to window

	stopOnce sync.Once
}

// startTabs runs a browser on an 800x600 headless window; multi enables
// extra (headless) windows.
func startTabs(t *testing.T, cfg Config, multi bool) *tabsHarness {
	t.Helper()
	h := &tabsHarness{t: t, win: headless.New(800, 600), done: make(chan error, 1)}
	cfg.Window, cfg.Width, cfg.Height, cfg.Scripting, cfg.Quiet = h.win, 800, 530, true, true
	started := make(chan *Browser, 1)
	go func() {
		h.done <- run(cfg, func(b *Browser) {
			if multi {
				b.app.newWin = func(title string, w, hh int) (platform.Window, error) {
					win := headless.New(800, 600)
					h.mu.Lock()
					h.wins = append(h.wins, win)
					h.mu.Unlock()
					return win, nil
				}
			}
			started <- b
		})
	}()
	h.b = <-started
	t.Cleanup(h.stop)
	return h
}

func (h *tabsHarness) stop() { h.stopOnce.Do(h.stopNow) }

func (h *tabsHarness) stopNow() {
	select {
	case h.b.ui <- func() { h.b.app.quitAll() }:
	case <-h.done:
		return
	case <-time.After(5 * time.Second):
	}
	select {
	case <-h.done:
	case <-time.After(15 * time.Second):
		h.t.Error("browser did not quit")
	}
}

// tabsOnUI runs fn on b's UI goroutine and waits.
func tabsOnUI(t *testing.T, b *Browser, fn func()) {
	t.Helper()
	ch := make(chan struct{})
	select {
	case b.ui <- func() { defer close(ch); fn() }:
	case <-time.After(uiWait):
		t.Fatal("UI not responding")
	}
	select {
	case <-ch:
	case <-time.After(uiWait):
		t.Fatal("UI call timed out")
	}
}

func (h *tabsHarness) on(fn func()) { h.t.Helper(); tabsOnUI(h.t, h.b, fn) }

func (h *tabsHarness) waitFor(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(uiWait)
	for time.Now().Before(deadline) {
		ok := false
		h.on(func() { ok = cond() })
		if ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("timeout waiting for %s", what)
}

func (h *tabsHarness) titles() string {
	var s []string
	h.on(func() {
		for i, t := range h.b.tabs {
			x := tabTitle(t)
			if t.x.pinned {
				x = "*" + x
			}
			if t.x.group != nil {
				x += "@" + t.x.group.title
			}
			if i == h.b.active {
				x = "[" + x + "]"
			}
			s = append(s, x)
		}
	})
	return strings.Join(s, " ")
}

func (h *tabsHarness) key(k, text string, m platform.Mods) {
	h.win.Inject(platform.KeyEvent{Key: k, Text: text, Mods: m, Down: true})
	h.win.Inject(platform.KeyEvent{Key: k, Mods: m})
}

func (h *tabsHarness) mouse(kind platform.MouseKind, x, y int, btn int, buttons int) {
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: kind, Button: btn, Buttons: buttons})
}

// tabCenter returns the device-px centre of tab i.
func (h *tabsHarness) tabCenter(i int) (int, int) {
	var x, y int
	h.on(func() {
		L := h.b.layoutStrip()
		r := L.tabs[i]
		x, y = int((r.Min.X+r.W()/2)*h.b.scale), int((r.Min.Y+r.H()/2)*h.b.scale)
	})
	return x, y
}

func (h *tabsHarness) shot(name string) {
	dir := os.Getenv("UI_SHOT_DIR")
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

// openTabs opens n tabs with pages P<first>.. and waits for their titles.
func (h *tabsHarness) openTabs(srv *httptest.Server, first, n int) {
	for i := first; i < first+n; i++ {
		u := fmt.Sprintf("%s/p/%d", srv.URL, i)
		h.on(func() { h.b.newTab(u) })
	}
	h.waitFor("titles", func() bool {
		for _, t := range h.b.tabs {
			if t.loading || strings.HasPrefix(tabTitle(t), "http") || tabTitle(t) == "New Tab" {
				return false
			}
		}
		return true
	})
}

func tabServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch {
		case strings.HasPrefix(r.URL.Path, "/p/"):
			n := strings.TrimPrefix(r.URL.Path, "/p/")
			fmt.Fprintf(w, `<title>P%s</title><body style="background:#eef">page %s`, n, n)
		case r.URL.Path == "/form":
			w.Write([]byte(`<title>Form</title><body><input type=checkbox id=c name=c><select id=s name=s><option>a<option>b<option>c</select>
<input type=radio name=r value=1 checked><input type=radio name=r value=2><div style="height:6000px">tall</div>`))
		case r.URL.Path == "/text":
			w.Write([]byte(`<title>Text</title><body><input id=t name=t><textarea id=a></textarea>`))
		case r.URL.Path == "/heavy":
			var sb strings.Builder
			sb.WriteString(`<title>Heavy ` + r.URL.RawQuery + `</title><body>`)
			for i := 0; i < 4000; i++ {
				fmt.Fprintf(&sb, `<div class="row r%d" style="padding:2px;border:1px solid #ccc"><span>Item %d</span> <b>lorem ipsum dolor sit amet %d</b><a href="#%d">link</a></div>`, i, i, i*7, i)
			}
			sb.WriteString(`<script>var big=[];for(var i=0;i<20000;i++){big.push({k:"key"+i,v:i})}</script>`)
			w.Write([]byte(sb.String()))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// checkOrder fails if the tab order invariants are broken.
func checkOrder(t *testing.T, b *Browser) {
	t.Helper()
	pinnedDone := false
	seen := map[*tabGroup]bool{}
	var last *tabGroup
	for i, x := range b.tabs {
		if x.x.pinned {
			if pinnedDone {
				t.Fatalf("pinned tab %d after unpinned tabs", i)
			}
			if x.x.group != nil {
				t.Fatalf("pinned tab %d in a group", i)
			}
			continue
		}
		pinnedDone = true
		if g := x.x.group; g != nil && g != last {
			if seen[g] {
				t.Fatalf("group of tab %d not contiguous", i)
			}
			seen[g] = true
		}
		last = x.x.group
	}
	if b.active < 0 || b.active >= len(b.tabs) {
		t.Fatalf("active %d of %d", b.active, len(b.tabs))
	}
}

func TestTabsPinnedAndGroups(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, false)
	h.openTabs(srv, 1, 4)
	if got := h.titles(); got != "P0 P1 P2 P3 [P4]" {
		t.Fatalf("tabs %q", got)
	}
	h.on(func() { h.b.setPinned(h.b.tabs[3], true); checkOrder(t, h.b) })
	if got := h.titles(); got != "*P3 P0 P1 P2 [P4]" {
		t.Fatalf("after pin: %q", got)
	}
	var g *tabGroup
	h.on(func() {
		g = h.b.addToNewGroup(h.b.tabs[1]) // P0
		h.b.closeTabOverlays()             // the group editor opened by the menu path is not open here
		g.title = "work"
		h.b.addToGroup(h.b.tabs[4], g) // P4 joins after P0
		checkOrder(t, h.b)
	})
	if got := h.titles(); got != "*P3 P0@work [P4@work] P1 P2" {
		t.Fatalf("after group: %q", got)
	}
	// dragging P2 between two tabs of the group joins it
	h.on(func() { h.b.moveTab(4, 2); checkOrder(t, h.b) })
	if got := h.titles(); got != "*P3 P0@work P2@work [P4@work] P1" {
		t.Fatalf("after move into group: %q", got)
	}
	// moving the last group tab out to the end leaves the group
	h.on(func() { h.b.moveTab(3, 4); checkOrder(t, h.b) })
	if got := h.titles(); got != "*P3 P0@work P2@work P1 [P4]" {
		t.Fatalf("after move out of group: %q", got)
	}
	// pinned tabs stay left: a pinned tab cannot be moved among the others
	h.on(func() { h.b.moveTab(0, 3); checkOrder(t, h.b) })
	if got := h.titles(); !strings.HasPrefix(got, "*P3 ") {
		t.Fatalf("pinned tab moved: %q", got)
	}
	// collapsing the group of the active tab activates a tab outside it
	h.on(func() { h.b.switchTab(1); h.b.toggleGroupCollapsed(g); checkOrder(t, h.b) })
	h.on(func() {
		if !g.collapsed || h.b.cur().x.group == g {
			t.Errorf("collapse: collapsed=%v active in group=%v", g.collapsed, h.b.cur().x.group == g)
		}
		L := h.b.layoutStrip()
		if !L.tabs[1].Empty() || !L.tabs[2].Empty() || len(L.chips) != 1 {
			t.Errorf("collapsed tabs shown: %v chips %d", L.tabs, len(L.chips))
		}
	})
	h.shot("tabs-group-collapsed.png")
	// activating a tab of a collapsed group (Ctrl+2) expands it
	h.key("2", "2", accelMod())
	h.waitFor("expand", func() bool { return !g.collapsed && h.b.active == 1 })
	// closing a tab left of the active one keeps the active tab
	h.on(func() {
		h.b.switchTab(3)
		want := h.b.cur()
		h.b.closeTab(1)
		if h.b.cur() != want {
			t.Errorf("closing a tab on the left changed the active tab")
		}
		checkOrder(t, h.b)
	})
	// ungroup, unpin
	h.on(func() {
		h.b.ungroup(g)
		h.b.setPinned(h.b.tabs[0], false)
		checkOrder(t, h.b)
		for _, x := range h.b.tabs {
			if x.x.pinned || x.x.group != nil {
				t.Errorf("tab still pinned/grouped")
			}
		}
	})
}

func TestTabsMouseMenuDrag(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, false)
	h.openTabs(srv, 1, 3)
	// left press activates; drag tab 0 to the right of tab 2
	x0, y0 := h.tabCenter(0)
	x2, _ := h.tabCenter(2)
	h.mouse(platform.MouseMove, x0, y0, 0, 0)
	h.mouse(platform.MouseDown, x0, y0, platform.ButtonLeft, platform.ButtonsLeft)
	for x := x0; x <= x2+40; x += 15 {
		h.mouse(platform.MouseMove, x, y0, 0, platform.ButtonsLeft)
	}
	h.waitFor("dragging", func() bool { return h.b.tx.drag != nil })
	h.shot("tabs-drag.png")
	h.mouse(platform.MouseUp, x2+40, y0, platform.ButtonLeft, 0)
	h.waitFor("drag end", func() bool { return h.b.tx.drag == nil })
	if got := h.titles(); got != "P1 P2 [P0] P3" {
		t.Fatalf("after drag: %q", got)
	}
	// middle click closes
	x1, y1 := h.tabCenter(1)
	h.mouse(platform.MouseMove, x1, y1, 0, 0)
	h.mouse(platform.MouseDown, x1, y1, platform.ButtonMiddle, platform.ButtonsMiddle)
	h.mouse(platform.MouseUp, x1, y1, platform.ButtonMiddle, 0)
	h.waitFor("middle close", func() bool { return len(h.b.tabs) == 3 })
	if got := h.titles(); got != "P1 [P0] P3" {
		t.Fatalf("after middle click: %q", got)
	}
	// right click opens the context menu
	x1, y1 = h.tabCenter(0)
	h.mouse(platform.MouseMove, x1, y1, 0, 0)
	h.mouse(platform.MouseDown, x1, y1, platform.ButtonRight, platform.ButtonsRight)
	h.mouse(platform.MouseUp, x1, y1, platform.ButtonRight, 0)
	h.waitFor("menu", func() bool { return h.b.fx.menu != nil })
	h.shot("tabs-context-menu.png")
	var labels []string
	act := map[string]func(){}
	h.on(func() {
		for _, e := range h.b.fx.menu.entries {
			if !e.sep {
				labels = append(labels, e.label)
				act[e.label] = e.act
			}
		}
	})
	for _, want := range []string{"New tab to the right", "Add tab to new group", "Reload", "Duplicate", "Pin", "Mute site",
		"Close", "Close other tabs", "Close tabs to the right", "Reopen closed tab"} {
		if act[want] == nil {
			t.Errorf("menu lacks %q (has %q)", want, labels)
		}
	}
	h.on(func() { h.b.closeMenus(); act["Duplicate"]() })
	h.waitFor("duplicate", func() bool { return len(h.b.tabs) == 4 && h.b.tabs[1].url == h.b.tabs[0].url })
	h.waitFor("duplicate title", func() bool { return tabTitle(h.b.tabs[1]) == "P1" })
	h.on(func() { act["Pin"]() })
	if got := h.titles(); got != "*P1 [P1] P0 P3" {
		t.Fatalf("after pin: %q", got)
	}
	// close tabs to the right of the pinned tab: every unpinned tab
	h.on(func() { act["Close tabs to the right"]() })
	if got := h.titles(); got != "[*P1]" {
		t.Fatalf("after close right: %q", got)
	}
	h.shot("tabs-pinned.png")
}

func TestTabsSearchShortcutsOverflow(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, false)
	h.openTabs(srv, 1, 5)
	h.key("A", "", accelMod()|platform.ModShift)
	h.waitFor("tab search", func() bool { return h.b.tx.search != nil })
	for _, r := range "p3" {
		h.key(string(r), string(r), 0)
	}
	h.waitFor("filter", func() bool { return len(h.b.searchResults()) == 1 })
	h.shot("tabs-search.png")
	h.key("Enter", "", 0)
	h.waitFor("switched", func() bool { return h.b.tx.search == nil && tabTitle(h.b.cur()) == "P3" })
	h.key("1", "1", accelMod())
	h.waitFor("ctrl+1", func() bool { return h.b.active == 0 })
	h.key("9", "9", accelMod())
	h.waitFor("ctrl+9", func() bool { return h.b.active == len(h.b.tabs)-1 })
	if runtime.GOOS == "linux" {
		h.key("1", "1", platform.ModAlt)
		h.waitFor("alt+1", func() bool { return h.b.active == 0 })
		h.key("9", "9", platform.ModAlt)
		h.waitFor("alt+9", func() bool { return h.b.active == len(h.b.tabs)-1 })
	}
	h.key("PageUp", "", platform.ModCtrl|platform.ModShift)
	h.waitFor("move left", func() bool { return h.b.active == len(h.b.tabs)-2 && tabTitle(h.b.cur()) == "P5" })

	// overflow: 30 tabs do not fit 800px at the minimum width
	h.openTabs(srv, 6, 24)
	h.on(func() {
		L := h.b.layoutStrip()
		if !L.overflow || L.tabW != stripMinW {
			t.Fatalf("overflow %v width %v", L.overflow, L.tabW)
		}
		r := L.tabs[h.b.active]
		if r.Min.X < L.area.Min.X-0.5 || r.Max.X > L.area.Max.X+0.5 {
			t.Errorf("active tab %v outside the strip %v", r, L.area)
		}
	})
	h.shot("tabs-overflow.png")
	var before float64
	h.on(func() { before = h.b.tx.scroll })
	h.win.Inject(platform.WheelEvent{X: 300, Y: 10, DY: -200, DeltaMode: platform.DeltaPixel})
	h.waitFor("scrolled", func() bool { return h.b.tx.scroll < before })
	if n := len(h.b.tabs); n != 30 {
		t.Fatalf("%d tabs", n)
	}
}

func TestTabsHoverCard(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, false)
	h.openTabs(srv, 1, 2)
	x, y := h.tabCenter(0)
	h.mouse(platform.MouseMove, x, y, 0, 0)
	h.mouse(platform.MouseMove, x+1, y, 0, 0)
	h.waitFor("hover card", func() bool { return h.b.tx.cardTab != nil && h.b.tx.cardTab == h.b.tabs[0] })
	h.shot("tabs-hovercard.png")
	h.on(func() {
		p := h.b.painter(nil)
		title, host, _ := h.b.cardLines(p, h.b.tabs[0])
		if len(title) == 0 || title[0] != "P0" || !strings.HasPrefix(host, "127.0.0.1") {
			t.Errorf("card %q %q", title, host)
		}
	})
	// leaving the strip hides it
	h.mouse(platform.MouseMove, x, 300, 0, 0)
	h.waitFor("card hidden", func() bool { return h.b.tx.cardTab == nil })
}

// doc runs fn on t's current document.
func doc(t *testing.T, tb *tab, fn func(d *engine.Doc)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !tb.page.Do(ctx, fn) {
		t.Fatal("page.Do failed")
	}
}

func byID(d *engine.Doc, id string) *dom.Node {
	if doc := d.Document(); doc != nil {
		return doc.GetElementByID(id)
	}
	return nil
}

func TestTabsMemorySaver(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/form"}, false)
	h.waitFor("form", func() bool { return tabTitle(h.b.cur()) == "Form" && !h.b.cur().loading })
	var form *tab
	h.on(func() { form = h.b.cur() })
	// change form state and scroll
	doc(t, form, func(d *engine.Doc) {
		byID(d, "c").SetChecked(true)
		byID(d, "s").SetSelectedIndex(2)
	})
	form.page.Eval("window.scrollTo(0, 1500)")
	waitUntil(t, "scrolled", func() bool {
		y := 0.0
		doc(t, form, func(d *engine.Doc) { _, y = d.Scroll() })
		return y > 1000
	})
	h.on(func() { h.b.newTab(srv.URL + "/text") })
	h.waitFor("text", func() bool { return tabTitle(h.b.cur()) == "Text" && !h.b.cur().loading })
	var text *tab
	h.on(func() { text = h.b.cur() })
	doc(t, text, func(d *engine.Doc) { byID(d, "t").SetValue("typed by the user") })
	h.openTabs(srv, 1, 1)
	var audible *tab
	h.on(func() { h.b.newTab(srv.URL + "/p/2"); audible = h.b.cur() })
	h.openTabs(srv, 3, 1) // active: P3

	h.on(func() {
		h.b.setAudible(audible, true)
		if !h.b.discardTab(form) || !h.b.discardTab(text) {
			t.Error("discard not started")
		}
		if h.b.discardTab(audible) {
			t.Error("audible tab discarded")
		}
		if h.b.discardTab(h.b.cur()) {
			t.Error("active tab discarded")
		}
	})
	h.waitFor("discarded", func() bool { return form.x.disc != nil && !text.x.checking })
	h.on(func() {
		if text.x.disc != nil {
			t.Error("tab with typed text discarded")
		}
		if has := tabHasFrame(form); has || tabTitle(form) != "Form" { // (framemem.go)
			t.Errorf("discarded tab: frame kept %v, title %q", has, tabTitle(form))
		}
		if form.x.disc.scrollY < 1000 || len(form.x.disc.controls) != 2 {
			t.Errorf("saved state: scroll %v controls %+v", form.x.disc.scrollY, form.x.disc.controls)
		}
	})
	// hover card of the discarded tab says so
	h.on(func() {
		_, _, state := h.b.cardLines(h.b.painter(nil), form)
		if !strings.Contains(state, "discarded") {
			t.Errorf("card state %q", state)
		}
	})
	h.shot("tabs-discarded.png")
	// activating it reloads and restores the state
	h.on(func() { h.b.switchTab(h.b.tabIndex(form)) })
	h.waitFor("restored", func() bool { return form.x.disc == nil })
	h.on(func() {
		if h.b.tx.toast != "" {
			t.Errorf("notice %q shown for a reactivated tab", h.b.tx.toast) // (no toast each time)
		}
	})
	waitUntil(t, "state restored", func() bool {
		ok := false
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		form.page.Do(ctx, func(d *engine.Doc) {
			c, s := byID(d, "c"), byID(d, "s")
			_, y := d.Scroll()
			ok = c != nil && s != nil && c.Checked() && s.SelectedIndex() == 2 && y > 1000
		})
		return ok
	})

	// the idle timer: every eligible background tab goes
	// (set on the UI goroutine, which reads them)
	h.on(func() { h.b.tx.checkEvery, h.b.tx.discardAfter = time.Millisecond, time.Millisecond })
	h.on(func() { h.b.setAudible(audible, false); audible.x.audibleAt = time.Time{} })
	h.waitFor("idle discards", func() bool {
		n := 0
		for _, x := range h.b.tabs {
			if x.x.disc != nil {
				n++
			}
		}
		return n == len(h.b.tabs)-2 // all but the active tab and the one with typed text
	})
	// disabled in the settings: nothing more is discarded
	h.on(func() { h.b.prof.Prefs().Update(func(p *profile.Prefs) { p.MemorySaver = false }) })
	var p3 *tab
	h.on(func() {
		p3 = h.b.tabs[len(h.b.tabs)-1]
		h.b.switchTab(len(h.b.tabs) - 1) // restores P3; the form tab goes to the background
		h.b.tx.lastCheck = time.Time{}
	})
	time.Sleep(300 * time.Millisecond)
	h.on(func() {
		if p3.x.disc != nil || form.x.disc != nil {
			t.Error("memory saver ran while disabled")
		}
	})
}

func liveHeap() uint64 {
	runtime.GC()
	runtime.GC()
	s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// TestTabsDiscardFreesMemory opens 20 heavy tabs, discards the 19 in the
// background and checks the live heap drops.
func TestTabsDiscardFreesMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy")
	}
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/heavy?0"}, false)
	for i := 1; i < 20; i++ {
		u := fmt.Sprintf("%s/heavy?%d", srv.URL, i)
		h.on(func() { h.b.newTab(u) })
	}
	h.waitFor("20 heavy tabs", func() bool {
		if len(h.b.tabs) != 20 {
			return false
		}
		for _, x := range h.b.tabs {
			if x.loading || !strings.HasPrefix(x.title, "Heavy") {
				return false
			}
		}
		return true
	})
	time.Sleep(500 * time.Millisecond)
	before := liveHeap()
	h.on(func() {
		for _, x := range h.b.tabs {
			if x != h.b.cur() {
				h.b.discardTab(x)
			}
		}
	})
	h.waitFor("19 discarded", func() bool {
		n := 0
		for _, x := range h.b.tabs {
			if x.x.disc != nil {
				n++
			} else if x != h.b.cur() {
				// a busy page can miss the state check's deadline (2 s,
				// under load): try again, as the memory saver would
				h.b.discardTab(x)
			}
		}
		return n == 19
	})
	ok := false
	h.on(func() { ok = h.b.waitPagesClosed(20 * time.Second) })
	if !ok {
		t.Fatal("discarded pages did not shut down")
	}
	// the pages' goroutines, cleanups and timers let go asynchronously
	// (and other tests' leftovers may still be collectable): collect
	// until the heap settles, with a deadline
	after := liveHeap()
	for deadline := time.Now().Add(15 * time.Second); after > before/2 && time.Now().Before(deadline); {
		time.Sleep(200 * time.Millisecond)
		after = liveHeap()
	}
	t.Logf("live heap with 20 heavy tabs: %.1f MB; after discarding 19: %.1f MB (%.0f%% freed)",
		float64(before)/(1<<20), float64(after)/(1<<20), 100*(1-float64(after)/float64(before)))
	if after > before/2 {
		t.Errorf("discarding freed too little: %d -> %d bytes", before, after)
	}
}

func TestTabsWindows(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, true)
	h.openTabs(srv, 1, 2)
	var moved *tab
	h.on(func() { moved = h.b.tabs[1] })
	moved.page.Eval("window.kept = 42")
	h.on(func() { h.b.moveTabToNewWindow(moved) })
	var nb *Browser
	waitUntil(t, "second window", func() bool {
		nb = moved.owner()
		return nb != nil && nb != h.b
	})
	tabsOnUI(t, nb, func() {
		if len(nb.tabs) != 1 || nb.cur() != moved {
			t.Errorf("new window tabs: %d", len(nb.tabs))
		}
	})
	if got := h.titles(); got != "P0 [P2]" {
		t.Errorf("first window after move: %q", got)
	}
	// the page kept its state and its callbacks reach the new window
	moved.page.Eval("document.title = 'moved ' + window.kept")
	waitUntil(t, "title in new window", func() bool {
		s := ""
		tabsOnUI(t, nb, func() { s = tabTitle(nb.cur()) })
		return s == "moved 42"
	})
	h.mu.Lock()
	w2 := h.wins[0]
	h.mu.Unlock()
	waitUntil(t, "window title", func() bool { return strings.HasPrefix(w2.Title(), "moved 42") })
	// Ctrl+N in the first window opens a third window
	h.key("n", "n", accelMod())
	waitUntil(t, "third window", func() bool { return h.b.app.count() == 3 })
	// closing the second window leaves the others running
	w2.Inject(platform.CloseEvent{})
	waitUntil(t, "second window closed", func() bool { return h.b.app.count() == 2 })
	select {
	case <-h.done:
		t.Fatal("Run returned while windows are open")
	default:
	}
}

func TestTabsSessionPinnedGroups(t *testing.T) {
	srv := tabServer(t)
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	prof.Prefs().Update(func(p *profile.Prefs) { p.StartupMode = profile.StartupRestore })
	h := startTabs(t, Config{Home: srv.URL + "/p/0", Profile: prof}, false)
	h.openTabs(srv, 1, 3)
	h.on(func() {
		h.b.setPinned(h.b.tabs[2], true) // P2
		g := h.b.addToNewGroup(h.b.tabs[2])
		g.title, g.color, g.collapsed = "news", 2, false
		h.b.addToGroup(h.b.tabs[3], g)
	})
	want := h.titles()
	h.stop()
	s := prof.LoadSession()
	if len(s.Tabs) != 4 || !s.Tabs[0].Pinned || len(s.Groups) != 1 || s.Groups[0].Title != "news" || s.Groups[0].Color != "red" {
		t.Fatalf("saved session %+v", s)
	}
	prof.Close()
	prof, err = profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()
	h2 := startTabs(t, Config{Profile: prof}, false)
	h2.waitFor("restored", func() bool { return len(h2.b.tabs) == 4 })
	h2.openTabs(srv, 0, 0)
	if got := h2.titles(); got != want {
		t.Errorf("restored %q, want %q", got, want)
	}
	h2.on(func() { checkOrder(t, h2.b) })
}

func TestTabsAudio(t *testing.T) {
	type fakeCfg struct {
		OnAudible func(bool)
		Other     int
	}
	var c fakeCfg
	called := false
	if !setOptionalFunc(&c, "OnAudible", func(on bool) { called = on }) || c.OnAudible == nil {
		t.Fatal("optional func not set")
	}
	c.OnAudible(true)
	if !called {
		t.Fatal("not the given func")
	}
	if setOptionalFunc(&c, "Other", func(bool) {}) || setOptionalFunc(&c, "Missing", func(bool) {}) || setOptionalFunc(c, "OnAudible", func(bool) {}) {
		t.Fatal("set a field it should not")
	}
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, false)
	h.openTabs(srv, 1, 1)
	h.on(func() {
		t0, t1 := h.b.tabs[0], h.b.tabs[1]
		h.b.setAudible(t0, true)
		if !h.b.tabAudioShown(t0) || h.b.tabMuted(t0) {
			t.Error("audible tab: no speaker")
		}
		h.b.toggleTabMute(t0)
		if !h.b.tabMuted(t0) || h.b.tabMuted(t1) {
			t.Error("tab mute")
		}
		h.b.toggleTabMute(t0)
		// site mute covers both tabs (same host)
		h.b.setSiteMuted(t1.siteKey(), true)
	})
	h.waitFor("site muted", func() bool { return h.b.tabMuted(h.b.tabs[0]) && h.b.tabMuted(h.b.tabs[1]) })
	if raw := h.b.prof.Prefs().Extra(mutedSitesKey); !strings.Contains(string(raw), "127.0.0.1") {
		t.Errorf("muted sites not saved: %s", raw)
	}
	h.shot("tabs-audio.png")
	h.on(func() { h.b.toggleTabMute(h.b.tabs[0]) }) // unmutes the site
	h.waitFor("site unmuted", func() bool { return !h.b.tabMuted(h.b.tabs[0]) && !h.b.tabMuted(h.b.tabs[1]) })
}

func TestTabsHoverCardMemory(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, false)
	h.waitFor("loaded with weight", func() bool {
		t0 := h.b.tabs[0]
		return tabTitle(t0) == "P0" && !t0.loading && t0.url != "" && t0.page.MemoryWeight() > 0
	})
	var (
		title      []string
		host, st   string
		mem        string
		gotH, base float64
	)
	h.on(func() {
		t0 := h.b.tabs[0]
		h.b.tx.cardTab = t0
		p := h.b.painter(nil)
		title, host, st = h.b.cardLines(p, t0)
		mem = cardMemory(t0)
		base = 10 + float64(len(title))*cardLineH + 4 + cardLineH + 8
		gotH = h.b.cardRect(p).H()
	})
	if st != "" {
		t.Fatalf("unexpected state %q on normal tab", st)
	}
	if host == "" {
		t.Fatal("expected non-empty host")
	}
	if !strings.HasPrefix(mem, "Memory usage: ") {
		t.Fatalf("cardMemory = %q, want prefix %q", mem, "Memory usage: ")
	}
	wantH := base + cardLineH + 6
	if math.Abs(gotH-wantH) > 0.5 {
		t.Fatalf("hover card height = %v (base without footer = %v), want %v (with memory usage footer)", gotH, base, wantH)
	}
	// Discarded tab must not report its placeholder page's memory weight.
	h.openTabs(srv, 1, 1)
	h.on(func() { h.b.discardTab(h.b.tabs[0]) })
	h.waitFor("discarded", func() bool { return h.b.tabs[0].x.disc != nil })
	var discMem string
	h.on(func() { discMem = cardMemory(h.b.tabs[0]) })
	if discMem != "" {
		t.Fatalf("discarded tab cardMemory = %q, want empty", discMem)
	}
}
