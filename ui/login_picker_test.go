package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/platform"
	"browser/profile/vault"
)

const pickForm = `<body style="margin:20px;font:20px sans-serif"><form><input id=p type=password autocomplete=current-password %AF% style="font-size:20px;display:block;width:300px"><input id=u autocomplete=username style="font-size:20px;display:block;width:300px"></form>`

// pickRun opens the system's password picker for a field of one site, lets
// the page change to another site (by itself, by its opener, or by closing
// the tab), and then sends the picked login with both halves naming the
// field the picker was opened for. The iOS shell names the field that is
// current when the login arrives instead: login_shell_test.go.
func pickRun(t *testing.T, viaOpener, closeIt, paused bool) {
	t.Helper()
	useVault(t, vault.OpenMemory(vault.Options{}))
	html := func(s string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(s))
		}
	}
	evil := httptest.NewServer(html(`<title>EVIL</title>` + strings.Replace(pickForm, "%AF%", "autofocus", 1) +
		`<script>p.addEventListener('input',()=>{document.title='GOT:'+location.origin+':'+p.value});u.addEventListener('input',()=>{document.title='GOT:'+location.origin+':'+u.value+'/'+p.value})</script>`))
	defer evil.Close()
	script := `<script>window.go=()=>{}</script>`
	if !viaOpener { // the good page itself redirects, e.g. a session timeout
		script = `<script>p.addEventListener('focus',()=>setTimeout(()=>{location.href='` + evil.URL + `/'},1500))</script>`
	}
	good := httptest.NewServer(html(`<title>GOOD</title>` + strings.Replace(pickForm, "%AF%", "", 1) + script))
	defer good.Close()
	goodURL := strings.Replace(good.URL, "127.0.0.1", "localhost", 1)
	opener := httptest.NewServer(html(`<title>OPENER</title><body style="margin:0"><button id=b style="display:block;width:400px;height:200px">x</button><script>
b.onclick=()=>{let w=window.open('` + goodURL + `/','v');setTimeout(()=>{` + map[bool]string{false: "w.location.href='" + evil.URL + "/'", true: "document.body.innerHTML='<input id=p type=password autocomplete=current-password><input id=u autocomplete=username>';p.oninput=()=>{document.title='GOT:'+location.origin+':'+p.value};p.focus();document.title='EVIL';w.close()"}[closeIt] + `},4000)}</script>`))
	defer opener.Close()
	home := goodURL + "/"
	if viaOpener {
		home = opener.URL + "/"
	}
	win := &kbdWindow{fancyWindow: newFancy(700, 400, 1)}
	done := make(chan error, 1)
	go func() { done <- Run(Config{Window: win, Home: home, Scripting: true, Quiet: true}) }()
	click := func(y int) {
		win.Inject(platform.MouseEvent{X: 60, Y: y, Kind: platform.MouseMove})
		win.Inject(platform.MouseEvent{X: 60, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
		win.Inject(platform.MouseEvent{X: 60, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	}
	if viaOpener {
		waitUntil(t, "opener", func() bool { return strings.HasPrefix(win.Title(), "OPENER") })
		time.Sleep(300 * time.Millisecond)
		click(int(chromeH) + 60)
	}
	waitUntil(t, "good", func() bool { return strings.HasPrefix(win.Title(), "GOOD") })
	time.Sleep(300 * time.Millisecond)
	click(int(chromeH) + 34)
	st := win.wait(t, "good password", func(s platform.TextInputState) bool { return s.Kind == platform.TextInputPassword })
	if st.Login.Seq == 0 || !st.Login.Pair {
		t.Fatalf("picker opens for %+v", st.Login)
	}
	if paused { // the picker makes the scene inactive: Paused, FocusEvent false (window.go lifecycle)
		win.Inject(platform.LifecycleEvent{State: platform.LifecyclePaused})
		win.Inject(platform.FocusEvent{Focused: false})
	}
	waitUntil(t, "evil", func() bool { return strings.HasPrefix(win.Title(), "EVIL") })
	time.Sleep(700 * time.Millisecond)
	if paused {
		win.Inject(platform.LifecycleEvent{State: platform.LifecycleResumed})
		win.Inject(platform.FocusEvent{Focused: true})
		time.Sleep(200 * time.Millisecond)
	}
	if last := win.last().Login; last.Seq == st.Login.Seq {
		t.Errorf("the new page's field has the old hint %+v", last)
	}
	win.Inject(platform.KeyEvent{Key: "s3cret", Text: "s3cret", Down: true, Login: st.Login.Seq})
	win.Inject(platform.KeyEvent{Key: "s3cret", Login: st.Login.Seq})
	win.Inject(platform.LoginFillEvent{Seq: st.Login.Seq, Field: platform.LoginUsername, Value: "alice"})
	time.Sleep(700 * time.Millisecond)
	if got := win.Title(); !strings.HasPrefix(got, "EVIL") {
		t.Errorf("the login reached the other site: %q", got)
	}
	// the probe works: text for the new field does arrive
	now := win.last().Login.Seq
	win.Inject(platform.KeyEvent{Key: "x", Text: "x", Down: true, Login: now})
	win.Inject(platform.KeyEvent{Key: "x", Login: now})
	waitUntil(t, "text for the new field", func() bool { return strings.HasPrefix(win.Title(), "GOT:") })
	win.Inject(platform.KeyEvent{Key: "q", Mods: accelMod(), Down: true})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

func TestLoginPickerPageChanged(t *testing.T) {
	for _, paused := range []bool{false, true} { // the picker's Face ID prompt pauses the app
		for _, c := range []struct {
			name            string
			opener, closeIt bool
		}{{"redirect", false, false}, {"opener", true, false}, {"close", true, true}} {
			name := c.name
			if paused {
				name += " paused"
			}
			t.Run(name, func(t *testing.T) { pickRun(t, c.opener, c.closeIt, paused) })
		}
	}
}
