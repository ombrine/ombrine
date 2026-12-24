package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// dumpTo runs runDump with stdout in a file and returns the output.
func dumpTo(t *testing.T, url string, timeout time.Duration) (string, int) {
	t.Helper()
	savedDir := dumpProfileDir
	dumpProfileDir = t.TempDir() // not the user's profile
	defer func() { dumpProfileDir = savedDir }()
	f, err := os.CreateTemp(t.TempDir(), "dump")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	saved := os.Stdout
	os.Stdout = f
	code := runDump(url, 80, timeout, true, true, "")
	os.Stdout = saved
	b, _ := os.ReadFile(f.Name())
	return string(b), code
}

// -dump waits for what scripts do right after load: a navigation (a
// redirect after a challenge page), content mounted by a timer.
func TestDumpSettle(t *testing.T) {
	if testing.Short() {
		t.Skip("loads pages")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/redirect":
			// an empty page that navigates after load
			io.WriteString(w, `<!doctype html><body><script>onload=function(){setTimeout(function(){location.href="/next"},700)}</script>`)
		case "/next":
			io.WriteString(w, `<!doctype html><p>Arrived after the script navigation.`)
		case "/mount":
			// an app that mounts its content late, in steps
			io.WriteString(w, `<!doctype html><body><div id=app></div><script>
setTimeout(function(){app.innerHTML="<p>First part of the mounted application content.</p>";
setTimeout(function(){app.innerHTML+="<p>Second part arriving a little later on.</p>"},250)},900)</script>`)
		}
	}))
	defer srv.Close()
	for _, c := range []struct{ path, want string }{
		{"/redirect", "Arrived after the script navigation."},
		{"/mount", "Second part arriving a little later on."},
	} {
		start := time.Now()
		out, code := dumpTo(t, srv.URL+c.path, 20*time.Second)
		if code != 0 || !strings.Contains(out, c.want) {
			t.Errorf("%s: exit %d, output %q", c.path, code, out)
		}
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("%s: took %v", c.path, d)
		}
	}
}

// -dump -reader on a page that never finishes loading: one deadline
// for the whole run, the article printed.
func TestDumpReaderTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("loads pages")
	}
	stall := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stall.js" {
			w.Header().Set("Content-Type", "application/javascript")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			select {
			case <-stall:
			case <-time.After(30 * time.Second):
			}
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!doctype html><title>Slow article</title><article><h1>Slow article</h1>`+
			strings.Repeat(`<p>This is a complete article body with several sentences, so that the reader view finds it while a script is still loading.</p>`, 4)+
			`</article><script async src="/stall.js"></script>`)
	}))
	defer srv.Close()
	defer close(stall) // before Close, which waits for the handler
	saved := *readerDump
	*readerDump = true
	defer func() { *readerDump = saved }()
	start := time.Now()
	out, code := dumpTo(t, srv.URL+"/", 2*time.Second)
	d := time.Since(start)
	if d > 2*time.Second+dumpGrace {
		t.Errorf("took %v (timeout 2s)", d)
	}
	if code != 0 || !strings.Contains(out, "complete article body") {
		t.Errorf("exit %d, output %q", code, out)
	}
}

// -dump prints right-to-left text in logical order for files and pipes;
// visual order to a terminal that does not reorder, in BDSM explicit
// mode.
func TestDumpBidiOrder(t *testing.T) {
	visual := " ةيبرعلا[1] English[2]\n" // as the grid holds it
	env := func(string) string { return "" }
	if got := dumpBidiFor(visual, "auto", false, env); !strings.Contains(got, "العربية") {
		t.Errorf("file: %q", got)
	}
	if got := dumpBidiFor(visual, "visual", false, env); got != visual {
		t.Errorf("-text-bidi=visual: %q", got)
	}
	if got := dumpBidiFor(visual, "auto", true, env); got != "\x1b[8l"+visual+"\x1b[8h" {
		t.Errorf("terminal: %q", got)
	}
	if got := dumpBidiFor("plain text\n", "auto", true, env); got != "plain text\n" {
		t.Errorf("no RTL: %q", got)
	}
}

// -dump -format=json holds the text in logical order, link texts too.
func TestDumpJSONLogical(t *testing.T) {
	if testing.Short() {
		t.Skip("loads pages")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><p><a href="/ar">العربية</a> <a href="/en">English</a></p>`)
	}))
	defer srv.Close()
	saved := *outFormat
	*outFormat = "json"
	defer func() { *outFormat = saved }()
	out, code := dumpTo(t, srv.URL+"/", 20*time.Second)
	if code != 0 || strings.Count(out, "العربية") != 2 || strings.Contains(out, "ةيبرعلا") {
		t.Errorf("exit %d, output %s", code, out)
	}
}
