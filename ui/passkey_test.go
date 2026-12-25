package ui

import (
	"context"
	"fmt"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/internal/geom"
	"browser/profile"
	"browser/profile/vault"
)

const pkTestPage = `<!doctype html><title>ready</title><body style="margin:0;background:#fff">
<p>passkey test</p><script>
function b(s){return Uint8Array.from(s,function(c){return c.charCodeAt(0)})}
window.reg=function(){navigator.credentials.create({publicKey:{rp:{name:"Example"},user:{id:b("u1"),name:"alice@example.com",displayName:"Alice"},
  challenge:b("c"),pubKeyCredParams:[{type:"public-key",alg:-7}]}}).then(function(c){document.title="created "+c.response.getPublicKeyAlgorithm()},function(e){document.title="create "+e.name})};
window.auth=function(){navigator.credentials.get({publicKey:{challenge:b("g")}}).then(function(c){document.title="got "+String.fromCharCode.apply(null,new Uint8Array(c.response.userHandle))},function(e){document.title="get "+e.name})};
</script>`

func pkShot(t *testing.T, h *uiHarness, name string) {
	dir := os.Getenv("UI_SHOT_DIR")
	if dir == "" {
		return
	}
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Log(err)
		return
	}
	defer f.Close()
	png.Encode(f, h.win.Image())
}

func pkStart(t *testing.T, v *vault.Vault) (*uiHarness, string) {
	old := testVault
	testVault = func(*profile.Profile) *vault.Vault { return v }
	t.Cleanup(func() { testVault = old })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, pkTestPage)
	}))
	t.Cleanup(srv.Close)
	u := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) + "/"
	h := startUIWith(t, Config{Home: u, Profile: profile.OpenInMemory()})
	h.waitTitle("ready")
	return h, u
}

func (h *uiHarness) pkDialog() (d *pkDlg) {
	h.call(func() {
		if tb := h.b.cur(); tb != nil && tb.dialog != nil {
			d = tb.dialog.pk
		}
	})
	return
}

// pkDialog0 is pkDialog on the UI goroutine.
func (h *uiHarness) pkDialog0() *pkDlg {
	if tb := h.b.cur(); tb != nil && tb.dialog != nil {
		return tb.dialog.pk
	}
	return nil
}

func (h *uiHarness) eval(js string) {
	_, _, tb := h.shown()
	tb.page.Eval(js)
}

// TestPasskeyDialogCreateAndSignIn: a create prompt that ignores an early
// Enter, then the sign-in prompt with the account list.
func TestPasskeyDialogCreateAndSignIn(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	h, _ := pkStart(t, v)
	h.eval("reg()")
	waitUntil(t, "create prompt", func() bool { d := h.pkDialog(); return d != nil && d.req.Kind == engine.PasskeyCreate })
	if d := h.pkDialog(); d.req.RPID != "localhost" || d.req.UserName != "alice@example.com" {
		t.Fatalf("request %+v", d.req)
	}
	h.key("Enter", "", 0) // too early: ignored
	time.Sleep(50 * time.Millisecond)
	if h.pkDialog() == nil {
		t.Fatal("early Enter confirmed the prompt")
	}
	time.Sleep(permInputDelay)
	pkShot(t, h, "passkey-create.png")
	h.key("Enter", "", 0)
	h.waitTitle("created -7")
	if v.PasskeyCount() != 1 {
		t.Fatal("passkey not stored")
	}
	h.eval("auth()")
	waitUntil(t, "sign-in prompt", func() bool { d := h.pkDialog(); return d != nil && d.req.Kind == engine.PasskeyGet })
	if d := h.pkDialog(); len(d.req.Accounts) != 1 || !strings.Contains(d.req.Accounts[0].Name, "alice") {
		t.Fatalf("accounts %+v", d.req.Accounts)
	}
	time.Sleep(permInputDelay)
	pkShot(t, h, "passkey-signin.png")
	h.key("Enter", "", 0)
	h.waitTitle("got u1")

	// Escape cancels: NotAllowedError
	h.eval("auth()")
	waitUntil(t, "prompt", func() bool { return h.pkDialog() != nil })
	h.key("Escape", "", 0)
	h.waitTitle("get NotAllowedError")
}

