package contentblock

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"browser/netload"
)

// TestLoaderRedirectAndRemoveParam: a $redirect rule answers the request
// locally (nothing dialled), a $removeparam rule makes the loader request
// the cleaned URL; both appear in the page's log.
func TestLoaderRedirectAndRemoveParam(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.RequestURI())
		mu.Unlock()
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	port := itoa(srv.Listener.Addr().(*net.TCPAddr).Port)
	var dials atomic.Int64
	s := New(Options{})
	b := NewBuilder()
	b.AddList("x", []byte("||ga.test^$script,redirect=google-analytics_analytics.js\n$removeparam=utm_source\n||plain.test^\n"))
	s.eng.Store(b.Build())
	l := &netload.Loader{Blocker: s, AllowPrivateNetwork: true}
	l.LookupIP = func(ctx context.Context, host string) ([]netipAddr, error) {
		dials.Add(1)
		return loopback(), nil
	}
	top := mustURL("http://page.test/")
	pg := s.NewPage(top, nil)
	ctx := WithPage(context.Background(), pg)
	u := mustURL("http://www.ga.test:" + port + "/analytics.js")
	resp, err := l.Fetch(ctx, netload.Request{URL: u, Dest: netload.DestScript, Initiator: top, TopLevel: top})
	if err != nil {
		t.Fatal(err)
	}
	if dials.Load() != 0 || !strings.Contains(string(resp.Body), "hitCallback") || resp.ContentType != "application/javascript" {
		t.Fatalf("redirect: dials %d type %q body %.40q", dials.Load(), resp.ContentType, resp.Body)
	}
	if resp.URL.String() != u.String() {
		t.Errorf("redirected response URL %s", resp.URL)
	}
	// an image cannot be answered by a script resource: plain block
	if _, err := l.Fetch(ctx, netload.Request{URL: mustURL("http://plain.test:" + port + "/a.png"), Dest: netload.DestImage, Initiator: top, TopLevel: top}); err == nil {
		t.Error("plain rule did not block")
	}
	clean := mustURL("http://fine.test:" + port + "/p?utm_source=news&id=7")
	resp, err = l.Fetch(ctx, netload.Request{URL: clean, Dest: netload.DestImage, Initiator: top, TopLevel: top})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := strings.Join(seen, " ")
	mu.Unlock()
	if got != "/p?id=7" || resp.URL.RawQuery != "id=7" {
		t.Errorf("removeparam: server saw %q, response URL %s", got, resp.URL)
	}
	// navigations too (no page yet)
	nav := mustURL("http://fine.test:" + port + "/article?utm_source=x")
	resp, err = l.Fetch(context.Background(), netload.Request{URL: nav, Dest: netload.DestDocument})
	if err != nil || resp.URL.RawQuery != "" {
		t.Errorf("navigation removeparam: %v %v", err, resp.URL)
	}
	log, n := pg.Log()
	if n < 3 || len(log) != int(n) {
		t.Fatalf("log: %d entries (%d)", len(log), n)
	}
	var acts []string
	for _, e := range log {
		acts = append(acts, e.Action.String()+":"+e.List)
	}
	want := "redirected:x blocked:x parameters removed:x allowed:"
	if strings.Join(acts, " ") != want {
		t.Errorf("log actions %q, want %q", strings.Join(acts, " "), want)
	}
	if log[0].Rule != "||ga.test^$script" || log[0].Redirect != "google-analytics_analytics.js" {
		t.Errorf("log[0] %+v", log[0])
	}
	if log[2].NewURL != "http://fine.test:"+port+"/p?id=7" || log[2].Rule != "$removeparam=utm_source" {
		t.Errorf("log[2] %+v", log[2])
	}
	if s.PageByID(pg.ID()) != pg || s.PageByID(pg.ID()+1) != nil {
		t.Error("PageByID")
	}
}

func TestPageLogBounded(t *testing.T) {
	s := New(Options{})
	pg := s.NewPage(mustURL("https://site.test/"), nil)
	for i := 0; i < maxLogEntries+50; i++ {
		pg.record(LogEntry{URL: "https://x.test/" + itoa(i+1) + strings.Repeat("a", 3000)})
	}
	log, n := pg.Log()
	if len(log) != maxLogEntries || n != maxLogEntries+50 {
		t.Fatalf("len %d n %d", len(log), n)
	}
	if !strings.HasPrefix(log[0].URL, "https://x.test/51a") || len(log[0].URL) != maxLogURL {
		t.Errorf("oldest kept %q…", log[0].URL[:20])
	}
}

