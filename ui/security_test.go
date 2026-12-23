package ui

import (
	"context"
	"fmt"
	"image/color"
	"image/png"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/platform"
	"browser/platform/headless"
)

// Browser-UI integrity tests: address bar, fullscreen notice, dialogs.

type uiHarness struct {
	t       *testing.T
	win     *headless.Window
	b       *Browser
	done    chan error
	stopped bool // the browser has returned (quit may be called again)
}

func startUI(t *testing.T, home string) *uiHarness {
	t.Helper()
	h := &uiHarness{t: t, win: headless.New(800, 600), done: make(chan error, 1)}
	started := make(chan *Browser, 1)
	go func() {
		h.done <- run(Config{Window: h.win, Home: home, Width: 800, Height: 530, Scripting: true, Quiet: true},
			func(b *Browser) { started <- b })
	}()
	h.b = <-started
	t.Cleanup(h.quit)
	return h
}

// call runs fn on the UI goroutine and waits for it.
func (h *uiHarness) call(fn func()) {
	h.t.Helper()
	ch := make(chan struct{})
	select {
	case h.b.ui <- func() { defer close(ch); fn() }:
	case <-time.After(5 * time.Second):
		h.t.Fatal("UI not responding")
	}
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		h.t.Fatal("UI call timed out")
	}
}

func (h *uiHarness) quit() {
	if h.stopped {
		return
	}
	select {
	case h.b.ui <- func() { h.b.quit = true }:
	case <-h.done:
		h.stopped = true
		return
	case <-time.After(5 * time.Second):
	}
	select {
	case <-h.done:
		h.stopped = true
	case <-time.After(10 * time.Second):
		h.t.Error("browser did not quit")
	}
}

func (h *uiHarness) key(k, text string, m platform.Mods) {
	h.win.Inject(platform.KeyEvent{Key: k, Text: text, Mods: m, Down: true})
	h.win.Inject(platform.KeyEvent{Key: k, Mods: m})
}

func (h *uiHarness) typeURL(u string) {
	h.key("l", "l", platform.ModCtrl)
	for _, r := range u {
		h.key(string(r), string(r), 0)
	}
	h.key("Enter", "", 0)
}

func (h *uiHarness) clickAt(x, y int) {
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
}

// shown returns the address-bar text, the active tab's title and its
// committed document URL.
func (h *uiHarness) shown() (addr, title string, t *tab) {
	h.call(func() {
		addr = string(h.b.addr)
		if t = h.b.cur(); t != nil {
			title = t.title
		}
	})
	return
}

func (h *uiHarness) committed(t *tab) string {
	var u string
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	t.page.Do(ctx, func(d *engine.Doc) { u = d.URL() })
	return u
}

func (h *uiHarness) waitTitle(want string) {
	h.t.Helper()
	waitUntil(h.t, "title "+want, func() bool { _, ti, _ := h.shown(); return ti == want })
}

// TestUIAddressBarSpoof: the page cannot replace the document the user
// typed while the address bar shows the typed URL; Stop reverts the bar.
func TestUIAddressBarSpoof(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/evil":
			fmt.Fprint(w, `<title>evil</title><script>
setInterval(function(){ location.href = '/evil' }, 200);
addEventListener('beforeunload', function(){ location.href = '/evil' });</script>`)
		case "/bank":
			time.Sleep(800 * time.Millisecond)
			fmt.Fprint(w, `<title>bank</title>`)
		case "/slow":
			time.Sleep(3 * time.Second)
			fmt.Fprint(w, `<title>slow</title>`)
		}
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/evil")
	h.waitTitle("evil")
	bank := srv.URL + "/bank"
	h.typeURL(bank)
	time.Sleep(500 * time.Millisecond)
	if addr, ti, _ := h.shown(); addr != bank || ti != "evil" {
		t.Errorf("while pending: address %q title %q", addr, ti)
	}
	h.waitTitle("bank")
	time.Sleep(300 * time.Millisecond)
	addr, _, tb := h.shown()
	if c := h.committed(tb); addr != bank || c != bank {
		t.Fatalf("after commit: address %q, document %q", addr, c)
	}
	// Escape (Stop) drops the pending navigation: back to the bank URL
	h.typeURL(srv.URL + "/slow")
	waitUntil(t, "pending slow", func() bool { a, _, _ := h.shown(); return a == srv.URL+"/slow" })
	h.key("Escape", "", 0)
	waitUntil(t, "reverted", func() bool { a, _, _ := h.shown(); return a == bank })
}

