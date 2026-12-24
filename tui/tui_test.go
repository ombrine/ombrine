package tui

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
	"browser/profile"
)

// fakeTerm is a pty-free terminal: input comes from a pipe, output goes
// to the emulator.
type fakeTerm struct {
	in      *io.PipeReader
	inW     *io.PipeWriter
	emu     *emu
	resized chan struct{}
	keys    chan string // input, written in order by one goroutine
	mu      sync.Mutex
	cols    int
	rows    int
	// raws, restores count Raw and Restore calls (job control tests)
	raws, restores atomic.Int32
}

func newFakeTerm(cols, rows int) *fakeTerm {
	r, w := io.Pipe()
	f := &fakeTerm{in: r, inW: w, emu: newEmu(cols, rows), resized: make(chan struct{}, 1), keys: make(chan string, 100), cols: cols, rows: rows}
	go func() {
		for s := range f.keys {
			if _, err := w.Write([]byte(s)); err != nil {
				return
			}
		}
	}()
	return f
}

func (f *fakeTerm) Read(p []byte) (int, error)  { return f.in.Read(p) }
func (f *fakeTerm) Write(p []byte) (int, error) { return f.emu.Write(p) }
func (f *fakeTerm) Size() (int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cols, f.rows, nil
}
func (f *fakeTerm) Resized() <-chan struct{} { return f.resized }
func (f *fakeTerm) Raw() error               { f.raws.Add(1); return nil }
func (f *fakeTerm) Restore() error           { f.restores.Add(1); return nil }

func (f *fakeTerm) send(s string) { f.keys <- s }

type tuiRun struct {
	t    *testing.T
	ft   *fakeTerm
	done chan error
}

func startTUI(t *testing.T, home string, cols, rows int) *tuiRun {
	t.Helper()
	ft := newFakeTerm(cols, rows)
	r := &tuiRun{t: t, ft: ft, done: make(chan error, 1)}
	go func() {
		r.done <- Run(Config{Home: home, Scripting: true, Term: ft, Profile: profile.OpenInMemory(),
			Loader: netload.NewLoader(), Colors: "16", Getenv: sec3Env})
	}()
	t.Cleanup(func() {
		ft.inW.Close()
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
			t.Error("TUI did not exit")
		}
	})
	return r
}

