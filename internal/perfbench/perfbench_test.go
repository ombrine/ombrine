//go:build linux

package perfbench

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
	"time"
)

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func testArchive() *Archive {
	a := &Archive{Site: "t", URL: "https://example.test/"}
	a.Add(&Entry{Method: "GET", URL: "https://example.test/", Status: 200,
		Header: http.Header{"Content-Type": {"text/html"}}, Body: []byte("<!DOCTYPE html><p>hi")})
	a.Add(&Entry{Method: "GET", URL: "https://example.test/s?k=dentifrice&ts=1&crid=A", Status: 200, Body: []byte("search")})
	a.Add(&Entry{Method: "GET", URL: "https://example.test/s?k=other&ts=1", Status: 200, Body: []byte("other")})
	a.Add(&Entry{Method: "GET", URL: "https://example.test/app.js", Status: 200,
		Header: http.Header{"Content-Type": {"text/javascript"}}, Body: []byte("var x=1")})
	return a
}

func TestArchiveLookup(t *testing.T) {
	a := testArchive()
	if e, exact := a.LookupExact("GET", mustURL(t, "https://example.test/#frag")); e == nil || !exact {
		t.Fatalf("fragment should be ignored: %v %v", e, exact)
	}
	// volatile params differ: the entry sharing the most params wins
	e, exact := a.LookupExact("GET", mustURL(t, "https://example.test/s?k=dentifrice&ts=99&crid=B"))
	if e == nil || exact || string(e.Body) != "search" {
		t.Fatalf("fuzzy match: %v %v", e, exact)
	}
	if e := a.Lookup("HEAD", mustURL(t, "https://example.test/app.js")); e == nil {
		t.Fatal("HEAD should fall back to GET")
	}
	if e := a.Lookup("GET", mustURL(t, "https://example.test/missing")); e != nil {
		t.Fatalf("unexpected match %v", e.URL)
	}
	if e := a.Lookup("POST", mustURL(t, "https://example.test/")); e != nil {
		t.Fatal("methods must not mix")
	}
}

func TestArchiveSaveLoad(t *testing.T) {
	a := testArchive()
	p := filepath.Join(t.TempDir(), "t.zip")
	if err := a.Save(p); err != nil {
		t.Fatal(err)
	}
	b, err := LoadArchive(p)
	if err != nil {
		t.Fatal(err)
	}
	if b.Len() != a.Len() {
		t.Fatalf("len %d, want %d", b.Len(), a.Len())
	}
	if e := b.Lookup("GET", mustURL(t, "https://example.test/app.js")); e == nil || string(e.Body) != "var x=1" {
		t.Fatalf("body lost: %v", e)
	}
	// garbage must fail cleanly
	bad := filepath.Join(t.TempDir(), "bad.zip")
	os.WriteFile(bad, []byte("PK\x03\x04garbage"), 0o600)
	if _, err := LoadArchive(bad); err == nil {
		t.Fatal("garbage archive loaded")
	}
}

func TestDecodeBody(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write([]byte("hello"))
	zw.Close()
	got, err := decodeBody("gzip", buf.Bytes())
	if err != nil || string(got) != "hello" {
		t.Fatalf("gzip: %q %v", got, err)
	}
	if _, err := decodeBody("gzip", []byte("not gzip")); err == nil {
		t.Fatal("bad gzip accepted")
	}
}

func TestInjectFirst(t *testing.T) {
	const s = "<script>X</script>"
	for _, c := range []struct{ in, want string }{
		{"<!DOCTYPE html><html>", "<!DOCTYPE html>" + s + "<html>"},
		{"<html>", s + "<html>"},
		{"\xef\xbb\xbf<html>", "\xef\xbb\xbf" + s + "<html>"},
		{`{"json":1}`, `{"json":1}`},
		{"", ""},
	} {
		if got := string(injectFirst([]byte(c.in), s)); got != c.want {
			t.Errorf("injectFirst(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if js := determinismJS(0); !strings.Contains(js, "Math.random") {
		t.Fatal("determinism script lacks the seeded Math.random")
	}
}

func TestReplayServer(t *testing.T) {
	ca, err := LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(testArchive(), ca)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetMode(ModeReplay, "")
	s.ResetStats()
	tlsAddr := s.TLSAddr()
	c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, tlsAddr)
		},
		TLSClientConfig: &tls.Config{RootCAs: ca.Pool()},
	}}
	get := func(u string) (int, string) {
		resp, err := c.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, body := get("https://example.test/")
	if code != 200 || !strings.Contains(body, "Math.random") || !strings.Contains(body, "<p>hi") {
		t.Fatalf("html: %d %q", code, body)
	}
	if code, body := get("https://example.test/app.js"); code != 200 || body != "var x=1" {
		t.Fatalf("js: %d %q", code, body)
	}
	if code, _ := get("https://example.test/nothing"); code != 404 {
		t.Fatalf("miss: %d", code)
	}
	st := s.ResetStats()
	if st.Requests != 3 || st.Exact != 2 || st.Misses != 1 || len(st.Missed) != 1 {
		t.Fatalf("stats %+v", st)
	}
}

