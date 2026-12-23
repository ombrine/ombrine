package tui

// Regression tests for security review 3, text mode (T-1 .. T-6).

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func sec3Server(t *testing.T, pages map[string]string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (r *tuiRun) quitWithin(d time.Duration) bool {
	select {
	case err := <-r.done:
		r.done <- err
		return true
	case <-time.After(d):
		return false
	}
}

func screenRows(sc string) []string { return strings.Split(strings.TrimRight(sc, "\n"), "\n") }

// T-1: the title row always shows the real origin, and the status line
// marks a link target so that it cannot be taken for the location.
func TestSec3TitleRowShowsOrigin(t *testing.T) {
	srv := sec3Server(t, map[string]string{"/": `<!doctype html><title>https://accounts.example-bank.com/login - Example Bank</title>
<p><a href="https://accounts.example-bank.com/login">Example Bank: sign in</a></p><p>end</p>`})
	host := strings.TrimPrefix(srv.URL, "http://")
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("end")
	sc := r.waitText("accounts.example-bank.com/login")
	rows := screenRows(sc)
	if !strings.Contains(rows[0], host) {
		t.Errorf("title row does not show the real host %s: %q", host, rows[0])
	}
	if i, j := strings.Index(rows[0], host), strings.Index(rows[0], "Example Bank"); i < 0 || j >= 0 && j < i {
		t.Errorf("the origin must come before the page title: %q", rows[0])
	}
	if st := strings.TrimSpace(rows[len(rows)-1]); strings.HasPrefix(st, "http") {
		t.Errorf("status line shows a link target that looks like the location: %q", st)
	}
}

// T-1: a long host keeps its registrable end, not its attacker-chosen
// left labels.
func TestSec3TitleRowLongHost(t *testing.T) {
	ft := newFakeTerm(80, 24)
	a := newApp(Config{Term: ft, Getenv: sec3Env}, ft)
	a.url = "http://accounts.example-bank.com." + strings.Repeat("a", 90) + ".evil.test/login"
	a.title = "Example Bank"
	a.draw()
	row := screenRows(ft.emu.screen())[0]
	if !strings.Contains(row, "evil.test") {
		t.Errorf("title row lost the end of the host: %q", row)
	}
}

// T-2: a page that reloads itself after every alert cannot keep the
// user in: Ctrl-C blocks its dialogs until the user navigates (not until
// the page's own next document), so the next key is a command again.
func TestSec3DialogReloadLoop(t *testing.T) {
	srv := sec3Server(t, map[string]string{"/": `<!doctype html><title>trap</title><p>page</p>
<script>setTimeout(function(){ alert("stuck again"); location.reload() }, 40)</script>`})
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("stuck again")
	r.ft.send("\x03")
	for i := 0; i < 20; i++ {
		time.Sleep(150 * time.Millisecond)
		r.ft.send("Q")
		if r.quitWithin(50 * time.Millisecond) {
			return
		}
	}
	t.Fatalf("still trapped after Ctrl-C and 20 Q keys; screen:\n%s", r.ft.emu.screen())
}

// T-2: a browser-owned quit key works while a page's dialog is up.
func TestSec3DialogQuitKey(t *testing.T) {
	srv := sec3Server(t, map[string]string{"/": `<!doctype html><title>trap</title><p id=o>start</p>
<script>setTimeout(function(){ for (;;) alert("stuck") }, 50)</script>`})
	r := startTUI(t, srv.URL+"/", 80, 24)
	sc := r.waitText("stuck")
	if !strings.Contains(sc, "Ctrl-Q") {
		t.Errorf("the dialog does not mention the quit key:\n%s", sc)
	}
	r.ft.send("\x11")
	if !r.quitWithin(3 * time.Second) {
		t.Fatalf("Ctrl-Q in a page dialog did not quit; screen:\n%s", r.ft.emu.screen())
	}
}

// T-2: plain alert loop: Ctrl-C releases the page.
func TestSec3DialogLoopCtrlC(t *testing.T) {
	srv := sec3Server(t, map[string]string{"/": `<!doctype html><title>trap</title><p id=o>start</p>
<script>setTimeout(function(){ var n; for (n = 0; n < 60; n++) alert("stuck " + n); document.getElementById("o").textContent = "released after " + n }, 50)</script>`})
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("stuck 0")
	r.ft.send("\x03")
	r.waitText("released after 60")
}

// T-2: the block ends when the user navigates.
func TestSec3DialogBlockEndsOnUserNavigation(t *testing.T) {
	srv := sec3Server(t, map[string]string{
		"/":    `<!doctype html><title>a</title><script>setTimeout(function(){ alert("first") }, 50)</script><p>one</p>`,
		"/two": `<!doctype html><title>b</title><script>setTimeout(function(){ alert("second") }, 50)</script><p>two</p>`,
	})
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("first")
	r.ft.send("\x03")
	r.waitText("one")
	time.Sleep(100 * time.Millisecond)
	r.ft.send("g")
	r.waitText("URL:")
	r.ft.send(srv.URL + "/two\r")
	r.waitText("second")
}

// T-6: keys typed in the first moments after a page's dialog opens do
// not answer it (Chromium's InputEventActivationProtector).
func TestSec3DialogInputProtection(t *testing.T) {
	srv := sec3Server(t, map[string]string{"/": `<!doctype html><title>c</title><button onclick="document.getElementById('o').textContent = confirm('Sure?') ? 'yes' : 'no'">Press</button><p id=o>none</p>`})
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("none")
	r.waitRev("Press")
	r.ft.send(keyEnter)
	r.waitText("Sure?")
	r.ft.send("y")
	time.Sleep(150 * time.Millisecond)
	if sc := r.ft.emu.screen(); !strings.Contains(sc, "Sure?") || strings.Contains(sc, "yes") {
		t.Fatalf("a key typed right after the dialog opened answered it:\n%s", sc)
	}
	time.Sleep(dialogInputDelay)
	r.ft.send("y")
	r.waitText("yes")
}

// T-3: Enter on a cross-origin <a download> follows the engine's rules
// (a cross-origin download attribute navigates).
func TestSec3DownloadAttrCrossOrigin(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<title>other</title><p>cross-origin document</p>")
	}))
	t.Cleanup(other.Close)
	otherURL := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	srv := sec3Server(t, map[string]string{"/": `<!doctype html><title>dl</title><p><a download="invoice.html" href="` + otherURL + `/private">cross-origin download link</a></p><p>end</p>`})
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("end")
	r.waitRev("cross-origin download link")
	r.ft.send(keyEnter)
	r.waitText("cross-origin document")
}