// wait polls the screen until cond holds.
func (r *tuiRun) wait(what string, cond func(screen string) bool) string {
	r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		s := r.ft.emu.screen()
		if cond(s) {
			return s
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("timeout waiting for %s; screen:\n%s", what, s)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *tuiRun) waitText(s string) string {
	r.t.Helper()
	return r.wait(strings.TrimSpace(s), func(sc string) bool { return strings.Contains(sc, s) })
}

func (r *tuiRun) waitRev(s string) {
	r.t.Helper()
	r.wait("highlight "+s, func(string) bool { return strings.Contains(r.ft.emu.reversed(1, r.ft.rows-1), s) })
}

const (
	keyDown  = "\x1b[B"
	keyUp    = "\x1b[A"
	keyLeft  = "\x1b[D"
	keyEnter = "\r"
	keyTab   = "\t"
	keyEsc   = "\x1b"
)

func testServer(t *testing.T) (*httptest.Server, *[]string) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		mu.Lock()
		got = append(got, r.URL.RequestURI())
		mu.Unlock()
		switch r.URL.Path {
		case "/":
			io.WriteString(w, `<!doctype html><title>Start page</title>
<h1>Welcome</h1><p>Go to <a href="/two">the second page</a> or <a href="/three">third</a>.</p>
<form action="/search"><input name=q> <input type=submit value=Find></form>
<p>A haystack with a needle inside.</p>`)
		case "/two":
			io.WriteString(w, `<!doctype html><title>Second</title><p>This is page two.</p>`)
		case "/search":
			io.WriteString(w, `<!doctype html><title>Results</title><p>You searched for `+htmlEscape(r.URL.Query().Get("q"))+`.</p>`)
		case "/js":
			io.WriteString(w, `<!doctype html><title>JS</title><button onclick="alert('Hello from JS'); document.getElementById('o').textContent = confirm('Sure?') ? 'yes' : 'no'">Press</button><p id=o>none</p>`)
		case "/select":
			io.WriteString(w, `<!doctype html><title>Sel</title><select id=s onchange="document.getElementById('o').textContent='chose '+this.value"><option>apple<option>banana<option>cherry</select><p id=o>nothing</p>
<p><input type=checkbox id=c onchange="document.getElementById('o2').textContent='checked '+this.checked"> check</p><p id=o2>-</p>`)
		case "/evil":
			io.WriteString(w, "<!doctype html><title>T\x1b]0;pwned\x07itle</title><p>a\x1b[2Jb &#x1b;[31mred &#x202e;evil &#x9b;31m end</p>")
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func TestTUIBrowse(t *testing.T) {
	srv, _ := testServer(t)
	r := startTUI(t, srv.URL+"/", 80, 24)
	sc := r.waitText("Welcome")
	if !strings.Contains(sc, "Start page") {
		t.Fatalf("title bar missing:\n%s", sc)
	}
	// the first link is selected; its URL is in the status line
	r.waitRev("the second page")
	r.waitText(srv.URL + "/two")
	r.ft.send(keyRight)
	r.waitRev("third")
	r.ft.send(keyLeft)
	r.waitRev("the second page")
	r.ft.send(keyEnter)
	r.waitText("This is page two.")
	r.ft.send(keyAltLeft)
	r.waitText("Welcome")
	// search
	r.ft.send("/needle\r")
	r.waitText("haystack with a needle")
	r.ft.send("q")
	r.waitText("quit?")
	r.ft.send("y")
	select {
	case err := <-r.done:
		if err != nil {
			t.Fatal(err)
		}
		r.done <- nil
	case <-time.After(10 * time.Second):
		t.Fatal("q y did not quit")
	}
	raw := r.ft.emu.rawBytes()
	if !bytes.Contains(raw, []byte("\x1b[?1049l")) {
		t.Fatal("alternate screen not left")
	}
}

func TestTUIForm(t *testing.T) {
	srv, got := testServer(t)
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("Welcome")
	r.waitRev("the second page")
	// Tab through: link, link, text field
	r.ft.send(keyTab)
	r.waitRev("third")
	r.ft.send(keyTab)
	r.waitText("text field")
	r.ft.send("i") // letters are commands until editing starts (Enter or i)
	r.waitText("Editing")
	r.ft.send("hello world")
	r.waitText("hello world")
	r.ft.send(keyEnter)
	r.waitText("You searched for hello world.")
	found := false
	for _, u := range *got {
		if strings.HasPrefix(u, "/search?q=hello+world") {
			found = true
		}
	}
	if !found {
		t.Fatalf("form not submitted: %v", *got)
	}
}

func TestTUIDialogs(t *testing.T) {
	srv, _ := testServer(t)
	r := startTUI(t, srv.URL+"/js", 80, 24)
	r.waitText("none")
	r.waitRev("Press")
	r.ft.send(keyEnter)
	r.waitText("Hello from JS")
	time.Sleep(dialogInputDelay) // keys right after a dialog opens are ignored
	r.ft.send(keyEnter)          // OK
	r.waitText("Sure?")
	time.Sleep(dialogInputDelay)
	r.ft.send("y")
	r.waitText("yes")
}

func TestTUISelectAndCheckbox(t *testing.T) {
	srv, _ := testServer(t)
	r := startTUI(t, srv.URL+"/select", 80, 24)
	r.waitText("nothing")
	r.ft.send(keyEnter) // the select is the first element: open the list
	r.waitText("cherry")
	r.ft.send(keyDown + keyDown + keyEnter)
	r.waitText("chose cherry")
	r.ft.send(keyDown) // checkbox
	r.ft.send(" ")
	r.waitText("checked true")
}

// TestTUIEscapes checks that page text and titles cannot write terminal
// control sequences.
func TestTUIEscapes(t *testing.T) {
	srv, _ := testServer(t)
	r := startTUI(t, srv.URL+"/evil", 80, 24)
	r.waitText("red")
	time.Sleep(200 * time.Millisecond)
	raw := r.ft.emu.rawBytes()
	for _, bad := range []string{"pwned\x07", "\x1b[31m", "\x1b]0;pwned", "\u202e", "\x9b", "\xc2\x9b"} {
		if bytes.Contains(raw, []byte(bad)) {
			t.Errorf("output contains %q", bad)
		}
	}
	// every ESC in the output starts a sequence the screen itself writes
	for i := 0; i < len(raw); i++ {
		if raw[i] == 0x1b && i+1 < len(raw) && raw[i+1] != '[' && raw[i+1] != ']' && raw[i+1] != '\\' {
			t.Fatalf("unexpected escape at %d: %q", i, raw[i:min(len(raw), i+10)])
		}
		if raw[i] == 0x1b && i+1 < len(raw) && raw[i+1] == ']' {
			end := bytes.IndexByte(raw[i:], 7)
			if end < 0 {
				t.Fatal("unterminated OSC")
			}
			if bytes.ContainsAny(raw[i+2:i+end], "\x1b\x9b") {
				t.Fatalf("OSC with control characters: %q", raw[i:i+end])
			}
		}
	}
}

func TestTUIResize(t *testing.T) {
	srv, _ := testServer(t)
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("Welcome")
	r.ft.mu.Lock()
	r.ft.cols, r.ft.rows = 40, 12
	r.ft.mu.Unlock()
	r.ft.emu.mu.Lock()
	r.ft.emu.cols, r.ft.emu.rows = 40, 12
	r.ft.emu.mu.Unlock()
	r.ft.emu.mu.Lock()
	r.ft.emu.clear()
	r.ft.emu.mu.Unlock()
	r.ft.resized <- struct{}{}
	// the paragraph wraps at 40 columns now
	r.wait("rewrap", func(sc string) bool {
		for _, l := range strings.Split(sc, "\n") {
			if len([]rune(l)) > 40 {
				return false
			}
		}
		return strings.Contains(sc, "Welcome") && strings.Contains(sc, "second")
	})
}

func TestTUIToggleScripts(t *testing.T) {
	srv, _ := testServer(t)
	r := startTUI(t, srv.URL+"/js", 80, 24)
	r.waitText("none")
	r.ft.send("J") // per-site, for the session (jssite.go)
	r.waitText("JavaScript blocked for 127.0.0.1")
	r.waitReloaded()
	r.waitRev("Press")
	r.ft.send(keyEnter) // no script: nothing happens
	time.Sleep(300 * time.Millisecond)
	if sc := r.ft.emu.screen(); strings.Contains(sc, "Hello from JS") {
		t.Fatalf("script ran with JavaScript off:\n%s", sc)
	}
	r.ft.send("J") // the next tier: first-party only (the page's own script runs)
	r.waitText("JavaScript first-party only for 127.0.0.1")
	r.waitReloaded()
	r.waitRev("Press")
	r.ft.send(keyEnter)
	r.waitText("Hello from JS")
	time.Sleep(dialogInputDelay)
	r.ft.send(keyEnter)
	r.waitText("Sure?") // the confirm that follows would take the J
	time.Sleep(dialogInputDelay)
	r.ft.send("y")
	r.waitText("yes")
	r.ft.send("J")
	r.waitText("JavaScript allowed for 127.0.0.1")
}

// waitReloaded waits for a reload to finish (the title bar says
// "loading" meanwhile; the old grid stays on screen until the new one).
func (r *tuiRun) waitReloaded() {
	r.t.Helper()
	time.Sleep(150 * time.Millisecond)
	r.wait("reload", func(sc string) bool {
		first, _, _ := strings.Cut(sc, "\n")
		return !strings.Contains(first, "loading")
	})
	time.Sleep(150 * time.Millisecond)
}
