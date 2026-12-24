package ui

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/platform"
	"browser/platform/headless"
)

func TestClassifyInput(t *testing.T) {
	cases := []struct {
		in   string
		kind InputKind
		url  string
		host string
	}{
		{"", InputEmpty, "about:blank", ""},
		{"https://example.com/a", InputURL, "https://example.com/a", ""},
		{"HTTP://x.org", InputURL, "HTTP://x.org", ""},
		{"about:blank", InputURL, "about:blank", ""},
		{"view-source:https://a.com", InputURL, "view-source:https://a.com", ""},
		{"example.com", InputURL, "https://example.com", ""},
		{"www.example.co.uk/path?q=1", InputURL, "https://www.example.co.uk/path?q=1", ""},
		{"go.dev", InputURL, "https://go.dev", ""},
		{"localhost", InputURL, "http://localhost", ""},
		{"localhost:8080/x", InputURL, "http://localhost:8080/x", ""},
		{"myhost:3000", InputURL, "http://myhost:3000", ""},
		{"192.168.1.1", InputURL, "http://192.168.1.1", ""},
		{"10.0.0.1:8080/admin", InputURL, "http://10.0.0.1:8080/admin", ""},
		{"::1", InputURL, "http://[::1]/", ""},
		{"intranet/", InputURL, "http://intranet/", ""},
		{"wiki/Main_Page", InputURL, "http://wiki/Main_Page", ""},
		{"golang tutorial", InputSearch, "", ""},
		{"what is 2+2?", InputSearch, "", ""},
		{"router", InputAmbiguous, "http://router", "router"},
		{"foo.bar", InputAmbiguous, "https://foo.bar", "foo.bar"},
		{"node.js", InputAmbiguous, "https://node.js", "node.js"},
		{"a@b", InputSearch, "", ""},
		{"<script>", InputSearch, "", ""},
	}
	for _, c := range cases {
		got := ClassifyInput(c.in)
		if got.Kind != c.kind || got.URL != c.url && c.url != "" || got.Host != c.host {
			t.Errorf("ClassifyInput(%q) = %+v, want kind %d url %q host %q", c.in, got, c.kind, c.url, c.host)
		}
	}
}

type fakeResolver struct {
	hosts map[string]bool
	delay time.Duration
	calls atomic.Int32
}

func (f *fakeResolver) LookupHost(ctx context.Context, host string) ([]string, error) {
	f.calls.Add(1)
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.hosts[host] {
		return []string{"10.1.2.3"}, nil
	}
	return nil, errors.New("no such host")
}

func TestResolveInput(t *testing.T) {
	r := &fakeResolver{hosts: map[string]bool{"router": true, "foo.bar": true}}
	ctx := context.Background()
	check := func(in, search, want string) {
		t.Helper()
		if got := ResolveInput(ctx, in, search, r, time.Second); got != want {
			t.Errorf("ResolveInput(%q) = %q, want %q", in, got, want)
		}
	}
	check("router", "", "http://router")
	check("foo.bar", "", "https://foo.bar")
	check("golang", "", "about:search?q=golang")
	check("baz.qux", SearchDDG, "https://html.duckduckgo.com/html/?q=baz.qux")
	check("two words", "https://s.example/?q=", "https://s.example/?q=two+words")
	check("example.com", "", "https://example.com")
	n := r.calls.Load()
	check("example.com", "", "https://example.com")
	if r.calls.Load() != n {
		t.Errorf("unambiguous input must not hit DNS")
	}
	// a slow resolver is cut off by the timeout and falls back to search
	slow := &fakeResolver{hosts: map[string]bool{"router": true}, delay: 5 * time.Second}
	start := time.Now()
	if got := ResolveInput(ctx, "router", "", slow, 50*time.Millisecond); got != "about:search?q=router" {
		t.Errorf("slow lookup: got %q", got)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("timeout not honored")
	}
}

func TestSearchFor(t *testing.T) {
	if got := SearchFor("a&b <c>", ""); got != "about:search?q=a%26b+%3Cc%3E" {
		t.Errorf("internal: %q", got)
	}
	if got := SearchFor("x", SearchInternal); !strings.HasPrefix(got, "about:search?q=") {
		t.Errorf("internal: %q", got)
	}
	if got := SearchFor("x y", SearchDDG); got != "https://html.duckduckgo.com/html/?q=x+y" {
		t.Errorf("ddg: %q", got)
	}
}

func TestAddressBarAmbiguousLookup(t *testing.T) {
	var queries []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		mu.Lock()
		queries = append(queries, q)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<title>Results for %s</title>", html.EscapeString(q))
	}))
	defer srv.Close()
	res := &fakeResolver{hosts: map[string]bool{}, delay: 250 * time.Millisecond}
	win := headless.New(800, 600)
	done := make(chan error, 1)
	go func() {
		done <- Run(Config{Window: win, Width: 800, Height: 530, SearchURL: srv.URL + "/search?q=", Resolver: res, Quiet: true})
	}()
	key := func(k, text string, m platform.Mods) {
		win.Inject(platform.KeyEvent{Key: k, Text: text, Mods: m, Down: true})
		win.Inject(platform.KeyEvent{Key: k, Mods: m})
	}
	typeText := func(s string) {
		for _, r := range s {
			key(string(r), string(r), 0)
		}
	}
	waitTitle := func(want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if strings.HasPrefix(win.Title(), want) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("title %q, want %q", win.Title(), want)
	}
	time.Sleep(100 * time.Millisecond)
	key("l", "l", accelMod())
	typeText("stale")
	key("Enter", "", 0)
	// editing the address while the lookup is pending drops its result
	key("l", "l", accelMod())
	typeText("x")
	key("Escape", "", 0)
	time.Sleep(700 * time.Millisecond)
	key("l", "l", accelMod())
	typeText("singleword")
	key("Enter", "", 0)
	waitTitle("Results for singleword")
	mu.Lock()
	got := append([]string(nil), queries...)
	mu.Unlock()
	for _, q := range got {
		if q == "stale" {
			t.Errorf("stale lookup result was used: %v", got)
		}
	}
	if res.calls.Load() < 2 {
		t.Errorf("resolver calls = %d", res.calls.Load())
	}
	key("q", "q", accelMod())
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Ctrl+Q did not quit")
	}
}