// TestUIAddressBarInvariant: after any sequence of navigations, once the
// page is idle the address bar shows the committed document's URL.
func TestUIAddressBarInvariant(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/slow":
			time.Sleep(250 * time.Millisecond)
		case "/redir":
			http.Redirect(w, r, "/landed", http.StatusFound)
			return
		case "/hop":
			fmt.Fprint(w, `<script>setTimeout(function(){ location.replace('/hopped') }, 20)</script>`)
			return
		}
		fmt.Fprintf(w, `<title>%s</title>`, r.URL.Path)
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/start")
	h.waitTitle("/start")
	var tb *tab
	h.call(func() { tb = h.b.cur() })
	r := rand.New(rand.NewSource(3))
	ops := []func(){
		func() { h.call(func() { h.b.navigateInput(tb, srv.URL+"/a") }) },
		func() { h.call(func() { h.b.navigateInput(tb, srv.URL+"/slow") }) },
		func() { h.call(func() { h.b.navigateInput(tb, srv.URL+"/redir") }) },
		func() { h.call(func() { h.b.navigateInput(tb, srv.URL+"/hop") }) },
		func() { h.call(func() { h.b.navigateInput(tb, "javascript:void 0") }) },
		func() { h.call(func() { h.b.navigateInput(tb, "http://[::1") }) },
		func() { h.call(func() { h.b.userAction(tb).Back() }) },
		func() { h.call(func() { h.b.userAction(tb).Forward() }) },
		func() { h.call(func() { h.b.userAction(tb).Reload() }) },
		func() { h.call(func() { h.b.userAction(tb).Stop() }) },
		func() { tb.page.Eval(`location.href = '/p' + Math.floor(Math.random()*5)`) },
		func() { tb.page.Eval(`history.back()`) },
		func() { tb.page.Eval(`history.pushState(null, '', '/push' + Math.floor(Math.random()*5))`) },
		func() { tb.page.Eval(`location.hash = 'h' + Math.floor(Math.random()*5)`) },
		func() { tb.page.Eval(`location.reload()`) },
	}
	for i := 0; i < 40; i++ {
		for j := 0; j < 1+r.Intn(3); j++ {
			ops[r.Intn(len(ops))]()
			time.Sleep(time.Duration(r.Intn(50)) * time.Millisecond)
		}
		var addr, c string
		ok := false
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) && !ok {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			tb.page.WaitIdle(ctx)
			cancel()
			time.Sleep(30 * time.Millisecond)
			c = h.committed(tb)
			addr, _, _ = h.shown()
			ok = addr == displayURL(c)
		}
		if !ok {
			t.Fatalf("round %d: address bar %q, committed document %q", i, addr, c)
		}
	}
}