// TestPasskeyDialogPrimaryPassword: user verification with a wrong then
// the right primary password.
func TestPasskeyDialogPrimaryPassword(t *testing.T) {
	v := vault.Open(t.TempDir(), vault.Options{Iterations: 100000})
	if err := v.SetPrimaryPassword("", "hunter22"); err != nil {
		t.Fatal(err)
	}
	h, _ := pkStart(t, v)
	h.eval("reg()")
	waitUntil(t, "create prompt", func() bool { d := h.pkDialog(); return d != nil && d.req.Password })
	time.Sleep(permInputDelay)
	h.key("x", "x", 0)
	h.key("Enter", "", 0)
	waitUntil(t, "wrong password message", func() bool { d := h.pkDialog(); return d != nil && d.failed != "" })
	waitUntil(t, "prompt painted", func() bool {
		var shown bool
		h.call(func() {
			if d := h.pkDialog0(); d != nil {
				shown = !d.shown.IsZero()
			}
		})
		return shown
	})
	time.Sleep(permInputDelay + 100*time.Millisecond)
	for _, r := range "hunter22" {
		h.key(string(r), string(r), 0)
	}
	pkShot(t, h, "passkey-password.png")
	h.key("Enter", "", 0)
	h.waitTitle("created -7")
	if h.pkDialog() != nil {
		t.Fatal("dialog left open")
	}
}

// TestPasskeyDialogWithdrawn: the page navigates away; the prompt closes.
func TestPasskeyDialogWithdrawn(t *testing.T) {
	h, u := pkStart(t, vault.OpenMemory(vault.Options{}))
	h.eval("auth()")
	waitUntil(t, "notice", func() bool { d := h.pkDialog(); return d != nil && d.req.Kind == engine.PasskeyNotice })
	pkShot(t, h, "passkey-notice.png")
	h.eval(`location.href="` + u + `?2"`)
	waitUntil(t, "prompt closed", func() bool { return h.pkDialog() == nil })
}

