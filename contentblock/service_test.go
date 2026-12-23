package contentblock

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
)

const testEasyList = `[Adblock Plus 2.0]
! Title: Test EasyList
! Expires: 2 days
||ads.test^
##.ad-box
`

const testPrivacy = `! Title: Test Privacy
||tracker.test^$third-party
`

type fakeFetch struct {
	mu    sync.Mutex
	calls map[string]int
	body  map[string]string
	fail  map[string]bool
}

func (f *fakeFetch) fetch(ctx context.Context, u string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[u]++
	if f.fail[u] {
		return nil, errors.New("boom")
	}
	b, ok := f.body[u]
	if !ok {
		return nil, errors.New("404")
	}
	return []byte(b), nil
}

func (f *fakeFetch) count(u string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[u]
}

func listURL(id string) string { l, _ := LookupList(id); return l.URL }

func newFake() *fakeFetch {
	return &fakeFetch{body: map[string]string{listURL("easylist"): testEasyList, listURL("easyprivacy"): testPrivacy}}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func blocks(s *Service, raw string, dest netload.Destination, top string) bool {
	u, _ := url.Parse(raw)
	tu, _ := url.Parse(top)
	return s.Block(context.Background(), &netload.Request{URL: u, Dest: dest, Initiator: tu, TopLevel: tu}, u, netload.BlockFetch)
}

func TestServiceDownloadPersistReload(t *testing.T) {
	dir := t.TempDir()
	ff := newFake()
	s := New(Options{Dir: dir, Fetch: ff.fetch})
	// the starter list works before any download
	if !blocks(s, "https://securepubads.g.doubleclick.net/tag/js/gpt.js", netload.DestScript, "https://news.example/") {
		t.Fatal("starter list does not block doubleclick")
	}
	if blocks(s, "https://ads.test/x.js", netload.DestScript, "https://news.example/") {
		t.Fatal("blocked before download")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	waitFor(t, "lists downloaded and built", func() bool {
		return blocks(s, "https://ads.test/x.js", netload.DestScript, "https://news.example/") &&
			blocks(s, "https://tracker.test/p.gif", netload.DestImage, "https://news.example/")
	})
	st := s.Status()
	if st.Storage != "profile" || len(st.Lists) != len(Catalog) {
		t.Fatalf("status %+v", st)
	}
	for _, l := range st.Lists {
		if l.ID == "easylist" && (!l.Enabled || l.Network != 1 || l.Cosmetic != 1 || l.Updated.IsZero() || !l.Stored) {
			t.Errorf("easylist status %+v", l)
		}
		if l.ID == "peterlowe" && l.Enabled {
			t.Errorf("peterlowe enabled by default")
		}
	}
	waitFor(t, "engine cache written", func() bool {
		_, err := os.Stat(filepath.Join(dir, engineFile))
		return err == nil
	})
	cancel()
	// a new Service loads the cache without downloading or parsing
	ff2 := newFake()
	s2 := New(Options{Dir: dir, Fetch: ff2.fetch})
	if !blocks(s2, "https://ads.test/x.js", netload.DestScript, "https://news.example/") {
		t.Fatal("cached engine not loaded")
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	s2.Start(ctx2)
	time.Sleep(50 * time.Millisecond)
	if n := ff2.count(listURL("easylist")); n != 0 {
		t.Errorf("fresh list downloaded again (%d)", n)
	}
	// a private window reads the regular profile's copies and writes nothing
	before := dirSnapshot(t, dir)
	ff3 := newFake()
	s3 := New(Options{ReadOnlyDir: dir, Fetch: ff3.fetch})
	if !blocks(s3, "https://ads.test/x.js", netload.DestScript, "https://news.example/") {
		t.Fatal("private: regular profile's engine not used")
	}
	if s3.Status().Storage != "read-only" {
		t.Error("storage mode")
	}
	s3.SetPolicy(Policy{Enabled: true, Lists: []string{"easylist", "easyprivacy", "peterlowe"}})
	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	ff3.mu.Lock()
	ff3.body[listURL("peterlowe")] = "||lowe.test^\n"
	ff3.mu.Unlock()
	s3.Start(ctx3)
	waitFor(t, "private download in memory", func() bool {
		return blocks(s3, "https://lowe.test/a", netload.DestImage, "https://news.example/")
	})
	if !blocks(s3, "https://ads.test/x.js", netload.DestScript, "https://news.example/") {
		t.Error("private: lost the read-only lists after adding one")
	}
	if after := dirSnapshot(t, dir); after != before {
		t.Errorf("private window wrote to the profile:\n%s\n---\n%s", before, after)
	}
}

func dirSnapshot(t *testing.T, dir string) string {
	var b strings.Builder
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			b.WriteString(p + " " + fi.ModTime().String() + "\n")
		}
		return nil
	})
	return b.String()
}

