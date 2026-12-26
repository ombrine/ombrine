package engine

import (
	"context"
	"strings"
	"testing"

	"browser/platform"
)

const loginFieldAttr = ` style="display:block;width:200px;height:24px"`

func loginSetup(t *testing.T, page string) (*testPage, *server, *afRec, *tiRecorder) {
	t.Helper()
	ti := &tiRecorder{}
	tp, s, _, rec := afSetup(t, map[string]string{"/": page, "/next": "<title>next</title>in"}, nil, ti.config)
	tp.load(s.URL + "/")
	return tp, s, rec, ti
}

// js returns the string value of a script expression.
func (tp *testPage) js(expr string) string {
	tp.t.Helper()
	tp.Eval("document.documentElement.setAttribute('data-js', " + expr + ")")
	tp.idle()
	out := ""
	tp.do(func(d *Doc) { out = d.Document().DocumentElement().GetAttr("data-js") })
	return out
}

// A login picked in the system's password manager: the focused field is
// typed by the keyboard, the other one arrives as a LoginFillEvent.
func TestLoginFill(t *testing.T) {
	tp, s, rec, ti := loginSetup(t, afFormPage)
	tp.click("u")
	hint := ti.wait(t, "user name hint", func(r TextInputReport) bool { return r.State.Login.Field == platform.LoginUsername }).State.Login
	if !hint.Pair || hint.Origin != s.URL || hint.Seq == 0 {
		t.Fatalf("hint %+v, want a pair on %s", hint, s.URL)
	}
	tp.typeText("alice")
	fill := platform.LoginFillEvent{Seq: hint.Seq, Field: platform.LoginPassword, Value: "s3cret"}
	stale := fill
	stale.Seq--
	tp.SendInput(stale)
	tp.idle()
	if got := tp.js("u.value+'|'+p.value"); got != "alice|" {
		t.Fatalf("after a stale fill: %q", got)
	}
	tp.SendInput(fill)
	tp.idle()
	if got := tp.js("u.value+'|'+p.value+'|'+L.slice(-2)"); got != "alice|s3cret|input:p=s3cret,change:p" {
		t.Fatalf("after the fill: %q", got)
	}
	// signing in: the password manager has the login, nothing to save
	tp.click("go")
	tp.waitFor("next", func(d *Doc) bool { return d.Document().Title() == "next" })
	if o := rec.offerList(); len(o) != 0 {
		t.Errorf("offered to save a login from the password manager: %+v", o)
	}
	tp.SendInput(fill) // the document is gone
	tp.idle()

	// from the password field: the user name is the other half
	tp.load(s.URL + "/")
	tp.click("p")
	hint = ti.wait(t, "password hint", func(r TextInputReport) bool { return r.State.Login.Field == platform.LoginPassword }).State.Login
	tp.SendInput(platform.LoginFillEvent{Seq: hint.Seq, Field: platform.LoginUsername, Value: "bob"})
	tp.idle()
	if got := tp.js("u.value+'|'+p.value"); got != "bob|" {
		t.Errorf("user name from the password field: %q", got)
	}
}

func TestLoginHintFields(t *testing.T) {
	at := loginFieldAttr
	for _, c := range []struct {
		name, page string
		field      platform.LoginField
		pair       bool
	}{
		{"user name first", `<form><input id=x autocomplete="username webauthn"` + at + `></form>`, platform.LoginUsername, false},
		{"search field", `<form><input id=x name=q` + at + `></form>`, platform.LoginNone, false},
		{"one-time code", `<form><input id=x autocomplete=one-time-code` + at + `><input type=password` + at + `></form>`, platform.LoginNone, false},
		{"new password", `<form><input name=u` + at + `><input id=x type=password autocomplete=new-password` + at + `></form>`, platform.LoginPassword, false},
		{"hidden user name", `<form><input name=u style="opacity:0;height:24px;display:block"><input id=x type=password` + at + `></form>`, platform.LoginPassword, false},
	} {
		tp, _, _, ti := loginSetup(t, c.page)
		tp.click("x")
		got := ti.wait(t, c.name, func(r TextInputReport) bool { return r.Focused }).State.Login
		if got.Field != c.field || got.Pair != c.pair {
			t.Errorf("%s: %+v, want field %v pair %v", c.name, got, c.field, c.pair)
		}
	}
}

