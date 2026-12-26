package ui

import (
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

// kbdHarness runs a Browser on a headless window.
type kbdHarness struct {
	t    *testing.T
	b    *Browser
	win  *headless.Window
	done chan error
}

func newKbdHarness(t *testing.T, home string) *kbdHarness {
	t.Helper()
	h := &kbdHarness{t: t, win: headless.New(900, 600), done: make(chan error, 1)}
	got := make(chan *Browser, 1)
	go func() {
		h.done <- run(Config{Window: h.win, Home: home, Width: 900, Height: 530, Quiet: true}, func(b *Browser) { got <- b })
	}()
	select {
	case h.b = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("browser did not start")
	}
	t.Cleanup(h.close)
	return h
}

func (h *kbdHarness) close() {
	h.win.Inject(platform.CloseEvent{})
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		h.t.Error("browser did not exit")
	}
}

// onUI runs fn on the ui goroutine and waits for it.
func (h *kbdHarness) onUI(fn func(b *Browser)) {
	h.t.Helper()
	done := make(chan struct{})
	h.b.postUser(func() { fn(h.b); close(done) })
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		h.t.Fatal("ui goroutine did not run the function")
	}
}

func (h *kbdHarness) key(k string, m platform.Mods) {
	text := ""
	if len(k) == 1 && m&(platform.ModCtrl|platform.ModAlt) == 0 {
		text = k
	}
	code := ""
	if k == " " {
		code = "Space"
	}
	h.win.Inject(platform.KeyEvent{Key: k, Code: code, Text: text, Mods: m, Down: true})
	h.win.Inject(platform.KeyEvent{Key: k, Code: code, Mods: m})
}

func (h *kbdHarness) focused() string {
	var f string
	h.onUI(func(b *Browser) { f = b.focusedItem() })
	return f
}

// expect waits (briefly) until the focused item is want, and returns
// the focused item: key events reach the ui goroutine asynchronously.
func (h *kbdHarness) expect(want string) string {
	h.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		f := h.focused()
		if f == want || time.Now().After(deadline) {
			return f
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (h *kbdHarness) waitFor(what string, cond func(b *Browser) bool) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		ok := false
		h.onUI(func(b *Browser) { ok = cond(b) })
		if ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("timed out waiting for %s", what)
}

func (h *kbdHarness) shot(name string) {
	dir := os.Getenv("BROWSER_UI_SHOT_DIR")
	if dir == "" {
		return
	}
	h.onUI(func(b *Browser) { b.dirtyCh = true; b.render() })
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		h.t.Log(err)
		return
	}
	defer f.Close()
	png.Encode(f, h.win.Image())
}

func kbdPagesServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Page ` + strings.TrimPrefix(r.URL.Path, "/") + `</title><body><a href="/two">link</a> <input>`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestChromeKeyboardNavigation(t *testing.T) {
	srv := kbdPagesServer(t)
	h := newKbdHarness(t, srv.URL+"/one")
	h.waitFor("first page", func(b *Browser) bool { return b.cur() != nil && b.cur().title == "Page one" && !b.cur().loading })
	h.onUI(func(b *Browser) { b.setChromeFocus("") })

	// F6 cycles address bar <-> page
	h.key("F6", 0)
	if f := h.expect("addr"); f != "addr" {
		t.Fatalf("F6 from page: focus %q, want addr", f)
	}
	h.key("F6", 0)
	if f := h.expect(""); f != "" {
		t.Fatalf("F6 from address bar: focus %q, want the page", f)
	}
	h.key("F6", platform.ModShift)
	if f := h.expect("addr"); f != "addr" {
		t.Fatalf("Shift+F6: focus %q, want addr", f)
	}
	// an infobar is a pane of its own, after the toolbar (Chromium's order)
	h.onUI(func(b *Browser) { b.showSessionBar(sessionBarOffer, profile.SessionState{}, nil) })
	for _, want := range []string{"sessbarbtn", "", "addr"} {
		h.key("F6", 0)
		if f := h.expect(want); f != want {
			t.Fatalf("F6 with the session bar: focus %q, want %q", f, want)
		}
	}
	h.onUI(func(b *Browser) { b.hideSessionBar() })

	// Alt+Shift+T: first enabled toolbar button (back/forward disabled)
	h.key("T", platform.ModAlt|platform.ModShift)
	if f := h.expect("reload"); f != "reload" {
		t.Fatalf("Alt+Shift+T: focus %q, want reload (back/forward disabled)", f)
	}
	h.shot("focus-reload.png")
	var items []string
	h.onUI(func(b *Browser) { items = b.toolbarItems() })
	if items[0] != "reload" || items[len(items)-1] != "menu" {
		t.Fatalf("toolbar items %v", items)
	}
	// Tab walks the toolbar, then enters the page
	for i := 1; i < len(items); i++ {
		h.key("Tab", 0)
		if f := h.expect(items[i]); f != items[i] {
			t.Fatalf("Tab %d: focus %q, want %q (items %v)", i, f, items[i], items)
		}
	}
	h.key("Tab", 0)
	if f := h.expect(""); f != "" {
		t.Fatalf("Tab from the last chrome item: focus %q, want the page", f)
	}
	// Shift+Tab from the first toolbar item: the tab strip
	h.key("T", platform.ModAlt|platform.ModShift)
	h.key("Tab", platform.ModShift)
	if f := h.expect("tab0"); f != "tab0" {
		t.Fatalf("Shift+Tab from the toolbar: focus %q, want tab0", f)
	}
	h.shot("focus-tab.png")
	// arrows in the tab strip: tab0 -> newtab -> tabsearch -> (wrap) tab0
	for _, want := range []string{"newtab", "tabsearch", "tab0", "newtab"} {
		h.key("ArrowRight", 0)
		if f := h.expect(want); f != want {
			t.Fatalf("ArrowRight in tab strip: %q, want %q", f, want)
		}
	}
	// Enter on the new-tab button opens a tab and focuses the address bar
	h.key("Enter", 0)
	h.waitFor("second tab", func(b *Browser) bool { return len(b.tabs) == 2 && b.addrFocus })
	// Enter/Space on a tab selects it
	h.key("Escape", 0) // address bar -> page
	h.key("T", platform.ModAlt|platform.ModShift)
	h.key("Tab", platform.ModShift) // the active tab (tab1)
	if f := h.expect("tab1"); f != "tab1" {
		t.Fatalf("tab strip stop: %q, want tab1", f)
	}
	h.key("ArrowLeft", 0)
	h.key(" ", 0)
	h.waitFor("tab0 selected", func(b *Browser) bool { return b.active == 0 })
	// arrows in the toolbar; Escape returns to the page
	h.key("T", platform.ModAlt|platform.ModShift)
	h.key("ArrowLeft", 0) // wraps to the menu button
	if f := h.expect("menu"); f != "menu" {
		t.Fatalf("ArrowLeft wrap in toolbar: %q", f)
	}
	h.key("Home", 0)
	if f := h.expect("reload"); f != "reload" {
		t.Fatalf("Home in toolbar: %q", f)
	}
	// ArrowRight walks over the address bar to the buttons right of it
	for i := 0; i < 12; i++ {
		h.key("ArrowRight", 0)
		time.Sleep(20 * time.Millisecond)
		if f := h.focused(); f == "addr" || f == "" {
			t.Fatalf("ArrowRight %d in toolbar: focus %q (trapped in the address bar)", i, f)
		} else if f == "menu" {
			break
		}
	}
	if f := h.expect("menu"); f != "menu" {
		t.Fatalf("ArrowRight across the toolbar ended on %q, want menu", f)
	}
	h.key("Escape", 0)
	if f := h.expect(""); f != "" {
		t.Fatalf("Escape: focus %q, want the page", f)
	}
	// a mouse press drops the keyboard focus ring
	h.key("T", platform.ModAlt|platform.ModShift)
	h.win.Inject(platform.MouseEvent{Kind: platform.MouseDown, X: 450, Y: 400, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	h.win.Inject(platform.MouseEvent{Kind: platform.MouseUp, X: 450, Y: 400, Button: platform.ButtonLeft})
	if f := h.expect(""); f != "" {
		t.Fatalf("after a click: focus %q", f)
	}
}

func TestChromeKeyboardSkipsDisabled(t *testing.T) {
	srv := kbdPagesServer(t)
	h := newKbdHarness(t, srv.URL+"/one")
	h.waitFor("first page", func(b *Browser) bool { return b.cur() != nil && b.cur().title == "Page one" && !b.cur().loading })
	h.onUI(func(b *Browser) { b.cur().page.Navigate(srv.URL + "/two") })
	h.waitFor("back enabled", func(b *Browser) bool { return b.cur().back && b.cur().title == "Page two" })
	h.key("T", platform.ModAlt|platform.ModShift)
	if f := h.expect("back"); f != "back" {
		t.Fatalf("Alt+Shift+T with history: %q, want back", f)
	}
	h.key("ArrowRight", 0)
	if f := h.expect("reload"); f != "reload" {
		t.Fatalf("forward is disabled and must be skipped: %q", f)
	}
	// Enter on back goes back
	h.key("ArrowLeft", 0)
	h.key("Enter", 0)
	h.waitFor("went back", func(b *Browser) bool { return b.cur().title == "Page one" })
	// back is now disabled: the focus moves on instead of staying on it
	h.waitFor("back disabled", func(b *Browser) bool { return !b.cur().back })
	h.key("Tab", 0)
	if f := h.expect("reload"); f != "reload" {
		t.Fatalf("focus after back became disabled: %q", f)
	}
}

func TestChromeKeyboardBookmarksBar(t *testing.T) {
	srv := kbdPagesServer(t)
	h := newKbdHarness(t, srv.URL+"/one")
	h.waitFor("first page", func(b *Browser) bool { return b.cur() != nil && b.cur().title == "Page one" && !b.cur().loading })
	h.onUI(func(b *Browser) {
		bm := b.bookmarks()
		bm.AddIn(profile.BarFolderID, -1, srv.URL+"/a", "Page A")
		bm.AddIn(profile.BarFolderID, -1, srv.URL+"/b", "Page B")
		b.setBarShown(true)
		b.setChromeFocus("")
	})
	// F6: address bar -> bookmarks bar -> page -> address bar
	for _, want := range []string{"addr", "bm0", "", "addr"} {
		h.key("F6", 0)
		if f := h.expect(want); f != want {
			t.Fatalf("F6: focus %q, want %q", f, want)
		}
	}
	h.key("F6", platform.ModShift)
	if f := h.expect(""); f != "" {
		t.Fatalf("Shift+F6 from the address bar: %q, want the page", f)
	}
	h.key("F6", platform.ModShift)
	if f := h.expect("bm0"); f != "bm0" {
		t.Fatalf("Shift+F6 from the page: %q, want bm0", f)
	}
	h.key("ArrowRight", 0)
	if f := h.expect("bm1"); f != "bm1" {
		t.Fatalf("ArrowRight in the bookmarks bar: %q", f)
	}
	h.shot("focus-bookmark.png")
	// the bar is the last Tab stop before the page
	h.key("Tab", platform.ModShift)
	if f := h.expect("menu"); f != "menu" {
		t.Fatalf("Shift+Tab from the bookmarks bar: %q, want menu", f)
	}
	h.key("Tab", 0)
	h.key("Enter", 0) // opens Page A
	h.waitFor("bookmark opened", func(b *Browser) bool { return b.cur().title == "Page a" })
}

func TestFindBarInPaneCycle(t *testing.T) {
	srv := kbdPagesServer(t)
	h := newKbdHarness(t, srv.URL+"/one")
	h.waitFor("first page", func(b *Browser) bool { return b.cur() != nil && b.cur().title == "Page one" && !b.cur().loading })

	// Open find bar: focus starts in find bar.
	h.key("f", accelMod())
	h.waitFor("find bar focused", func(b *Browser) bool { return b.findShown() && b.fx.findFocus })

	// F6 cycles: findbar -> addr -> page -> findbar.
	h.key("F6", 0)
	h.waitFor("F6 findbar -> addr", func(b *Browser) bool { return !b.fx.findFocus && b.addrFocus })
	h.key("F6", 0)
	h.waitFor("F6 addr -> page", func(b *Browser) bool { return !b.fx.findFocus && !b.addrFocus && b.focusedItem() == "" })
	h.key("F6", 0)
	h.waitFor("F6 page -> findbar", func(b *Browser) bool { return b.fx.findFocus && !b.addrFocus })

	// Shift+F6 cycles backwards: findbar -> page -> addr -> findbar.
	h.key("F6", platform.ModShift)
	h.waitFor("Shift+F6 findbar -> page", func(b *Browser) bool { return !b.fx.findFocus && !b.addrFocus && b.focusedItem() == "" })
	h.key("F6", platform.ModShift)
	h.waitFor("Shift+F6 page -> addr", func(b *Browser) bool { return !b.fx.findFocus && b.addrFocus })
	h.key("F6", platform.ModShift)
	h.waitFor("Shift+F6 addr -> findbar", func(b *Browser) bool { return b.fx.findFocus && !b.addrFocus })

	// Closing the find bar removes it from the F6 cycle.
	h.key("Escape", 0)
	h.waitFor("find bar closed", func(b *Browser) bool { return !b.findShown() && !b.fx.findFocus })
	h.key("F6", 0)
	if f := h.expect("addr"); f != "addr" {
		t.Fatalf("F6 after close: %q, want addr", f)
	}
	h.key("F6", 0)
	if f := h.expect(""); f != "" {
		t.Fatalf("F6 to page after close: %q, want page", f)
	}
	h.key("F6", 0)
	if f := h.expect("addr"); f != "addr" {
		t.Fatalf("F6 wrap after close: %q, want addr", f)
	}
}