func spin(d time.Duration) int {
	n := 0
	for end := time.Now().Add(d); time.Now().Before(end); {
		n++
	}
	return n
}

func TestProfilePhases(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cpu.pprof")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		t.Skip("cpu profiler busy:", err)
	}
	pprof.Do(context.Background(), pprof.Labels("task", "timers"), func(context.Context) { spin(300 * time.Millisecond) })
	pprof.StopCPUProfile()
	f.Close()
	st, err := analyzeProfile(p)
	if err != nil {
		t.Fatal(err)
	}
	labelled := 0.0
	for k, v := range st.spanPh {
		if strings.HasPrefix(k, "timers/") {
			labelled += v
		}
	}
	if labelled < st.total/2 {
		t.Fatalf("task label lost: %v of %.0f ms", st.spanPh, st.total)
	}
	ph, err := profilePhases(p)
	if err != nil {
		t.Fatal(err)
	}
	total := 0.0
	for _, v := range ph {
		total += v
	}
	if total < 50 {
		t.Fatalf("profile total %.0f ms, phases %v", total, ph)
	}
	// truncated or garbage profiles must fail without panicking
	b, _ := os.ReadFile(p)
	for _, bad := range [][]byte{b[:len(b)/2], []byte("\x1f\x8bjunk"), {0xff, 0xff, 0xff}} {
		q := filepath.Join(t.TempDir(), "bad.pprof")
		os.WriteFile(q, bad, 0o600)
		profilePhases(q)
	}
}

func TestClassify(t *testing.T) {
	go1 := []struct {
		f    profFunc
		want int
	}{
		{profFunc{"browser/css.(*Engine).Resolve", "css/x.go"}, phStyle},
		{profFunc{"browser/layout.(*Box).layout", "layout/block.go"}, phLayout},
		{profFunc{"browser/layout.paintBox", "layout/paint.go"}, phPaint},
		{profFunc{"browser/js/syntax.(*Parser).parse", ""}, phCompile},
		{profFunc{"browser/js.(*Runtime).call", ""}, phExec},
		{profFunc{"runtime.gcDrain", ""}, phGC},
		{profFunc{"browser/gfx/text.Shape", ""}, phNone},
	}
	for _, c := range go1 {
		if got, _ := classifyGoFrame(c.f); got != c.want {
			t.Errorf("classifyGoFrame(%s) = %d, want %d", c.f.name, got, c.want)
		}
	}
	for name, want := range map[string]int{"UpdateLayoutTree": phStyle, "V8.GC_SCAVENGER": phGC, "v8.compile": phCompile, "Layout": phLayout, "Unknown": phNone} {
		if got := classifyChrome(name); got != want {
			t.Errorf("classifyChrome(%s) = %d, want %d", name, got, want)
		}
	}
}

func TestPercentile(t *testing.T) {
	if p := percentile([]float64{5, 1, 3, 2, 4}, 50); p != 3 {
		t.Fatalf("p50 = %v", p)
	}
	if p := percentile(nil, 95); p >= 0 {
		t.Fatalf("empty p95 = %v", p)
	}
}

func TestMedian(t *testing.T) {
	if m := median([]float64{10, 20}); m != 15 {
		t.Fatalf("median of two = %v", m)
	}
	if m := median([]float64{3, 1, 2}); m != 2 {
		t.Fatalf("median = %v", m)
	}
}

// A script terminated by the engine's time or memory limit counts as a page
// error, so FailOnError steps give up instead of waiting for a result that
// never comes.
func TestConsoleTerminatedIsError(t *testing.T) {
	od := &oursDriver{token: "\x01pb-x:", waiters: map[string]chan string{}}
	od.console("warn", "something odd")
	od.console("log", "Script terminated: not really")
	if n := od.errorCount(); n != 0 {
		t.Fatalf("errors = %d, want 0", n)
	}
	od.console("warn", "Script terminated: time limit exceeded")
	od.console("error", "Uncaught TypeError: x is not a function")
	if n := od.errorCount(); n != 2 || !strings.Contains(od.errorAt(0), "time limit") {
		t.Fatalf("errors = %d (%q), want 2", n, od.errorAt(0))
	}
}
