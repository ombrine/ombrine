package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/profile"
	"browser/profile/vault"
)

// Password manager UI: save bubble after a sign-in, Never for this site,
// key icon and the saved-passwords bubble, the no-keyring setup prompt.

func loginServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/login":
			fmt.Fprint(w, `<title>Sign in</title><body style="margin:0"><form action="/next" method="post">
<input id=u name=u autocomplete=username style="display:block;box-sizing:border-box;width:300px;height:30px;margin:0">
<input id=p name=p type=password autocomplete=current-password style="display:block;box-sizing:border-box;width:300px;height:30px;margin:0">
<button>Sign in</button></form>`)
		default:
			fmt.Fprint(w, `<title>Welcome</title><p>signed in</p>`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func useVault(t *testing.T, v *vault.Vault) {
	old := testVault
	testVault = func(*profile.Profile) *vault.Vault { return v }
	t.Cleanup(func() { testVault = old })
}

// signIn types a login into loginServer's form and submits it.
func (h *bh) signIn(user, pw string) {
	var ch int
	h.call(func() { ch = h.b.ch })
	h.clickAt(60, ch+15)
	h.typeText(user)
	h.key("Escape", "", 0) // a suggestion dropdown would cover the next field
	h.clickAt(60, ch+45)
	h.typeText(pw)
	h.key("Escape", "", 0)
	h.key("Enter", "", 0)
}

func (h *bh) bubble() *pwBubble {
	var bb *pwBubble
	h.call(func() { bb = h.b.pw.bubble })
	return bb
}

// bubbleIs reports whether a bubble of kind k is open, read on the UI
// goroutine (the loop changes an open bubble's kind in place).
func (h *bh) bubbleIs(k pwBubbleKind) bool {
	ok := false
	h.call(func() { ok = h.b.pw.bubble != nil && h.b.pw.bubble.kind == k })
	return ok
}

// ageBubble makes the open bubble take input at once, as if it had been
// shown pwInputDelay ago (earlier presses are ignored).
func (h *bh) ageBubble() {
	h.call(func() {
		if bb := h.b.pw.bubble; bb != nil {
			bb.shown = bb.shown.Add(-pwInputDelay)
		}
	})
}

func (h *bh) clickBubbleButton(right bool) {
	h.ageBubble()
	var p geom2
	h.call(func() {
		l, r := h.b.pw.bubble.buttons()
		if right {
			l = r
		}
		p = geom2{int(l.Min.X + l.W()/2), int(l.Min.Y + l.H()/2)}
	})
	h.clickAt(p.x, p.y)
}

func TestUIPasswordSaveBubble(t *testing.T) {
	srv := loginServer(t)
	v := vault.OpenMemory(vault.Options{})
	useVault(t, v)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/login"})
	h.waitTitle("Sign in")
	h.signIn("neo", "red-pill-42")
	h.waitTitle("Welcome")
	waitUntil(t, "save bubble", func() bool { return h.bubbleIs(pwBubbleOffer) })
	bb := h.bubble()
	if bb.title() != "Save password?" || bb.user.text() != "neo" || bb.offer.Password != "red-pill-42" {
		t.Fatalf("bubble %q %q %+v", bb.title(), bb.user.text(), bb.offer)
	}
	var keyShown bool
	h.call(func() { keyShown = h.b.pwKeyShown() })
	if !keyShown {
		t.Error("no key icon with a pending offer")
	}
	h.browseShot("password-save-bubble.png")
	// the password is masked until the eye is clicked
	var ep geom2
	h.call(func() { r := h.b.pw.bubble.eyeRect(); ep = geom2{int(r.Min.X + r.W()/2), int(r.Min.Y + r.H()/2)} })
	if bb.reveal {
		t.Error("password shown before the eye was clicked")
	}
	h.ageBubble()
	h.clickAt(ep.x, ep.y)
	if bb := h.bubble(); bb == nil || !bb.reveal {
		t.Error("eye did not reveal")
	}
	h.browseShot("password-save-bubble-revealed.png")
	// correct the username, then Save
	h.key("Backspace", "", 0)
	h.typeText("o")
	h.clickBubbleButton(true)
	waitUntil(t, "bubble closed after Save", func() bool { return h.bubble() == nil }) // (saved in the background)
	l := v.Logins()
	if len(l) != 1 || l[0].Username != "neo" || l[0].Password != "red-pill-42" {
		t.Fatalf("saved %+v", l)
	}
	// back on the sign-in page: the key icon opens the saved logins
	h.typeURL(srv.URL + "/login")
	h.waitTitle("Sign in")
	waitUntil(t, "key icon", func() bool { var s bool; h.call(func() { s = h.b.pwKeyShown() }); return s })
	var kp geom2
	h.call(func() { r := h.b.pwKeyRect(); kp = geom2{int(r.Min.X + r.W()/2), int(r.Min.Y + r.H()/2)} })
	h.clickAt(kp.x, kp.y)
	bb = h.bubble()
	if bb == nil || bb.kind != pwBubbleManage || len(bb.users) != 1 || bb.users[0] != "neo" {
		t.Fatalf("manage bubble %+v", bb)
	}
	h.browseShot("password-key-bubble.png")
	h.key("Escape", "", 0)
	if h.bubble() != nil {
		t.Error("Escape kept the bubble")
	}
	// the engine's suggestion dropdown under the username field
	var ch int
	h.call(func() { ch = h.b.ch })
	h.clickAt(60, ch+15)
	h.browseShot("autofill-dropdown.png")
	h.key("Escape", "", 0)
	// about:passwords lists the login with the password masked
	h.key("t", "t", accelMod())
	h.typeURL("about:passwords")
	waitUntil(t, "passwords page", func() bool { _, ti := h.shown(); return ti == "Passwords" })
	h.browseShot("about-passwords.png")
	h.key("w", "w", accelMod())
	// a different password for neo: Update
	h.signIn("neo", "blue-pill-7")
	h.waitTitle("Welcome")
	waitUntil(t, "update bubble", func() bool { bb := h.bubble(); return bb != nil && bb.offer.Update })
	if got := h.bubble().title(); got != "Update password?" {
		t.Errorf("title %q", got)
	}
	h.browseShot("password-update-bubble.png")
	h.clickBubbleButton(true)
	waitUntil(t, "update", func() bool { l := v.Logins(); return len(l) == 1 && l[0].Password == "blue-pill-7" })
}

func TestUIPasswordNever(t *testing.T) {
	srv := loginServer(t)
	v := vault.OpenMemory(vault.Options{})
	useVault(t, v)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/login"})
	h.waitTitle("Sign in")
	h.signIn("trinity", "never-save-1")
	h.waitTitle("Welcome")
	waitUntil(t, "save bubble", func() bool { return h.bubble() != nil })
	h.clickBubbleButton(false) // Never
	origin, _ := vault.NormalizeOrigin(srv.URL)
	waitUntil(t, "never", func() bool { return v.IsNever(origin) })
	if !v.IsNever(origin) || v.Count() != 0 {
		t.Fatalf("never: %v count %d", v.IsNever(origin), v.Count())
	}
	h.typeURL(srv.URL + "/login")
	h.waitTitle("Sign in")
	h.signIn("trinity", "never-save-2")
	h.waitTitle("Welcome")
	h.call(func() {})
	if bb := h.bubble(); bb != nil {
		t.Errorf("offered on a Never site: %+v", bb.offer)
	}
}

func TestUIPasswordSetupWithoutKeyring(t *testing.T) {
	srv := loginServer(t)
	v := vault.Open(t.TempDir(), vault.Options{}) // no keyring, no file
	useVault(t, v)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/login"})
	h.waitTitle("Sign in")
	h.signIn("morpheus", "setup-pw-9")
	h.waitTitle("Welcome")
	waitUntil(t, "save bubble", func() bool { return h.bubble() != nil })
	h.clickBubbleButton(true) // Save
	waitUntil(t, "setup bubble", func() bool { return h.bubbleIs(pwBubbleSetup) })
	bb := h.bubble()
	if bb == nil || bb.kind != pwBubbleSetup {
		t.Fatalf("setup bubble %+v", bb)
	}
	if !v.HasPending() {
		t.Error("login not kept pending")
	}
	h.browseShot("password-setup-bubble.png")
	// the primary password is set right in the bubble
	h.typeText("short")
	h.key("Tab", "", 0)
	h.typeText("short")
	h.ageBubble()
	h.key("Enter", "", 0)
	if bb := h.bubble(); bb == nil || !strings.Contains(bb.errMsg, "at least") {
		t.Fatalf("short password accepted: %+v", bb)
	}
	h.call(func() { h.b.pw.bubble.setupFields() })
	h.typeText("correct-horse-1")
	h.key("Tab", "", 0)
	h.typeText("correct-horse-2")
	h.ageBubble() // the error line moved the buttons: the delay restarted
	h.key("Enter", "", 0)
	if bb := h.bubble(); bb == nil || !strings.Contains(bb.errMsg, "match") {
		t.Fatalf("mismatch accepted: %+v", bb)
	}
	h.call(func() { h.b.pw.bubble.pw2.clear(); h.b.pw.bubble.field = 1 })
	h.typeText("correct-horse-1")
	h.ageBubble()
	h.key("Enter", "", 0)
	waitUntil(t, "primary password set", func() bool { st, _ := v.State(); return st == vault.StateOpen && v.Mode() == vault.ModePrimary })
	if l := v.Logins(); len(l) != 1 || l[0].Username != "morpheus" || l[0].Password != "setup-pw-9" {
		t.Fatalf("pending login not saved: %+v", l)
	}
	waitUntil(t, "bubble closed", func() bool { return h.bubble() == nil })
}

// Without a keyring, a login saved before setup is kept in memory (and
// offered for filling) when the user closes the setup bubble; the key
// icon brings the setup back, and storing without encryption needs a
// second, explicit confirmation.
func TestUIPasswordSetupLaterPlaintextConsent(t *testing.T) {
	srv := loginServer(t)
	v := vault.Open(t.TempDir(), vault.Options{})
	useVault(t, v)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/login"})
	h.waitTitle("Sign in")
	h.signIn("tank", "consent-pw-3")
	h.waitTitle("Welcome")
	waitUntil(t, "save bubble", func() bool { return h.bubble() != nil })
	h.clickBubbleButton(true) // Save
	waitUntil(t, "setup bubble", func() bool { return h.bubbleIs(pwBubbleSetup) })
	h.key("Escape", "", 0) // not now
	if h.bubble() != nil || !v.HasPending() {
		t.Fatalf("bubble=%v pending=%v", h.bubble() != nil, v.HasPending())
	}
	origin, _ := vault.NormalizeOrigin(srv.URL)
	if m := v.Matches(origin); len(m) != 1 || m[0].Username != "tank" {
		t.Errorf("pending login not offered: %+v", m)
	}
	h.typeURL(srv.URL + "/login")
	h.waitTitle("Sign in")
	waitUntil(t, "key icon", func() bool { var s bool; h.call(func() { s = h.b.pwKeyShown() }); return s })
	var kp geom2
	h.call(func() { r := h.b.pwKeyRect(); kp = geom2{int(r.Min.X + r.W()/2), int(r.Min.Y + r.H()/2)} })
	h.clickAt(kp.x, kp.y)
	if bb := h.bubble(); bb == nil || bb.kind != pwBubbleSetup {
		t.Fatalf("key icon: %+v", bb)
	}
	h.clickBubbleButton(false) // No password…
	if bb := h.bubble(); bb == nil || bb.kind != pwBubbleConsent {
		t.Fatalf("consent step: %+v", bb)
	}
	if v.Mode() == vault.ModePlain {
		t.Fatal("plaintext chosen without confirmation")
	}
	h.browseShot("password-consent-bubble.png")
	h.clickBubbleButton(true) // Don't encrypt
	waitUntil(t, "plaintext storage", func() bool { return v.Mode() == vault.ModePlain && v.Count() == 1 })
}

func TestUIPrivateWindowHasNoVault(t *testing.T) {
	prof := profile.OpenInMemory()
	h := startBrowse(t, Config{Profile: prof})
	var v *vault.Vault
	var cfgVault bool
	h.call(func() {
		v = h.b.vault()
		var cfg engine.Config
		h.b.pwConfigure(h.b.cur(), &cfg)
		cfgVault = cfg.Vault != nil || cfg.OnPasswordOffer != nil
	})
	if v != nil || cfgVault {
		t.Error("private profile got a vault")
	}
}

// AF-4: a bubble the browser opens by itself does not take the keyboard.
// The page fires the offer after the first typed character of the
// password: the rest of the password and the Enter still go to the page,
// and the saved login is untouched.
func TestUIPasswordBubbleDoesNotStealKeys(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<title>Sign in</title><body style="margin:0"><form onsubmit="return false">
<input id=u name=u autocomplete=username style="display:block;box-sizing:border-box;width:300px;height:30px;margin:0">
<input id=p name=p type=password autocomplete=current-password style="display:block;box-sizing:border-box;width:300px;height:30px;margin:0">
</form><script>var done=0;p.addEventListener("input",()=>{ if(!done){done=1;setTimeout(()=>history.pushState({},"","/app"),0)} });
p.addEventListener("keydown",e=>{ if(e.key==="Enter") document.title="enter:"+p.value })</script>`)
	}))
	t.Cleanup(srv.Close)
	v := vault.OpenMemory(vault.Options{})
	origin, _ := vault.NormalizeOrigin(srv.URL)
	if err := v.SaveLogin(origin, "neo", "old-saved-password", false); err != nil {
		t.Fatal(err)
	}
	useVault(t, v)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/login"})
	h.waitTitle("Sign in")
	var ch int
	h.call(func() { ch = h.b.ch })
	h.clickAt(60, ch+15)
	h.typeText("neo")
	h.key("Escape", "", 0)
	h.clickAt(60, ch+45)
	h.key("Escape", "", 0)
	h.typeText("h")
	waitUntil(t, "bubble", func() bool { return h.bubble() != nil })
	h.ageBubble() // even long after it appeared
	h.typeText("unter2-secret")
	if bb := h.bubble(); bb == nil || bb.user.text() != "neo" || bb.focused {
		t.Fatalf("bubble took keys: %+v", bb)
	}
	h.key("Enter", "", 0)
	h.waitTitle("enter:hunter2-secret")
	if l := v.Logins(); len(l) != 1 || l[0].Username != "neo" || l[0].Password != "old-saved-password" {
		t.Errorf("vault changed without the user touching the bubble: %+v", l)
	}
	// clicking into the bubble gives it the keyboard
	var ur geom2
	h.call(func() { r, _ := h.b.pw.bubble.rows(); ur = geom2{int(r.Min.X + 20), int(r.Min.Y + r.H()/2)} })
	h.clickAt(ur.x, ur.y)
	h.typeText("x")
	if bb := h.bubble(); bb == nil || !bb.focused || bb.user.text() == "neo" {
		t.Errorf("click did not focus the bubble: %+v", bb)
	}
}

// AF-4: presses on the bubble within pwInputDelay of it appearing (the
// second click of a double click that fired the offer) are ignored.
func TestUIPasswordBubbleClickDelay(t *testing.T) {
	srv := loginServer(t)
	v := vault.OpenMemory(vault.Options{})
	useVault(t, v)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/login"})
	h.waitTitle("Sign in")
	h.signIn("neo", "red-pill-42")
	h.waitTitle("Welcome")
	waitUntil(t, "save bubble", func() bool { return h.bubble() != nil })
	var p geom2
	h.call(func() {
		bb := h.b.pw.bubble
		bb.shown = time.Now() // just appeared
		_, r := bb.buttons()
		p = geom2{int(r.Min.X + r.W()/2), int(r.Min.Y + r.H()/2)}
	})
	h.clickAt(p.x, p.y)
	if h.bubble() == nil || v.Count() != 0 {
		t.Fatalf("early click accepted: bubble=%v count=%d", h.bubble() != nil, v.Count())
	}
	h.call(func() { h.b.pw.bubble.focused = true; h.b.pw.bubble.shown = time.Now() })
	h.key("Enter", "", 0)
	if v.Count() != 0 {
		t.Fatal("early Enter accepted")
	}
	h.clickBubbleButton(true)
	waitUntil(t, "saved after the delay", func() bool { return v.Count() == 1 })
}

// AF-7: the offer bubble shows the end of a long host (its registrable
// domain), not its beginning.
func TestUIPasswordBubbleHostElision(t *testing.T) {
	h := startBrowse(t, Config{Profile: profile.OpenInMemory()})
	host := "accounts.example.com.signin.session-0000000000000000000000000000.evil-example.net"
	var long, short, plain string
	h.call(func() {
		p := h.b.painter(nil)
		long = pwForLine(p, "https://"+host, pwW-32)
		short = pwForLine(p, "https://example.com", pwW-32)
		plain = pwForLine(p, "http://example.com:8080", pwW-32)
		if p.measure(long) > pwW-32 {
			t.Errorf("line too wide: %q", long)
		}
	})
	if !strings.HasSuffix(long, "evil-example.net") || !strings.HasPrefix(long, "for …") {
		t.Errorf("long host shown as %q", long)
	}
	if short != "for example.com" || !strings.HasPrefix(plain, "for http://") {
		t.Errorf("short %q, http %q", short, plain)
	}
}

// slowKeyring is an OS keyring that takes a while (an unlock prompt).
type slowKeyring struct{ d time.Duration }

func (k slowKeyring) Name() string { return "slow" }
func (k slowKeyring) Protect(id string, key []byte) ([]byte, error) {
	time.Sleep(k.d)
	return append([]byte(nil), key...), nil
}
func (k slowKeyring) Unprotect(id string, blob []byte) ([]byte, error) {
	time.Sleep(k.d)
	return append([]byte(nil), blob...), nil
}

// VA-5: accepting the bubble while the keyring is slow does not freeze
// the UI: the save runs in the background.
func TestUIPasswordSaveDoesNotBlockUI(t *testing.T) {
	srv := loginServer(t)
	v := vault.Open(t.TempDir(), vault.Options{Protector: slowKeyring{1500 * time.Millisecond}})
	useVault(t, v)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/login"})
	h.waitTitle("Sign in")
	h.signIn("neo", "slow-keyring-1")
	h.waitTitle("Welcome")
	waitUntil(t, "save bubble", func() bool { return h.bubbleIs(pwBubbleOffer) })
	start := time.Now()
	h.clickBubbleButton(true)
	h.call(func() {})
	if d := time.Since(start); d > time.Second {
		t.Errorf("UI blocked for %v by the keyring", d)
	}
	waitUntil(t, "saved", func() bool { return v.Count() == 1 })
}

// VA-3: an offer on a vault kept without encryption says so.
func TestUIPasswordBubblePlaintextWarning(t *testing.T) {
	srv := loginServer(t)
	v := vault.Open(t.TempDir(), vault.Options{}) // no keyring
	if err := v.UsePlaintext(); err != nil {
		t.Fatal(err)
	}
	useVault(t, v)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/login"})
	h.waitTitle("Sign in")
	h.signIn("neo", "plain-pw-1")
	h.waitTitle("Welcome")
	waitUntil(t, "save bubble", func() bool { return h.bubbleIs(pwBubbleOffer) })
	if !h.bubble().plain {
		t.Error("no plaintext warning on the offer")
	}
}