// TestPasskeyDialogAnchored: the prompt is a chrome panel hanging from
// the address bar, over the toolbar where no page content can draw; it
// shows the origin; the page under it is dimmed and frozen; clicks on its
// toolbar part do not reach the toolbar.
func TestPasskeyDialogAnchored(t *testing.T) {
	h, u := pkStart(t, vault.OpenMemory(vault.Options{}))
	h.eval("reg()")
	waitUntil(t, "create prompt", func() bool { return h.pkDialog() != nil })
	time.Sleep(100 * time.Millisecond)
	var panel, toolbar, addr geom.Rect
	var site string
	var ch float64
	h.call(func() {
		var ok bool
		panel, ok = h.b.pkPanelRect()
		if !ok {
			t.Fatal("no panel")
		}
		ch = float64(h.b.ch) / h.b.scale
		toolbar = geom.Rect{Min: geom.Pt(0, tabH), Max: geom.Pt(h.b.uiW(), ch)}
		addr = h.b.addressRect()
		site = h.b.pkLayout(h.b.painter(nil), h.b.cur().dialog).site
	})
	if panel.Intersect(toolbar).Empty() || panel.Min.Y >= ch-4 {
		t.Fatalf("panel %v does not start over the toolbar %v (page boundary %v)", panel, toolbar, ch)
	}
	if panel.Min.Y > addr.Max.Y || panel.Min.X > addr.Min.X+60 {
		t.Fatalf("panel %v not attached to the address bar %v", panel, addr)
	}
	if want := strings.TrimPrefix(strings.TrimSuffix(u, "/"), "http://"); site != "http://"+want && site != want {
		t.Fatalf("origin shown %q, want %q", site, want)
	}
	// the panel is painted over the chrome: a pixel of it inside the
	// toolbar is the panel colour, not the toolbar's
	sample := func(x, y float64) color.RGBA {
		var c color.RGBA
		h.call(func() {
			c = h.b.buf.RGBAAt(int(x*h.b.scale), int(y*h.b.scale))
		})
		return c
	}
	px, py := panel.Min.X+panel.W()-30, ch-2
	if got, want := sample(px, py), sample(px, panel.Max.Y-5); got != want {
		t.Errorf("panel pixel over the toolbar %v differs from the panel's %v", got, want)
	}
	if got, bar := sample(px, py), sample(panel.Max.X+30, py); got == bar {
		t.Errorf("panel pixel over the toolbar is the toolbar colour %v", bar)
	}
	pkShot(t, h, "passkey-anchored.png")
	// frozen: a page repaint does not show
	far := func() color.RGBA { return sample(h.b.uiW()-10, h.b.uiH()-10) }
	before := far()
	h.eval(`document.body.style.background="rgb(255,0,0)"`)
	time.Sleep(400 * time.Millisecond)
	if after := far(); after != before {
		t.Errorf("page changed under the prompt: %v -> %v", before, after)
	}
	// a click on the panel's toolbar part does not focus the address bar
	h.clickAt(int(px), int(py))
	var focus bool
	h.call(func() { focus = h.b.addrFocus })
	if focus || h.pkDialog() == nil {
		t.Fatal("click went through the panel")
	}
	h.key("Escape", "", 0)
	h.waitTitle("create NotAllowedError")
	time.Sleep(200 * time.Millisecond)
	if after := far(); after == before {
		t.Error("page still frozen after the prompt closed")
	}
}

// TestVaultUnlockPromptAnchored: unlocking from about:passwords asks for
// the primary password in the chrome panel over the toolbar edge (never in
// the page); the right password unlocks and the page says so.
func TestVaultUnlockPromptAnchored(t *testing.T) {
	v := vault.Open(t.TempDir(), vault.Options{Iterations: 100000})
	if err := v.SetPrimaryPassword("", "hunter22"); err != nil {
		t.Fatal(err)
	}
	v.Lock()
	old := testVault
	testVault = func(*profile.Profile) *vault.Vault { return v }
	t.Cleanup(func() { testVault = old })
	h := startUIWith(t, Config{Home: "about:passwords", Profile: profile.OpenInMemory()})
	h.waitTitle("Passwords")
	// click the page's Unlock button (a user gesture on the internal page)
	_, _, tb := h.shown()
	var x, y int
	var ch int
	h.call(func() { ch = h.b.ch })
	waitUntil(t, "unlock button", func() bool {
		ok := false
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tb.page.Do(ctx, func(d *engine.Doc) {
			all, _ := d.Document().QuerySelectorAll(`input[type=submit]`)
			for _, n := range all {
				if n.GetAttr("value") == "Unlock…" {
					if bb, found := d.Layout().BorderBox(n); found {
						sx, sy := d.Scroll()
						x, y = int(bb.Min.X+bb.W()/2-sx), int(bb.Min.Y+bb.H()/2-sy)+ch
						ok = true
					}
				}
			}
		})
		return ok
	})
	time.Sleep(permInputDelay + 50*time.Millisecond)
	h.clickAt(x, y)
	waitUntil(t, "primary password prompt", func() bool { d := h.pkDialog(); return d != nil && d.req.Kind == engine.PasskeyPrimary })
	var panel geom.Rect
	var chf float64
	h.call(func() {
		panel, _ = h.b.pkPanelRect()
		chf = float64(h.b.ch) / h.b.scale
	})
	toolbar := geom.Rect{Min: geom.Pt(0, tabH), Max: geom.Pt(800, chf)}
	if panel.Intersect(toolbar).Empty() || panel.Min.Y >= chf-4 {
		t.Fatalf("unlock panel %v not over the toolbar (page boundary %v)", panel, chf)
	}
	if d := h.pkDialog(); d.req.Title != "Unlock saved passwords" || !d.req.Password {
		t.Fatalf("prompt %+v", d.req)
	}
	time.Sleep(permInputDelay)
	for _, r := range "hunter22" {
		h.key(string(r), string(r), 0)
	}
	time.Sleep(50 * time.Millisecond)
	pkShot(t, h, "vault-unlock-prompt.png")
	h.key("Enter", "", 0)
	waitUntil(t, "unlocked", func() bool { st, _ := v.State(); return st == vault.StateOpen })
	waitUntil(t, "page result", func() bool {
		var s string
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tb.page.Do(ctx, func(d *engine.Doc) {
			if b := d.Document().Body(); b != nil {
				s = b.TextContent()
			}
		})
		return strings.Contains(s, "Saved passwords unlocked")
	})
	pkShot(t, h, "vault-unlocked-page.png")
}

