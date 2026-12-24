package engine

import (
	"context"
	"encoding/base64"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
)

// basicServer serves "/..." behind Basic credentials user:pass, and
// "/open/..." without.
func basicServer(t *testing.T, realm string) (*httptest.Server, *atomic.Int32) {
	var denied atomic.Int32
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:pass"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/open/") {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<p id=x>open page</p><img src="`+html.EscapeString(r.URL.Query().Get("img"))+`">`)
			return
		}
		if r.Header.Get("Authorization") != want {
			denied.Add(1)
			w.Header().Set("WWW-Authenticate", `Basic realm="`+realm+`"`)
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(401)
			io.WriteString(w, "<p>401 body</p>")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<p>secret page</p>")
	}))
	t.Cleanup(srv.Close)
	return srv, &denied
}

type authUI struct {
	mu   sync.Mutex
	reqs []AuthRequest
	ans  func(AuthRequest) AuthResult
}

func (a *authUI) prompt(r AuthRequest) AuthResult {
	a.mu.Lock()
	a.reqs = append(a.reqs, r)
	f := a.ans
	a.mu.Unlock()
	if f == nil {
		return AuthResult{}
	}
	return f(r)
}

func (a *authUI) n() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.reqs)
}

func authTestPage(t *testing.T, ui *authUI) *testPage {
	l := netload.NewLoader()
	l.AllowPrivateNetwork = true
	return newTestPage(t, false, func(c *Config) {
		c.Loader = l
		if ui != nil {
			c.OnAuthPrompt = ui.prompt
		}
	})
}

func pageText(tp *testPage) string {
	var s string
	tp.do(func(d *Doc) { s = d.AgentText(nil, 1<<16) })
	return s
}

func TestHTTPAuthPromptNavigation(t *testing.T) {
	srv, _ := basicServer(t, "Router \u202eadmin")
	ui := &authUI{ans: func(r AuthRequest) AuthResult { return AuthResult{OK: true, Username: "user", Password: "pass"} }}
	tp := authTestPage(t, ui)
	tp.load(srv.URL + "/admin")
	if !strings.Contains(pageText(tp), "secret page") {
		t.Fatalf("text %q", pageText(tp))
	}
	if ui.n() != 1 {
		t.Fatalf("prompts = %d", ui.n())
	}
	r := ui.reqs[0]
	if r.Origin != srv.URL || r.Realm != "Router \u202eadmin" || r.Scheme != "Basic" || r.Dest != netload.DestDocument || r.Closed == nil {
		t.Errorf("request %+v", r)
	}
	if got := AuthRealmText(r.Realm); got != "Router admin" {
		t.Errorf("realm text %q", got)
	}
	// the session keeps the sign-in: no second prompt
	tp.load(srv.URL + "/other")
	if ui.n() != 1 || !strings.Contains(pageText(tp), "secret page") {
		t.Fatalf("second load: prompts %d text %q", ui.n(), pageText(tp))
	}
}

func TestHTTPAuthCancelShows401(t *testing.T) {
	srv, _ := basicServer(t, "r")
	ui := &authUI{}
	tp := authTestPage(t, ui)
	tp.load(srv.URL + "/x")
	if !strings.Contains(pageText(tp), "401 body") || ui.n() != 1 {
		t.Fatalf("prompts %d text %q", ui.n(), pageText(tp))
	}
	// a reload by the page right after the cancel stays quiet...
	tp.do(func(d *Doc) { d.ds.p.navigate(navRequest{url: srv.URL + "/x", pageInit: true}) })
	tp.idle()
	if ui.n() != 1 {
		t.Fatalf("prompted again after cancel: %d", ui.n())
	}
	// ...the user's own navigation asks again
	tp.load(srv.URL + "/x")
	if ui.n() != 2 {
		t.Fatalf("user navigation: prompts %d", ui.n())
	}
}

func TestHTTPAuthNoUIConsoleMessage(t *testing.T) {
	srv, _ := basicServer(t, "r")
	tp := authTestPage(t, nil)
	tp.load(srv.URL + "/x")
	if !strings.Contains(pageText(tp), "401 body") {
		t.Fatalf("text %q", pageText(tp))
	}
	found := false
	for _, l := range tp.logs.get("warning ") {
		if strings.Contains(l, "HTTP authentication requested by "+srv.URL) {
			found = true
		}
	}
	if !found {
		t.Errorf("no console message: %v", tp.logs.get(""))
	}
}

func TestHTTPAuthRateLimit(t *testing.T) {
	p := &Page{quit: make(chan struct{})}
	p.cfg.OnAuthPrompt = func(r AuthRequest) AuthResult { return AuthResult{OK: true, Username: "u", Password: "p"} }
	ctx := context.Background()
	shown := 0
	for i := 0; i < 30; i++ {
		ap := &netload.AuthPrompt{Origin: "http://h" + string(rune('a'+i%26)) + ".test", Realm: "r"}
		if p.httpAuthPrompt(ctx, ap).OK {
			shown++
		}
	}
	if shown != authPerMinute {
		t.Fatalf("shown %d, want %d", shown, authPerMinute)
	}
	// concurrent prompts for one server share one dialog
	p2 := &Page{quit: make(chan struct{})}
	var calls atomic.Int32
	release := make(chan struct{})
	p2.cfg.OnAuthPrompt = func(r AuthRequest) AuthResult {
		calls.Add(1)
		<-release
		return AuthResult{OK: true, Username: "u", Password: "p"}
	}
	var wg sync.WaitGroup
	var oks atomic.Int32
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if p2.httpAuthPrompt(ctx, &netload.AuthPrompt{Origin: "http://same.test", Realm: "r"}).OK {
				oks.Add(1)
			}
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 || oks.Load() != 3 {
		t.Fatalf("calls %d oks %d", calls.Load(), oks.Load())
	}
	// a closed page ends a waiting prompt
	p3 := &Page{quit: make(chan struct{})}
	p3.cfg.OnAuthPrompt = func(r AuthRequest) AuthResult {
		<-r.Closed
		return AuthResult{}
	}
	done := make(chan bool)
	go func() { done <- p3.httpAuthPrompt(ctx, &netload.AuthPrompt{Origin: "http://x.test"}).OK }()
	time.Sleep(50 * time.Millisecond)
	close(p3.quit)
	select {
	case ok := <-done:
		if ok {
			t.Fatal("closed page prompt answered OK")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("prompt outlived the page")
	}
}

func TestHTTPAuthCrossOriginImageSilent(t *testing.T) {
	srv, denied := basicServer(t, "r")
	// a page on another origin (same server, other host name) embeds an
	// image from the protected server: no prompt
	other := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	ui := &authUI{ans: func(r AuthRequest) AuthResult { return AuthResult{OK: true, Username: "user", Password: "pass"} }}
	tp := authTestPage(t, ui)
	tp.load(other + "/open/page?img=" + url.QueryEscape(srv.URL+"/img.png"))
	if !strings.Contains(pageText(tp), "open page") {
		t.Fatalf("text %q", pageText(tp))
	}
	deadline := time.Now().Add(5 * time.Second)
	for denied.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond) // the image request was made
	}
	if denied.Load() == 0 {
		t.Fatal("image not requested")
	}
	if ui.n() != 0 {
		t.Fatalf("prompted for a subresource: %+v", ui.reqs)
	}
}
