package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/a11y"
	"browser/download"
	"browser/engine"
	"browser/platform"
	"browser/profile"
)

// imgClipWindow is a test window whose clipboard also takes images
// (imageClipboard).
type imgClipWindow struct {
	*fancyWindow
	imu sync.Mutex
	png []byte
}

func (w *imgClipWindow) WriteClipboardImage(b []byte) error {
	w.imu.Lock()
	w.png = append([]byte(nil), b...)
	w.imu.Unlock()
	return nil
}

func (w *imgClipWindow) clipImage() []byte {
	w.imu.Lock()
	defer w.imu.Unlock()
	return w.png
}

// titleIs compares a window title ("<page title> — Ombrine") with a page
// title.
func titleIs(title, page string) bool {
	return title == page || strings.HasPrefix(title, page+" — ")
}

func ctxTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 50, 30))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	img.SetRGBA(3, 4, color.RGBA{200, 10, 10, 255})
	var pngData bytes.Buffer
	png.Encode(&pngData, img)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/img.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngData.Bytes())
		case "/search":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<title>results: ` + r.URL.Query().Get("q") + `</title>`))
		case "/target":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<title>target page</title>`))
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<title>ctx</title><body style="margin:0;font:16px sans-serif">
<p id=s style="position:absolute;left:20px;top:20px;margin:0">select me please</p>
<a id=l href="/target" style="position:absolute;left:20px;top:80px">a link</a>
<img id=i src="/img.png" width=100 height=60 style="position:absolute;left:20px;top:140px">
<input id=f style="position:absolute;left:20px;top:240px;width:200px;font:16px sans-serif" oninput="document.title='v:'+this.value">
<script>onload=()=>{var r=document.createRange();r.selectNodeContents(document.getElementById('s'));getSelection().removeAllRanges();getSelection().addRange(r);document.title='ready'}</script>`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// openCtxMenu right-clicks at (x, y) and waits for a menu.
func openCtxMenu(t *testing.T, b *Browser, win *fancyWindow, x, y int) []string {
	t.Helper()
	rightClick(win, x, y)
	waitUntil(t, "context menu", func() bool { return len(menuLabels(t, b)) > 0 })
	return menuLabels(t, b)
}

func closeMenu(t *testing.T, b *Browser, win *fancyWindow) {
	t.Helper()
	pressKey(win, "Escape", 0)
	waitUntil(t, "menu closed", func() bool { return len(menuLabels(t, b)) == 0 })
}

func wantLabels(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !hasLabel(got, w) {
			t.Errorf("%s menu lacks %q: %v", what, w, got)
		}
	}
}

func ctxTabURLs(t *testing.T, b *Browser) []string {
	var out []string
	onUI(t, b, func() {
		for _, x := range b.tabs {
			out = append(out, x.url)
		}
	})
	return out
}

// The page context menus offer Chromium's entries for a selection, a
// link, an image, the page and an editable field, and they work.
func TestPageContextMenuChromiumSets(t *testing.T) {
	srv := ctxTestServer(t)
	fw := newFancy(900, 600, 1)
	win := &imgClipWindow{fancyWindow: fw}
	prof := profile.OpenInMemory()
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true,
		SearchURL: srv.URL + "/search?q="})
	waitUntil(t, "page", func() bool { return titleIs(win.Title(), "ready") })
	var ch int
	onUI(t, b, func() { ch = b.ch })
	time.Sleep(150 * time.Millisecond) // the image arrives

	// selected text: Copy, Search <engine> for "…", Print
	labels := openCtxMenu(t, b, fw, 40, ch+28)
	time.Sleep(100 * time.Millisecond)
	saveShot(t, fw, "ctx-selection.png")
	search := "Search 127.0.0.1 for “select me please”"
	wantLabels(t, "selection", labels, "Copy", search, "Print…")
	if hasLabel(labels, "Back") {
		t.Errorf("selection menu has page entries: %v", labels)
	}
	clickMenuEntry(t, b, fw, search)
	waitUntil(t, "search tab", func() bool { return titleIs(win.Title(), "results: select me please") })
	if u := ctxTabURLs(t, b); len(u) != 2 || u[1] != srv.URL+"/search?q=select+me+please" {
		t.Errorf("tabs after search: %v", u)
	}
	onUI(t, b, func() { b.closeTab(1) })
	waitUntil(t, "back on the page", func() bool { return titleIs(win.Title(), "ready") })
	click(fw, 600, ch+400) // clears the selection

	// link
	labels = openCtxMenu(t, b, fw, 30, ch+88)
	time.Sleep(100 * time.Millisecond)
	saveShot(t, fw, "ctx-link.png")
	wantLabels(t, "link", labels, "Open link in new tab", "Open link in new window", "Save link as…", "Copy link address")
	clickMenuEntry(t, b, fw, "Copy link address")
	waitUntil(t, "link copied", func() bool { s, _ := fw.ReadClipboard(); return s == srv.URL+"/target" })

	// image
	labels = openCtxMenu(t, b, fw, 60, ch+170)
	time.Sleep(100 * time.Millisecond)
	saveShot(t, fw, "ctx-image.png")
	wantLabels(t, "image", labels, "Open image in new tab", "Save image as…", "Copy image", "Copy image address")
	clickMenuEntry(t, b, fw, "Copy image")
	waitUntil(t, "image copied", func() bool { return len(win.clipImage()) > 0 })
	if im, err := png.Decode(bytes.NewReader(win.clipImage())); err != nil || im.Bounds().Dx() != 50 || im.Bounds().Dy() != 30 {
		t.Errorf("clipboard image: %v %v", im, err)
	} else if c := color.RGBAModel.Convert(im.At(3, 4)).(color.RGBA); c.R != 200 || c.G != 10 {
		t.Errorf("clipboard image pixel %v", c)
	}

	// page: Back, Forward, Reload, Save as, Print, View page source
	labels = openCtxMenu(t, b, fw, 600, ch+400)
	time.Sleep(100 * time.Millisecond)
	saveShot(t, fw, "ctx-page.png")
	wantLabels(t, "page", labels, "Back", "Forward", "Reload", "Save as…", "Print…", "Save as PDF…", "View page source")
	clickMenuEntry(t, b, fw, "View page source")
	waitUntil(t, "view source", func() bool { return strings.HasPrefix(win.Title(), "view-source:") })
	if u := ctxTabURLs(t, b); len(u) != 2 || u[1] != "view-source:"+srv.URL+"/" {
		t.Errorf("tabs after view source: %v", u)
	}
	time.Sleep(200 * time.Millisecond)
	saveShot(t, fw, "view-source.png")
	onUI(t, b, func() { b.closeTab(1) })
	waitUntil(t, "back on the page", func() bool { return titleIs(win.Title(), "ready") })

	// editable field: Undo / Redo, the edit commands
	click(fw, 40, ch+250)
	for _, r := range "abc" {
		k := string(r)
		fw.Inject(platform.KeyEvent{Key: k, Text: k, Down: true})
		fw.Inject(platform.KeyEvent{Key: k})
	}
	waitUntil(t, "typed", func() bool { return titleIs(win.Title(), "v:abc") })
	labels = openCtxMenu(t, b, fw, 40, ch+250)
	time.Sleep(100 * time.Millisecond)
	saveShot(t, fw, "ctx-field.png")
	wantLabels(t, "field", labels, "Undo", "Redo", "Cut", "Copy", "Paste", "Delete", "Select all")
	clickMenuEntry(t, b, fw, "Undo")
	waitUntil(t, "undone", func() bool { return titleIs(win.Title(), "v:") })
	labels = openCtxMenu(t, b, fw, 40, ch+250)
	var redoOK bool
	onUI(t, b, func() {
		for _, e := range b.fx.menu.entries {
			if e.label == "Redo" {
				redoOK = !e.disabled
			}
		}
	})
	if !redoOK {
		t.Errorf("Redo disabled after Undo: %v", labels)
	}
	closeMenu(t, b, fw)
	quitUI(t, fw, done)
}

// The address bar has Chromium's context menu: Undo, Cut, Copy, Paste,
// "Paste and go" / "Paste and search", Delete, Select all.
func TestAddressBarContextMenu(t *testing.T) {
	srv := ctxTestServer(t)
	win := newFancy(900, 600, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: profile.OpenInMemory(), Scripting: true,
		Quiet: true, SearchURL: srv.URL + "/search?q="})
	waitUntil(t, "page", func() bool { return titleIs(win.Title(), "ready") })
	var ax, ay int
	onUI(t, b, func() {
		r := b.addressRect()
		ax, ay = int((r.Min.X+120)*b.scale), int((r.Min.Y+r.H()/2)*b.scale)
	})
	if err := win.WriteClipboard("go golang"); err != nil {
		t.Fatal(err)
	}
	labels := openCtxMenu(t, b, win, ax, ay)
	time.Sleep(100 * time.Millisecond)
	saveShot(t, win, "omnibox-menu.png")
	want := []string{"Undo", "-", "Cut", "Copy", "Paste", "Paste and search", "Delete", "-", "Select all"}
	if strings.Join(labels, "|") != strings.Join(want, "|") {
		t.Fatalf("address bar menu %v, want %v", labels, want)
	}
	var focused bool
	var sel string
	onUI(t, b, func() {
		focused = b.addrFocus
		sel = string(b.addr[min(b.anchor, b.caret):max(b.anchor, b.caret)])
	})
	if !focused || sel != srv.URL+"/" {
		t.Errorf("right click: focus %v, selection %q", focused, sel)
	}
	// Copy copies the selected address
	clickMenuEntry(t, b, win, "Copy")
	waitUntil(t, "copied", func() bool { s, _ := win.ReadClipboard(); return s == srv.URL+"/" })

	// Paste and go with a URL on the clipboard
	win.WriteClipboard("  " + srv.URL + "/target\n")
	labels = openCtxMenu(t, b, win, ax, ay)
	if !hasLabel(labels, "Paste and go") {
		t.Fatalf("menu with a URL on the clipboard: %v", labels)
	}
	clickMenuEntry(t, b, win, "Paste and go")
	waitUntil(t, "pasted URL", func() bool { return titleIs(win.Title(), "target page") })

	// Paste and search with words
	win.WriteClipboard("go golang")
	openCtxMenu(t, b, win, ax, ay)
	clickMenuEntry(t, b, win, "Paste and search")
	waitUntil(t, "search", func() bool { return titleIs(win.Title(), "results: go golang") })

	// Paste inserts the text; Delete removes the selection
	win.WriteClipboard("hello")
	openCtxMenu(t, b, win, ax, ay)
	clickMenuEntry(t, b, win, "Paste")
	var addr string
	waitUntil(t, "pasted", func() bool { onUI(t, b, func() { addr = string(b.addr) }); return addr == "hello" })
	onUI(t, b, func() { b.anchor, b.caret = 0, 2 })
	openCtxMenu(t, b, win, ax+200, ay) // focused: the selection stays
	clickMenuEntry(t, b, win, "Delete")
	waitUntil(t, "deleted", func() bool { onUI(t, b, func() { addr = string(b.addr) }); return addr == "llo" })
	openCtxMenu(t, b, win, ax+200, ay)
	clickMenuEntry(t, b, win, "Undo")
	waitUntil(t, "undone via menu", func() bool { onUI(t, b, func() { addr = string(b.addr) }); return addr == "hello" })
	// keyboard: the Menu key opens it with the first row focused
	pressKey(win, "ContextMenu", 0)
	waitUntil(t, "menu by key", func() bool { return len(menuLabels(t, b)) > 0 })
	closeMenu(t, b, win)
	quitUI(t, win, done)
}

func TestPasteHelpers(t *testing.T) {
	if got := cleanPaste(" a\tb\r\nc\x00 "); got != "a b  c" {
		t.Errorf("cleanPaste %q", got)
	}
	if got := cleanPaste(strings.Repeat("é", maxAddrPaste)); len(got) > maxAddrPaste {
		t.Errorf("cleanPaste kept %d bytes", len(got))
	}
	for s, goes := range map[string]bool{"https://a.example/x": true, "example.com": true, "two words": false, "golang": false, "foo.bar": true} {
		if pasteGoesTo(s) != goes {
			t.Errorf("pasteGoesTo(%q) = %v", s, !goes)
		}
	}
}

// F7 asks before turning caret browsing on; "Don't ask again" is kept in
// the profile.
func TestCaretBrowsingDontAskAgain(t *testing.T) {
	srv := ctxTestServer(t)
	win := newFancy(900, 600, 1)
	prof := profile.OpenInMemory()
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	waitUntil(t, "page", func() bool { return titleIs(win.Title(), "ready") })
	// a copy of the dialog's fields: the ui goroutine keeps changing
	// the dialog (reading them here raced, race sweep 2026-12-24)
	dialog := func() *dialogState {
		var d *dialogState
		onUI(t, b, func() {
			if cur := b.cur().dialog; cur != nil {
				d = &dialogState{title: cur.title, suppress: cur.suppress}
			}
		})
		return d
	}
	pressKey(win, "F7", 0)
	waitUntil(t, "caret dialog", func() bool { d := dialog(); return d != nil && d.title == caretDialogTitle })
	time.Sleep(100 * time.Millisecond)
	saveShot(t, win, "caret-dialog.png")
	// tick "Don't ask again" with the mouse, then Turn on
	var l dialogLayout
	onUI(t, b, func() { l = b.dialogLayout(b.painter(nil), b.cur().dialog) })
	click(win, int((l.check.Min.X+5)*b.scale), int((l.check.Min.Y+l.check.H()/2)*b.scale))
	waitUntil(t, "checked", func() bool { d := dialog(); return d != nil && d.suppress })
	click(win, int((l.ok.Min.X+10)*b.scale), int((l.ok.Min.Y+10)*b.scale))
	waitUntil(t, "caret on", func() bool {
		var on bool
		onUI(t, b, func() { on = b.a11yp.caret && b.cur().dialog == nil })
		return on
	})
	if !b.caretNoAsk() {
		t.Error("Don't ask again not saved")
	}
	// F7 turns it off at once, and on again without asking
	pressKey(win, "F7", 0)
	waitUntil(t, "caret off", func() bool { var on bool; onUI(t, b, func() { on = b.a11yp.caret }); return !on })
	pressKey(win, "F7", 0)
	waitUntil(t, "caret on again", func() bool { var on bool; onUI(t, b, func() { on = b.a11yp.caret }); return on })
	if dialog() != nil {
		t.Error("asked again")
	}
	quitUI(t, win, done)
}

// F7 while a toolbar button has the keyboard focus still asks, and Enter
// answers the dialog rather than pressing the button.
func TestCaretBrowsingPromptFromChromeFocus(t *testing.T) {
	srv := ctxTestServer(t)
	win := newFancy(900, 600, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: profile.OpenInMemory(), Scripting: true, Quiet: true})
	waitUntil(t, "page", func() bool { return titleIs(win.Title(), "ready") })
	onUI(t, b, func() { b.setChromeFocus("reload") })
	pressKey(win, "F7", 0)
	waitUntil(t, "caret dialog", func() bool {
		var ok bool
		onUI(t, b, func() { ok = b.cur().dialog != nil })
		return ok
	})
	pressKey(win, "Enter", 0)
	waitUntil(t, "caret on", func() bool {
		var on bool
		onUI(t, b, func() { on = b.a11yp.caret && b.cur().dialog == nil })
		return on
	})
	quitUI(t, win, done)
}

// The downloads button is in the Tab order and the accessibility tree.
func TestDownloadsButtonKeyboardAndAX(t *testing.T) {
	srv := downloadsTestServer(t, make(chan struct{}))
	dir := t.TempDir()
	prof := profile.OpenInMemory()
	prof.Prefs().Update(func(p *profile.Prefs) { p.DownloadDir = dir })
	win := newFancy(1000, 640, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Quiet: true})
	waitUntil(t, "title", func() bool { return strings.HasPrefix(win.Title(), "Downloads test") })
	navigateUI(t, b, srv.URL+"/report.zip")
	waitDownload(t, b, "report.zip", func(it download.Item) bool { return it.State == download.StateComplete })
	onUI(t, b, func() { b.closeDownloadsBubble() })
	var items []string
	onUI(t, b, func() { items = b.toolbarItems() })
	if len(items) < 2 || items[len(items)-2] != "downloads" || items[len(items)-1] != "menu" {
		t.Fatalf("toolbar Tab order %v", items)
	}
	// keyboard: focus the button, Enter opens the bubble
	onUI(t, b, func() { b.setChromeFocus("downloads") })
	time.Sleep(100 * time.Millisecond)
	saveShot(t, win, "downloads-button-focus.png")
	pressKey(win, "Enter", 0)
	waitUntil(t, "bubble open", func() bool { _, open := dlItems(t, b); return open })
	// accessibility node
	var n a11y.Node
	var found bool
	onUI(t, b, func() {
		nodes, _ := b.buildChrome()
		for _, x := range nodes {
			if x.ID == axDownloads {
				n, found = x, true
			}
		}
	})
	if !found || n.Role != a11y.RoleButton || !strings.HasPrefix(n.Name, "Downloads") || n.States&a11y.StateFocusable == 0 ||
		n.States&a11y.StateExpanded == 0 || n.HasPopup != "dialog" {
		t.Fatalf("downloads AX node %+v (found %v)", n, found)
	}
	quitUI(t, win, done)
}

// "Show in folder" without a file manager or portal shows the folder in a
// new tab and says so.
func TestShowInFolderFallback(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent/browsergo-test-bus")
	srv := downloadsTestServer(t, make(chan struct{}))
	dir := t.TempDir()
	prof := profile.OpenInMemory()
	prof.Prefs().Update(func(p *profile.Prefs) { p.DownloadDir = dir })
	win := newFancy(1000, 640, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Quiet: true})
	waitUntil(t, "title", func() bool { return strings.HasPrefix(win.Title(), "Downloads test") })
	navigateUI(t, b, srv.URL+"/report.zip")
	it := waitDownload(t, b, "report.zip", func(it download.Item) bool { return it.State == download.StateComplete })
	waitUntil(t, "bubble open", func() bool { _, open := dlItems(t, b); return open })
	clickAction(t, b, win, "dl:"+itoaUI(int(it.ID))+":show")
	waitUntil(t, "folder tab", func() bool { return strings.HasPrefix(win.Title(), "Index of") })
	var toast string
	onUI(t, b, func() { toast = b.tx.toast })
	if !strings.Contains(toast, "No file manager") {
		t.Errorf("toast %q", toast)
	}
	u := ctxTabURLs(t, b)
	if want := (&url.URL{Scheme: "file", Path: canonicalDir(t, dir)}).String(); len(u) != 2 || !strings.HasPrefix(u[1], want) {
		t.Errorf("tabs %v, want a tab at %s", u, want)
	}
	time.Sleep(200 * time.Millisecond)
	saveShot(t, win, "show-in-folder-fallback.png")
	quitUI(t, win, done)
}

// "Open link in new window" opens a window whose tab loads the link.
func TestOpenLinkInNewWindow(t *testing.T) {
	srv := ctxTestServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/"}, true)
	h.waitFor("page", func() bool { c := h.b.cur(); return c != nil && c.title == "ready" })
	var can bool
	h.on(func() { can = h.b.canOpenWindows() })
	if !can {
		t.Fatal("cannot open windows")
	}
	h.on(func() {
		h.b.openLinkInNewWindow(engine.NewTabRequest{URL: srv.URL + "/target", Initiator: srv.URL + "/"})
	})
	var nb *Browser
	h.waitFor("second window", func() bool {
		for _, w := range h.b.app.windows() {
			if w != h.b {
				nb = w
			}
		}
		return nb != nil
	})
	deadline := time.Now().Add(10 * time.Second)
	var title string
	for time.Now().Before(deadline) {
		tabsOnUI(t, nb, func() {
			if c := nb.cur(); c != nil {
				title = c.title
			}
		})
		if title == "target page" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if title != "target page" {
		t.Fatalf("new window tab title %q", title)
	}
	var n int
	h.on(func() { n = len(h.b.tabs) })
	if n != 1 {
		t.Errorf("the first window has %d tabs", n)
	}

	// "Open link in private window": a private window loads it
	var offered bool
	h.on(func() { offered = h.b.canOpenPrivateLink(srv.URL + "/target") })
	if !offered {
		t.Fatal("private window not offered")
	}
	h.on(func() { h.b.openLinkInPrivateWindow(srv.URL + "/target") })
	var pw *Browser
	h.waitFor("private window", func() bool {
		for _, w := range h.b.app.windows() {
			if w != h.b && w != nb {
				pw = w
			}
		}
		return pw != nil
	})
	var priv bool
	title = ""
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && title != "target page"; {
		tabsOnUI(t, pw, func() {
			priv = pw.privateWindow()
			if c := pw.cur(); c != nil {
				title = c.title
			}
		})
		time.Sleep(20 * time.Millisecond)
	}
	if !priv || title != "target page" {
		t.Fatalf("private window: private %v, title %q", priv, title)
	}
	tabsOnUI(t, pw, func() { offered = pw.canOpenPrivateLink(srv.URL + "/target") })
	if offered {
		t.Error("private window offers another private window")
	}
}

// saveDialogField waits for the save dialog and returns its path field.
func saveDialogField(t *testing.T, b *Browser) string {
	t.Helper()
	var field string
	waitUntil(t, "save dialog", func() bool {
		onUI(t, b, func() {
			if d := b.dl.save; d != nil {
				field = string(d.field)
			}
		})
		return field != ""
	})
	return field
}

// "Save image as…", "Save link as…" and "Save as…" always open the save
// dialog (even with "Ask where to save" off), default to ~/Downloads when
// xdg-user-dirs points the download folder at $HOME, and name an image
// after its real type.
func TestContextMenuSaveAsAsks(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("xdg-user-dirs")
	}
	home := t.TempDir()
	cfg := filepath.Join(home, ".config")
	os.MkdirAll(cfg, 0o755)
	os.WriteFile(filepath.Join(cfg, "user-dirs.dirs"), []byte(`XDG_DOWNLOAD_DIR="$HOME/"`+"\n"), 0o644)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", cfg)
	img := image.NewRGBA(image.Rect(0, 0, 40, 40))
	var pngData bytes.Buffer
	png.Encode(&pngData, img)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/photo.jpg": // a CDN serving another format at a .jpg URL
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngData.Bytes())
		case "/file.txt":
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte("text"))
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<title>save</title><body style="margin:0">
<a id=l href="/file.txt" style="position:absolute;left:20px;top:20px">a link</a>
<img src="/photo.jpg" width=100 height=60 style="position:absolute;left:20px;top:80px">`))
		}
	}))
	t.Cleanup(srv.Close)
	fw := newFancy(900, 600, 1)
	prof := profile.OpenInMemory()
	b, done := startMenuUI(t, Config{Window: fw, Home: srv.URL + "/", Profile: prof, Quiet: true})
	waitUntil(t, "page", func() bool { return titleIs(fw.Title(), "save") })
	var ch int
	onUI(t, b, func() { ch = b.ch })
	time.Sleep(150 * time.Millisecond)
	dl := filepath.Join(home, "Downloads")

	openCtxMenu(t, b, fw, 50, ch+110)
	clickMenuEntry(t, b, fw, "Save image as…")
	if f := saveDialogField(t, b); f != filepath.Join(dl, "photo.png") {
		t.Errorf("image save field %q", f)
	}
	time.Sleep(150 * time.Millisecond)
	saveShot(t, fw, "save-image-as.png")
	pressKey(fw, "Enter", 0)
	waitDownload(t, b, "photo.png", func(it download.Item) bool { return it.State == download.StateComplete })
	if _, err := os.Stat(filepath.Join(dl, "photo.png")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "photo.png")); err == nil {
		t.Error("saved loose in $HOME")
	}
	onUI(t, b, func() { b.closeDownloadsBubble() })

	openCtxMenu(t, b, fw, 30, ch+28)
	clickMenuEntry(t, b, fw, "Save link as…")
	if f := saveDialogField(t, b); f != filepath.Join(dl, "file.txt") {
		t.Errorf("link save field %q", f)
	}
	pressKey(fw, "Escape", 0)
	waitUntil(t, "dialog closed", func() bool {
		var open bool
		onUI(t, b, func() { open = b.dl.save != nil })
		return !open
	})

	openCtxMenu(t, b, fw, 600, ch+400)
	clickMenuEntry(t, b, fw, "Save as…")
	if f := saveDialogField(t, b); f != filepath.Join(dl, "save.html") {
		t.Errorf("page save field %q", f)
	}
	pressKey(fw, "Escape", 0)
	quitUI(t, fw, done)
}