func TestUserRules(t *testing.T) {
	dir := t.TempDir()
	s := New(Options{Dir: dir})
	pageReq := func(s *Service, raw string) bool {
		return blocks(s, raw, netload.DestScript, "https://news.test/")
	}
	if pageReq(s, "https://mine.test/x.js") {
		t.Fatal("blocked before the rule exists")
	}
	ch := s.WaitRebuilt()
	if err := s.AddUserRule("||mine.test^"); err != nil {
		t.Fatal(err)
	}
	<-ch
	if !pageReq(s, "https://mine.test/x.js") {
		t.Fatal("user rule not applied")
	}
	d := s.Engine().Check(&Request{URL: "https://mine.test/x.js", Type: TypeScript})
	if s.Engine().RuleList(d) != UserListID {
		t.Errorf("list %q", s.Engine().RuleList(d))
	}
	// adding it again changes nothing; the file holds it
	if err := s.AddUserRule("||mine.test^"); err != nil || s.UserRules() != "||mine.test^" {
		t.Errorf("rules %q", s.UserRules())
	}
	b, _ := os.ReadFile(filepath.Join(dir, userFile))
	if string(b) != "||mine.test^\n" {
		t.Errorf("file %q", b)
	}
	// a new service (next start) loads them; the cached engine includes them
	s2 := New(Options{Dir: dir})
	if s2.UserRules() != "||mine.test^" || !pageReq(s2, "https://mine.test/x.js") {
		t.Error("user rules not reloaded")
	}
	// a private window reads them but never writes
	s3 := New(Options{ReadOnlyDir: dir})
	if !pageReq(s3, "https://mine.test/x.js") {
		t.Error("private window lacks the user rules")
	}
	ch = s3.WaitRebuilt()
	s3.SetUserRules("")
	<-ch
	if pageReq(s3, "https://mine.test/x.js") {
		t.Error("private window kept a removed rule")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, userFile)); string(b) != "||mine.test^\n" {
		t.Errorf("private window wrote the file: %q", b)
	}
	if err := s.SetUserRules(strings.Repeat("||a.test^\n", MaxUserRuleLines+1)); err != ErrUserRulesTooLarge {
		t.Errorf("too large: %v", err)
	}
}

func TestCheckRules(t *testing.T) {
	text := "! my rules\n||ads.test^\r\nexample.com##.ad\n##.a:has-text(x)\n##+js(set, a, 1)\n||x.test^$csp=foo\n" +
		"||y.test^$redirect=nope.js\n/a(?=b)/\n##a{color:red}\n*\n||z.test^$domain=a..b\n\n" +
		"google.*##.ad\n||w.test^$removeparam=utm_source\n"
	got := CheckRules(text)
	want := []RuleStatus{RuleComment, RuleOK, RuleOK, RuleUnsupported, RuleUnsupported, RuleUnsupported,
		RuleUnsupported, RuleUnsupported, RuleError, RuleError, RuleError, RuleComment, RuleOK, RuleOK}
	if len(got) != len(want) {
		t.Fatalf("%d lines, want %d", len(got), len(want))
	}
	for i, g := range got {
		if g.Status != want[i] {
			t.Errorf("line %d %q: status %d (%s), want %d", g.Line, g.Text, g.Status, g.Message, want[i])
		}
		if (g.Status == RuleError || g.Status == RuleUnsupported) && g.Message == "" {
			t.Errorf("line %d: no message", g.Line)
		}
	}
	if d, sel, ok := CosmeticSelector("example.com##div.ad > img"); !ok || d != "example.com" || sel != "div.ad > img" {
		t.Errorf("CosmeticSelector: %q %q %v", d, sel, ok)
	}
	for _, bad := range []string{"example.com#@#.ad", "##.a:has-text(x)", "##a{}", "||a.test^"} {
		if _, _, ok := CosmeticSelector(bad); ok {
			t.Errorf("CosmeticSelector accepted %q", bad)
		}
	}
}
