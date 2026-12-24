package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/platform/headless"
)

// Regression tests for the independent (Neon) review of engine/ and ui/
// (ui/TODO.md, "Independent review (Neon) findings").

// startUIWith is startUI with a custom config.
func startUIWith(t *testing.T, cfg Config) *uiHarness {
	t.Helper()
	h := &uiHarness{t: t, win: headless.New(800, 600), done: make(chan error, 1)}
	cfg.Window, cfg.Width, cfg.Height, cfg.Scripting, cfg.Quiet = h.win, 800, 530, true, true
	started := make(chan *Browser, 1)
	go func() { h.done <- run(cfg, func(b *Browser) { started <- b }) }()
	h.b = <-started
	t.Cleanup(h.quit)
	return h
}

// fillUI fills the UI queue (UI goroutine): every b.post is dropped
// until the loop runs again.
func fillUI(b *Browser) {
	for len(b.ui) < cap(b.ui) {
		b.ui <- func() {}
	}
}

// TestNeonUIFullscreenNoticeNamesDocument (finding 2): the notice names
// the origin of the document that went fullscreen, not the URL of the
// user's pending navigation shown in the address bar.
func TestNeonUIFullscreenNoticeNamesDocument(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			select {
			case <-time.After(5 * time.Second):
			case <-r.Context().Done():
			}
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<title>fs</title><body style="margin:0">
<button style="width:200px;height:40px" onclick="document.body.requestFullscreen()">fs</button>`)
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/")
	h.waitTitle("fs")
	slow := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) + "/slow"
	h.typeURL(slow)
	waitUntil(t, "pending URL shown", func() bool { a, _, _ := h.shown(); return a == slow })
	h.clickAt(50, int(chromeH)+20)
	var text string
	waitUntil(t, "fullscreen notice", func() bool {
		ok := false
		h.call(func() { ok = h.b.fullscreen && h.b.fullscreenNoticeShown(); text = h.b.fsNoticeText })
		return ok
	})
	if host := strings.TrimPrefix(srv.URL, "http://"); !strings.HasPrefix(text, host+" is now full screen") {
		t.Errorf("notice %q, want it to name %s", text, host)
	}
}

// gateResolver blocks lookups until gate is closed, then fails them.
type gateResolver struct {
	called chan struct{}
	gate   chan struct{}
}

func (r *gateResolver) LookupHost(ctx context.Context, host string) ([]string, error) {
	select {
	case r.called <- struct{}{}:
	default:
	}
	<-r.gate
	return nil, fmt.Errorf("no such host")
}

// TestNeonUIAmbiguousLookupNotDropped (finding 4): the result of the DNS
// check of ambiguous input is delivered even when the UI queue is full,
// so the typed word does not stay in the address bar over the old page.
func TestNeonUIAmbiguousLookupNotDropped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/search" {
			fmt.Fprint(w, "<title>search</title>")
			return
		}
		fmt.Fprint(w, "<title>home</title>")
	}))
	defer srv.Close()
	res := &gateResolver{called: make(chan struct{}, 1), gate: make(chan struct{})}
	h := startUIWith(t, Config{Home: srv.URL + "/", SearchURL: srv.URL + "/search?q=", Resolver: res})
	h.waitTitle("home")
	h.typeURL("mybank")
	select {
	case <-res.called:
	case <-time.After(5 * time.Second):
		t.Fatal("no lookup")
	}
	h.call(func() {
		fillUI(h.b)
		close(res.gate)
		time.Sleep(300 * time.Millisecond) // the lookup completes while the queue is full
	})
	h.waitTitle("search")
	waitUntil(t, "address bar shows the search", func() bool {
		a, _, _ := h.shown()
		return strings.HasPrefix(a, srv.URL+"/search?q=mybank")
	})
}

// TestNeonUIOptimisticAddressRepaired (finding 4): typed input shown on
// Enter is replaced by the engine's URL even if the engine's OnURL post
// was dropped and its URL did not change (a javascript: URL here).
func TestNeonUIOptimisticAddressRepaired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<title>home</title>")
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/")
	h.waitTitle("home")
	waitUntil(t, "home URL", func() bool { a, _, _ := h.shown(); return a == srv.URL+"/" })
	h.call(func() {
		h.b.navigateInput(h.b.cur(), "javascript:void(0)")
		fillUI(h.b)
		time.Sleep(300 * time.Millisecond) // the engine re-sends the old URL meanwhile: dropped
	})
	waitUntil(t, "address bar repaired", func() bool { a, _, _ := h.shown(); return a == srv.URL+"/" })
}

// TestNeonUIHugeURLAndTitle (finding 6): a page with a 1.5 MB URL and a
// 500 KB title does not freeze the chrome: the strings are clipped before
// they are shaped.
func TestNeonUIHugeURLAndTitle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<title>x</title><script>
history.replaceState(null, '', '#' + 'a'.repeat(1500000));
document.title = 'T'.repeat(500000);
</script>`)
	}))
	defer srv.Close()
	h := startUI(t, srv.URL+"/")
	waitUntil(t, "long title", func() bool { _, ti, _ := h.shown(); return strings.HasPrefix(ti, "TTTT") })
	waitUntil(t, "long URL", func() bool { a, _, _ := h.shown(); return strings.HasPrefix(a, srv.URL+"/#aaaa") })
	var d time.Duration
	var addrLen, titleLen int
	h.call(func() {
		start := time.Now()
		for i := 0; i < 3; i++ {
			h.b.dirtyCh, h.b.dirtyPg = true, true
			h.b.render()
		}
		d = time.Since(start) / 3
		addrLen, titleLen = len(h.b.addr), len([]rune(h.b.cur().title))
	})
	if addrLen > maxAddrDisplay+1 || titleLen > maxTitleDisplay+1 {
		t.Errorf("address %d runes, title %d runes", addrLen, titleLen)
	}
	if d > 300*time.Millisecond*raceSlowdown {
		t.Errorf("a chrome repaint takes %v", d)
	}
	// Enter on the unedited, clipped URL navigates to the full URL
	h.call(func() {
		tb := h.b.cur()
		if got := addrInput(tb, string(h.b.addr)); got != tb.url {
			t.Errorf("unedited clipped address navigates to %d bytes, want the full %d", len(got), len(tb.url))
		}
		if got := addrInput(tb, "example.com"); got != "example.com" {
			t.Errorf("edited input %q", got)
		}
	})
}