func TestServiceRetryAndExpiry(t *testing.T) {
	var now atomic.Int64
	now.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()) }
	ff := newFake()
	ff.fail = map[string]bool{listURL("easyprivacy"): true}
	s := New(Options{Fetch: ff.fetch, Now: clock})
	next := s.updateDue(context.Background())
	if ff.count(listURL("easylist")) != 1 || ff.count(listURL("easyprivacy")) != 1 {
		t.Fatalf("first update: %v", ff.calls)
	}
	if d := next.Sub(clock()); d != time.Hour {
		t.Errorf("retry after failure in %v, want 1h", d)
	}
	st := s.Status()
	for _, l := range st.Lists {
		if l.ID == "easyprivacy" && l.Error == "" {
			t.Error("error not reported")
		}
	}
	// the list expires after 2 days (its header)
	s.mu.Lock()
	due := s.dueAtLocked("easylist")
	s.mu.Unlock()
	if d := due.Sub(clock()); d != 48*time.Hour {
		t.Errorf("easylist due in %v, want 48h", d)
	}
	now.Add(int64(2 * time.Hour))
	s.updateDue(context.Background())
	if ff.count(listURL("easyprivacy")) != 2 || ff.count(listURL("easylist")) != 1 {
		t.Errorf("second update: %v", ff.calls)
	}
	s.mu.Lock()
	f := s.meta["easyprivacy"].Failures
	s.mu.Unlock()
	if f != 2 || retryDelay(2) != 2*time.Hour || retryDelay(10) != 24*time.Hour {
		t.Errorf("backoff: failures %d", f)
	}
	if expiry(1) != minExpiry || expiry(10000) != maxExpiry || expiry(0) != defaultExpiry {
		t.Error("expiry bounds")
	}
	// disabled: no downloads
	s.SetPolicy(Policy{Enabled: false})
	now.Add(int64(30 * 24 * time.Hour))
	s.updateDue(context.Background())
	if ff.count(listURL("easylist")) != 1 {
		t.Error("downloaded while disabled")
	}
}

func TestServiceRejectsNonLists(t *testing.T) {
	ff := newFake()
	ff.body[listURL("easylist")] = "<!DOCTYPE html><html>error</html>"
	s := New(Options{Fetch: ff.fetch})
	s.updateDue(context.Background())
	for _, l := range s.Status().Lists {
		if l.ID == "easylist" && (l.Error == "" || l.Stored) {
			t.Errorf("html page accepted as list: %+v", l)
		}
	}
}

func TestServicePageAndPolicy(t *testing.T) {
	b := NewBuilder()
	s := New(Options{})
	_ = b
	top, _ := url.Parse("https://news.example/article")
	pg := s.NewPage(top, nil)
	ctx := WithPage(context.Background(), pg)
	u, _ := url.Parse("https://stats.g.doubleclick.net/x")
	req := &netload.Request{URL: u, Dest: netload.DestImage, Initiator: top, TopLevel: top}
	if !s.Block(ctx, req, u, netload.BlockFetch) || pg.Blocked() != 1 {
		t.Fatalf("not blocked/counted: %d", pg.Blocked())
	}
	// preconnects are refused but not counted
	if !s.Block(ctx, req, u, netload.BlockPreconnect) || pg.Blocked() != 1 {
		t.Fatalf("preconnect: %d", pg.Blocked())
	}
	// first-party requests to the tracker's own site are not blocked by
	// $third-party rules
	own, _ := url.Parse("https://www.doubleclick.net/")
	if s.Block(context.Background(), &netload.Request{URL: u, Dest: netload.DestImage, Initiator: own, TopLevel: own}, u, netload.BlockFetch) {
		t.Error("first-party request blocked")
	}
	// per-site disable
	s.SetPolicy(Policy{Enabled: true, EnabledFor: func(t *url.URL) bool { return t.Hostname() != "news.example" }})
	pg2 := s.NewPage(top, nil)
	if pg2.Enabled() || s.Block(WithPage(context.Background(), pg2), req, u, netload.BlockFetch) {
		t.Error("blocked on a disabled site")
	}
	other, _ := url.Parse("https://other.example/")
	if !blocks(s, u.String(), netload.DestImage, other.String()) {
		t.Error("not blocked on another site")
	}
	// global off
	s.SetPolicy(Policy{Enabled: false})
	if blocks(s, u.String(), netload.DestImage, other.String()) {
		t.Error("blocked while disabled")
	}
}