// The other field is checked again when the login arrives.
func TestLoginFillHiddenMeanwhile(t *testing.T) {
	tp, _, _, ti := loginSetup(t, strings.Replace(afFormPage, "window.L=[]", "window.hide=()=>{p.style.opacity=0};window.L=[]", 1))
	tp.click("u")
	hint := ti.wait(t, "hint", func(r TextInputReport) bool { return r.State.Login.Pair }).State.Login
	tp.Eval("hide()")
	tp.idle()
	tp.SendInput(platform.LoginFillEvent{Seq: hint.Seq, Field: platform.LoginPassword, Value: "s3cret"})
	tp.idle()
	if got := tp.js("p.value"); got != "" {
		t.Errorf("filled a hidden password field: %q", got)
	}
}

// Text for a sign-in field is typed into the focused field of the same
// document, never on another page.
func TestLoginTextBound(t *testing.T) {
	tp, s, _, ti := loginSetup(t, afFormPage)
	typeFor := func(seq uint32, text string) {
		tp.SendInput(platform.KeyEvent{Key: text, Text: text, Down: true, Login: seq})
		tp.SendInput(platform.KeyEvent{Key: text, Login: seq})
		tp.idle()
	}
	tp.click("p")
	old := ti.wait(t, "password hint", func(r TextInputReport) bool { return r.State.Login.Field == platform.LoginPassword }).State.Login.Seq
	typeFor(old, "a")
	tp.click("u")
	user := ti.wait(t, "user name hint", func(r TextInputReport) bool { return r.State.Login.Field == platform.LoginUsername }).State.Login.Seq
	typeFor(old, "b")
	typeFor(user, "c")
	if got := tp.js("u.value+'|'+p.value"); got != "bc|a" {
		t.Errorf("after the focus moved: %q, want bc|a", got)
	}
	tp.load(s.URL + "/")
	tp.click("u")
	now := ti.wait(t, "new page", func(r TextInputReport) bool {
		return r.State.Login.Field == platform.LoginUsername && r.State.Login.Seq != user
	}).State.Login.Seq
	typeFor(user, "d")
	typeFor(now, "e")
	if got := tp.js("u.value+'|'+p.value"); got != "e|" {
		t.Errorf("on the next page: %q, want e|", got)
	}
}

// A password field in a frame offers no logins, but its text is bound.
func TestLoginHintFrame(t *testing.T) {
	tp, _, _, ti := loginSetup(t, `<body style="margin:0"><iframe id=x style="border:0;display:block;width:300px;height:100px" srcdoc="<body style='margin:0'><input type=password autofocus style='display:block;width:300px;height:100px'>"></iframe>`)
	tp.click("x")
	h := ti.wait(t, "frame field", func(r TextInputReport) bool { return r.State.Kind == platform.TextInputPassword }).State.Login
	if h.Field != platform.LoginNone || h.Origin != "" || h.Pair || h.Seq == 0 {
		t.Errorf("hint %+v, want only a Seq", h)
	}
}

// The user taps the next field and types while the page is frozen: the
// keyboard still names the field before.
func TestLoginTextFrozenPage(t *testing.T) {
	tp, s, _, ti := loginSetup(t, afFormPage)
	password := func(what string, not uint32) uint32 {
		tp.click("p")
		return ti.wait(t, what, func(r TextInputReport) bool {
			return r.State.Login.Field == platform.LoginPassword && r.State.Login.Seq != not
		}).State.Login.Seq
	}
	typeFor := func(seq uint32) {
		for _, c := range "s3cret" {
			tp.SendInput(platform.KeyEvent{Key: string(c), Text: string(c), Down: true, Login: seq})
			tp.SendInput(platform.KeyEvent{Key: string(c), Login: seq})
		}
	}
	old := password("password hint", 0)
	x, y := tp.center("u")
	busy, free, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tp.Do(context.Background(), func(*Doc) { close(busy); <-free })
	}()
	<-busy // the tap and the keys wait together, no report between them
	tp.clickAt(x, y)
	typeFor(old)
	close(free)
	<-done
	tp.idle()
	if got := tp.js("u.value+'|'+p.value"); got != "s3cret|" {
		t.Errorf("after the freeze: %q, want s3cret|", got)
	}

	// the same, but the page changes: nothing arrives
	old = password("password hint again", old)
	tp.load(s.URL + "/")
	tp.click("u")
	typeFor(old)
	tp.idle()
	if got := tp.js("u.value+'|'+p.value"); got != "|" {
		t.Errorf("on the next page: %q, want nothing", got)
	}
}
