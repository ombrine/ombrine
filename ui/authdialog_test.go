package ui

import (
	"encoding/base64"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/internal/geom"
)

func TestAuthDialogSignIn(t *testing.T) {
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("admin:s3cret"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != want {
			w.Header().Set("WWW-Authenticate", `Basic realm="NAS \"admin\""`)
			w.WriteHeader(401)
			fmt.Fprint(w, `<title>denied</title>`)
			return
		}
		fmt.Fprint(w, `<title>signed in</title>`)
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/admin")
	dlg := func() (d *dialogState) {
		h.call(func() {
			if tb := h.b.cur(); tb != nil {
				d = tb.dialog
			}
		})
		return
	}
	waitUntil(t, "sign-in dialog", func() bool { d := dlg(); return d != nil && d.auth != nil })
	d := dlg()
	if d.auth.req.Origin != srv.URL || d.auth.req.Realm != `NAS "admin"` || d.auth.focus != 0 {
		t.Fatalf("dialog %+v", d.auth.req)
	}
	var origin string
	var realm []string
	h.call(func() {
		l := h.b.authLayout(h.b.painter(nil), d)
		origin, realm = l.origin, l.realm
	})
	if !strings.Contains(origin, strings.TrimPrefix(srv.URL, "http://")) || len(realm) == 0 || !strings.Contains(realm[0], "\u201cNAS \"admin\"\u201d") {
		t.Errorf("layout origin %q realm %q", origin, realm)
	}
	for _, r := range "admin" {
		h.key(string(r), string(r), 0)
	}
	h.key("Tab", "", 0)
	for _, r := range "s3cret" {
		h.key(string(r), string(r), 0)
	}
	time.Sleep(permInputDelay)
	h.key("Enter", "", 0)
	waitUntil(t, "signed in", func() bool { _, title, _ := h.shown(); return title == "signed in" })
}

func TestAuthDialogQueue(t *testing.T) {
	h := startUI(t, "about:blank")
	mk := func(kind string, auth bool) (*dialogState, *[]engine.DialogResult) {
		var got []engine.DialogResult
		d := &dialogState{req: engine.DialogRequest{Kind: kind}, reply: make(chan engine.DialogResult, 1)}
		d.onAnswer = func(r engine.DialogResult) { got = append(got, r) }
		if auth {
			d.auth = &authDlg{result: make(chan engine.AuthResult, 1)}
		}
		return d, &got
	}
	h.call(func() {
		tb := h.b.cur()
		a1, a1got := mk("auth", true)
		a2, _ := mk("auth", true)
		js, jsgot := mk("alert", false)
		h.b.showDialog(tb, a1)
		h.b.showDialog(tb, a2) // waits
		if tb.dialog != a1 || a1.next != a2 {
			t.Fatalf("queue: %p %p", tb.dialog, a1.next)
		}
		h.b.showDialog(tb, js) // a JavaScript dialog goes first
		if tb.dialog != js || js.next != a1 || len(*a1got) != 0 {
			t.Fatalf("preemption: %p", tb.dialog)
		}
		h.b.acceptDialog(tb)
		if len(*jsgot) != 1 || tb.dialog != a1 {
			t.Fatalf("after alert: %p", tb.dialog)
		}
		h.b.dropDialog(tb, a2) // its request went away
		if a1.next != nil {
			t.Fatal("dropped prompt still queued")
		}
		h.b.cancelDialog(tb)
		if tb.dialog != nil || len(*a1got) != 1 || (*a1got)[0].OK {
			t.Fatalf("cancel: %v", *a1got)
		}
		// a storm is cut at maxQueuedDialogs
		first, _ := mk("auth", true)
		h.b.showDialog(tb, first)
		var last *[]engine.DialogResult
		for i := 0; i < maxQueuedDialogs+3; i++ {
			d, got := mk("auth", true)
			h.b.showDialog(tb, d)
			last = got
		}
		if len(*last) != 1 || !(*last)[0].Abort {
			t.Fatalf("storm not cut: %v", *last)
		}
		h.b.cancelDialog(tb)
		for tb.dialog != nil {
			h.b.cancelDialog(tb)
		}
	})
}

// The sign-in prompt is a chrome panel hanging from the address bar, over
// the toolbar edge, so a page cannot draw a look-alike of it; the page
// under it is frozen (like TestPasskeyDialogAnchored).
func TestAuthDialogAnchored(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/secret":
			w.Header().Set("WWW-Authenticate", `Basic realm="files"`)
			w.WriteHeader(401)
		default:
			fmt.Fprint(w, `<title>page</title><body style="background:rgb(255,255,255)"><script>
fetch('/secret').then(function(r) { document.title = 'fetch ' + r.status })
setTimeout(function() { document.body.style.background = 'rgb(255,0,0)' }, 800)
</script>`)
		}
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/")
	dlg := func() (d *dialogState) {
		h.call(func() {
			if tb := h.b.cur(); tb != nil {
				d = tb.dialog
			}
		})
		return
	}
	waitUntil(t, "sign-in dialog", func() bool { d := dlg(); return d != nil && d.auth != nil })
	time.Sleep(100 * time.Millisecond)
	var panel, toolbar, addr geom.Rect
	var origin string
	var ch float64
	h.call(func() {
		var ok bool
		panel, ok = h.b.authPanelRect()
		if !ok {
			t.Fatal("no panel")
		}
		ch = float64(h.b.ch) / h.b.scale
		toolbar = geom.Rect{Min: geom.Pt(0, tabH), Max: geom.Pt(h.b.uiW(), ch)}
		addr = h.b.addressRect()
		origin = h.b.authLayout(h.b.painter(nil), h.b.cur().dialog).origin
	})
	if panel.Intersect(toolbar).Empty() || panel.Min.Y >= ch-4 {
		t.Fatalf("panel %v does not start over the toolbar %v (page boundary %v)", panel, toolbar, ch)
	}
	if panel.Min.Y > addr.Max.Y || panel.Min.X > addr.Min.X+60 {
		t.Fatalf("panel %v not attached to the address bar %v", panel, addr)
	}
	if host := strings.TrimPrefix(srv.URL, "http://"); !strings.Contains(origin, host) {
		t.Fatalf("origin shown %q, want %q", origin, host)
	}
	sample := func(x, y float64) color.RGBA {
		var c color.RGBA
		h.call(func() { c = h.b.buf.RGBAAt(int(x*h.b.scale), int(y*h.b.scale)) })
		return c
	}
	// painted over the chrome: its pixel in the toolbar is the panel's
	px, py := panel.Min.X+panel.W()-30, ch-2
	if got, want := sample(px, py), sample(px, panel.Max.Y-5); got != want {
		t.Errorf("panel pixel over the toolbar %v differs from the panel's %v", got, want)
	}
	if got, bar := sample(px, py), sample(panel.Max.X+30, py); got == bar {
		t.Errorf("panel pixel over the toolbar is the toolbar colour %v", bar)
	}
	// frozen: the page's later repaint does not show
	far := func() color.RGBA { return sample(h.b.uiW()-10, h.b.uiH()-10) }
	before := far()
	time.Sleep(1200 * time.Millisecond)
	if after := far(); after != before {
		t.Errorf("page changed under the prompt: %v -> %v", before, after)
	}
	// a click on the panel's toolbar part does not reach the address bar
	h.clickAt(int(px), int(py))
	var focus bool
	h.call(func() { focus = h.b.addrFocus })
	if focus || dlg() == nil {
		t.Fatal("click went through the panel")
	}
	// keys right after it appeared or moved do not submit it
	h.call(func() { h.b.cur().dialog.auth.shown = time.Time{} })
	h.key("Enter", "", 0)
	h.key("Enter", "", 0)
	if d := dlg(); d == nil || d.auth == nil {
		t.Fatal("Enter submitted the prompt before it was painted")
	}
	h.key("Escape", "", 0)
	waitUntil(t, "fetch 401", func() bool { _, title, _ := h.shown(); return title == "fetch 401" })
	time.Sleep(300 * time.Millisecond)
	if after := far(); after == before {
		t.Error("page still frozen after the prompt closed")
	}
}

// A tab without a window (closing, or between windows) answers at once.
func TestAuthHandlerNoOwner(t *testing.T) {
	b := &Browser{}
	closed := make(chan struct{})
	defer close(closed)
	if res := b.authHandler(&tab{})(engine.AuthRequest{Closed: closed}); res.OK {
		t.Fatal("answered OK")
	}
}