// TestPasswordBubbleOverToolbar: the save bubble hangs from the key icon
// and starts over the toolbar edge, above the page boundary.
func TestPasswordBubbleOverToolbar(t *testing.T) {
	srv := loginServer(t)
	v := vault.OpenMemory(vault.Options{})
	useVault(t, v)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/login"})
	h.waitTitle("Sign in")
	h.signIn("neo", "red-pill-42")
	h.waitTitle("Welcome")
	waitUntil(t, "save bubble", func() bool { return h.bubble() != nil })
	var r, kr geom.Rect
	var chf float64
	h.call(func() {
		r = h.b.pw.bubble.rect
		kr = h.b.pwKeyRect()
		chf = float64(h.b.ch) / h.b.scale
	})
	if r.Min.Y >= chf || r.Min.Y <= kr.Max.Y || r.Intersect(geom.Rect{Min: geom.Pt(0, tabH), Max: geom.Pt(2000, chf)}).Empty() {
		t.Fatalf("bubble %v does not start over the toolbar (key %v, page boundary %v)", r, kr, chf)
	}
	time.Sleep(100 * time.Millisecond)
	if dir := os.Getenv("UI_SHOT_DIR"); dir != "" {
		f, err := os.Create(filepath.Join(dir, "password-bubble-anchored.png"))
		if err == nil {
			png.Encode(f, h.win.Image())
			f.Close()
		}
	}
}

// TestNeonPasskeyPromptNotReplacedByPageDialog: S1, a page's alert()
// or prompt() while the passkey prompt is open waits behind it; it never
// aborts or replaces the browser's prompt.
func TestNeonPasskeyPromptNotReplacedByPageDialog(t *testing.T) {
	h, _ := pkStart(t, vault.OpenMemory(vault.Options{}))
	h.eval("reg()")
	waitUntil(t, "create prompt", func() bool { return h.pkDialog() != nil })
	first := h.pkDialog()
	h.eval(`prompt("Enter your primary password")`)
	waitUntil(t, "page prompt queued", func() bool {
		var queued bool
		h.call(func() {
			if d := h.b.cur().dialog; d != nil && d.next != nil && d.next.req.Kind == "prompt" {
				queued = true
			}
		})
		return queued
	})
	if h.pkDialog() != first {
		t.Fatal("the page's prompt replaced the passkey prompt")
	}
	time.Sleep(permInputDelay)
	h.key("Enter", "", 0) // the passkey prompt
	waitUntil(t, "page prompt shown", func() bool {
		var kind string
		h.call(func() {
			if d := h.b.cur().dialog; d != nil {
				kind = d.req.Kind
			}
		})
		return kind == "prompt"
	})
	h.key("Escape", "", 0)
	h.waitTitle("created -7")
}