func TestServiceDocumentRules(t *testing.T) {
	s := New(Options{})
	b := NewBuilder()
	b.AddList("x", []byte("||evil.test^$document\n||ads.test^\n"))
	s.eng.Store(b.Build())
	nav := func(raw string) bool {
		u, _ := url.Parse(raw)
		return s.Block(context.Background(), &netload.Request{URL: u, Dest: netload.DestDocument}, u, netload.BlockFetch)
	}
	if !nav("https://www.evil.test/") {
		t.Error("$document rule did not block the navigation")
	}
	if nav("https://ads.test/") {
		t.Error("plain rule blocked a top-level navigation")
	}
	if f := s.DocumentFilter(mustURL("https://evil.test/")); f != "evil.test" {
		t.Errorf("filter %q", f)
	}
	s.AllowDocument("www.evil.test")
	if nav("https://www.evil.test/") {
		t.Error("proceed did not let the navigation through")
	}
}

func mustURL(s string) *url.URL { u, _ := url.Parse(s); return u }

// TestLoaderNeverDials checks the netload integration: a blocked request
// fails with ErrBlockedByClient without reaching the server, also on a
// redirect hop, for preconnects and for WebSockets.
func TestLoaderNeverDials(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://ads.blocked.test/x", http.StatusFound)
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	addr := srv.Listener.Addr().(*net.TCPAddr)
	var dials atomic.Int64
	s := New(Options{})
	b := NewBuilder()
	b.AddList("x", []byte("||blocked.test^\n"))
	s.eng.Store(b.Build())
	l := &netload.Loader{Blocker: s, AllowPrivateNetwork: true}
	l.LookupIP = func(ctx context.Context, host string) ([]netipAddr, error) {
		dials.Add(1)
		return loopback(), nil
	}
	_ = addr
	top := mustURL("http://page.test/")
	u := mustURL("http://ads.blocked.test:" + itoa(addr.Port) + "/x.js")
	_, err := l.Fetch(context.Background(), netload.Request{URL: u, Dest: netload.DestScript, Initiator: top, TopLevel: top})
	if !errors.Is(err, netload.ErrBlockedByClient) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "ERR_BLOCKED_BY_CLIENT") {
		t.Errorf("error text %q", err)
	}
	if hits.Load() != 0 || dials.Load() != 0 {
		t.Fatalf("blocked request reached the network: hits %d lookups %d", hits.Load(), dials.Load())
	}
	// a redirect to a blocked host stops at the redirect
	ok := mustURL("http://fine.test:" + itoa(addr.Port) + "/redirect")
	_, err = l.Fetch(context.Background(), netload.Request{URL: ok, Dest: netload.DestImage, Initiator: top, TopLevel: top})
	if !errors.Is(err, netload.ErrBlockedByClient) || hits.Load() != 1 {
		t.Fatalf("redirect: err %v hits %d", err, hits.Load())
	}
	// preconnect and DNS prefetch
	before := dials.Load()
	if err := l.Preconnect(context.Background(), netload.Request{URL: u, Initiator: top, TopLevel: top}); !errors.Is(err, netload.ErrBlockedByClient) {
		t.Errorf("preconnect err %v", err)
	}
	if err := l.PrefetchDNS(context.Background(), netload.Request{URL: u, Initiator: top, TopLevel: top}); !errors.Is(err, netload.ErrBlockedByClient) {
		t.Errorf("dns prefetch err %v", err)
	}
	if dials.Load() != before {
		t.Error("preconnect resolved a blocked host")
	}
	// WebSocket
	ws := mustURL("ws://ads.blocked.test:" + itoa(addr.Port) + "/sock")
	if _, err := l.DialWebSocket(context.Background(), netload.WebSocketRequest{URL: ws, Initiator: top, TopLevel: top}); !errors.Is(err, netload.ErrBlockedByClient) {
		t.Errorf("websocket err %v", err)
	}
	if hits.Load() != 1 || dials.Load() != before {
		t.Error("websocket reached the network")
	}
}

type netipAddr = netip.Addr

func loopback() []netip.Addr { return []netip.Addr{netip.MustParseAddr("127.0.0.1")} }