// TestUIFullscreenNotice: entering fullscreen shows "Press Esc to exit
// full screen" for a few seconds (naming the page's host when a page
// asked); Escape always leaves fullscreen.
func TestUIFullscreenNotice(t *testing.T) {
	old := fsNoticeDuration
	fsNoticeDuration = 600 * time.Millisecond
	t.Cleanup(func() { fsNoticeDuration = old })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<title>fs</title><body style="margin:0;background:rgb(0,200,0)">
<button id=b style="width:200px;height:40px" onclick="document.body.requestFullscreen()">fs</button>`)
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/")
	h.waitTitle("fs")
	h.clickAt(50, int(chromeH)+20)
	var text string
	waitUntil(t, "page fullscreen notice", func() bool {
		ok := false
		h.call(func() { ok = h.b.fullscreen && h.b.fullscreenNoticeShown(); text = h.b.fsNoticeText })
		return ok
	})
	host := strings.TrimPrefix(srv.URL, "http://")
	if text != host+" is now full screen. Press Esc to exit full screen" {
		t.Errorf("notice %q", text)
	}
	// the bubble is drawn at the top centre
	var nx, ny int
	h.call(func() {
		r := h.b.fullscreenNoticeRect(h.b.painter(nil))
		nx, ny = int(r.Min.X+10), int(r.Min.Y+r.H()/2)
	})
	waitUntil(t, "notice drawn", func() bool {
		c := h.win.Image().RGBAAt(nx, ny)
		return c.R < 60 && c.G < 60 && c.B < 60
	})
	waitUntil(t, "notice gone", func() bool { return h.win.Image().RGBAAt(nx, ny) == (color.RGBA{0, 200, 0, 255}) })
	h.key("Escape", "", 0)
	waitUntil(t, "left fullscreen", func() bool { ok := false; h.call(func() { ok = !h.b.fullscreen }); return ok })

	// F11: the notice without a host; Escape leaves fullscreen even with
	// the address bar focused
	h.key("F11", "", 0)
	waitUntil(t, "F11 notice", func() bool {
		ok := false
		h.call(func() { ok = h.b.fullscreen && h.b.fullscreenNoticeShown(); text = h.b.fsNoticeText })
		return ok
	})
	if text != "Press Esc to exit full screen" {
		t.Errorf("F11 notice %q", text)
	}
	h.key("l", "l", platform.ModCtrl)
	h.key("Escape", "", 0)
	waitUntil(t, "Escape with focused address bar", func() bool { ok := false; h.call(func() { ok = !h.b.fullscreen }); return ok })
}

// TestUIJSDialogs: confirm/prompt show a tab-modal dialog and block the
// page until answered; the second dialog offers to suppress further ones;
// closing the tab or navigating ends a dialog.
func TestUIJSDialogs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/d":
			fmt.Fprint(w, `<title>d</title><script>setTimeout(function(){
  var r = 'c:' + confirm('Delete everything?');
  r += '|p:' + prompt('Name?', 'x');
  r += '|c2:' + confirm('Again?');
  r += '|c3:' + confirm('Once more?');
  document.title = r;
}, 100)</script>`)
		case "/loop":
			fmt.Fprint(w, `<title>loop</title><script>setTimeout(function(){ while (true) alert('stuck') }, 50)</script>`)
		default:
			fmt.Fprint(w, `<title>other</title>`)
		}
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/d")
	dlg := func() (d *dialogState) {
		h.call(func() {
			if tb := h.b.cur(); tb != nil {
				d = tb.dialog
			}
		})
		return
	}
	waitUntil(t, "confirm", func() bool { d := dlg(); return d != nil && d.req.Kind == "confirm" })
	d := dlg()
	host := strings.TrimPrefix(srv.URL, "http://")
	if d.title != host+" says" || d.req.Message != "Delete everything?" || d.req.OfferSuppress {
		t.Errorf("dialog %q %+v", d.title, d.req)
	}
	// drawn: the OK button
	var ok, cancel, check [2]int
	h.call(func() {
		l := h.b.dialogLayout(h.b.painter(nil), d)
		ok = [2]int{int(l.ok.Min.X + l.ok.W()/2), int(l.ok.Min.Y + l.ok.H()/2)}
		cancel = [2]int{int(l.cancel.Min.X + l.cancel.W()/2), int(l.cancel.Min.Y + l.cancel.H()/2)}
	})
	waitUntil(t, "OK button drawn", func() bool {
		c := h.win.Image().RGBAAt(ok[0], ok[1]-8)
		return c == (color.RGBA{26, 115, 232, 255})
	})
	if dir := os.Getenv("UI_SHOT_DIR"); dir != "" {
		if f, err := os.Create(filepath.Join(dir, "ui-dialog.png")); err == nil {
			png.Encode(f, h.win.Image())
			f.Close()
		}
	}
	// page input does not reach the page; Enter accepts
	h.clickAt(400, 500)
	h.key("Enter", "", 0)
	waitUntil(t, "prompt", func() bool { d := dlg(); return d != nil && d.req.Kind == "prompt" })
	h.key("Backspace", "", 0)
	for _, r := range "yo" {
		h.key(string(r), string(r), 0)
	}
	h.key("Enter", "", 0)
	waitUntil(t, "confirm 3", func() bool { d := dlg(); return d != nil && d.req.Message == "Again?" })
	d = dlg()
	if dir := os.Getenv("UI_SHOT_DIR"); dir != "" {
		time.Sleep(200 * time.Millisecond)
		if f, err := os.Create(filepath.Join(dir, "ui-dialog-suppress.png")); err == nil {
			png.Encode(f, h.win.Image())
			f.Close()
		}
	}
	if !d.req.OfferSuppress {
		t.Errorf("third dialog does not offer suppression")
	}
	h.call(func() {
		l := h.b.dialogLayout(h.b.painter(nil), d)
		check = [2]int{int(l.check.Min.X + 7), int(l.check.Min.Y + 10)}
		cancel = [2]int{int(l.cancel.Min.X + l.cancel.W()/2), int(l.cancel.Min.Y + l.cancel.H()/2)}
	})
	h.clickAt(check[0], check[1])
	h.clickAt(cancel[0], cancel[1])
	h.waitTitle("c:true|p:yo|c2:false|c3:false")

	// a dialog loop: navigating from the address bar still works
	h.typeURL(srv.URL + "/loop")
	waitUntil(t, "loop dialog", func() bool { d := dlg(); return d != nil && d.req.Message == "stuck" })
	h.typeURL(srv.URL + "/other")
	h.waitTitle("other")

	// closing a tab whose page waits for a dialog
	h.key("t", "t", platform.ModCtrl)
	h.typeURL(srv.URL + "/loop")
	waitUntil(t, "loop dialog 2", func() bool { d := dlg(); return d != nil })
	h.key("w", "w", platform.ModCtrl)
	waitUntil(t, "tab closed", func() bool { n := 0; h.call(func() { n = len(h.b.tabs) }); return n == 1 })
	h.waitTitle("other")
}