// T-5: in a terminal whose locale is not UTF-8, no byte 0x80-0xff is
// written (UTF-8 continuation bytes are C1 controls to such a terminal).
func TestSec3NonUTF8LocaleASCII(t *testing.T) {
	srv := sec3Server(t, map[string]string{"/": "<!doctype html><title>t\u011b</title><p>\u011d52;c;QUJD\u011c \u011b31m end</p>"})
	ft := newFakeTerm(80, 24)
	r := &tuiRun{t: t, ft: ft, done: make(chan error, 1)}
	go func() {
		r.done <- Run(Config{Home: srv.URL + "/", Scripting: true, Term: ft, Colors: "16",
			Getenv: func(k string) string {
				if k == "LANG" {
					return "C"
				}
				return ""
			}})
	}()
	t.Cleanup(func() {
		ft.inW.Close()
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
			t.Error("TUI did not exit")
		}
	})
	r.waitText("end")
	time.Sleep(100 * time.Millisecond)
	raw := ft.emu.rawBytes()
	if i := bytes.IndexFunc(raw, func(c rune) bool { return c >= 0x80 }); i >= 0 {
		t.Fatalf("non-ASCII byte written to a non-UTF-8 terminal at %d: %q", i, raw[max(0, i-8):min(len(raw), i+8)])
	}
}

func TestSec3UTF8Locale(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want bool
	}{
		{map[string]string{"LANG": "en_US.UTF-8"}, true},
		{map[string]string{"LANG": "de_DE.utf8"}, true},
		{map[string]string{"LC_ALL": "C", "LANG": "en_US.UTF-8"}, false},
		{map[string]string{"LC_CTYPE": "C.UTF-8", "LANG": "C"}, true},
		{map[string]string{"LANG": "en_US.ISO-8859-1"}, false},
		{map[string]string{}, false},
	} {
		if got := utf8Locale(func(k string) string { return c.env[k] }); got != c.want {
			t.Errorf("utf8Locale(%v) = %v, want %v", c.env, got, c.want)
		}
	}
}

// sec3Env is a UTF-8 terminal's environment.
func sec3Env(k string) string {
	if k == "LANG" {
		return "en_US.UTF-8"
	}
	return ""
}
