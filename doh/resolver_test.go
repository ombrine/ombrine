package doh

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"log"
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

// testDoH is a local DNS over HTTPS server answering from a zone.
type testDoH struct {
	srv     *httptest.Server
	mu      sync.Mutex
	zone    map[string][]testRR // "name/type" -> records; missing name -> NXDOMAIN
	names   map[string]bool
	queries atomic.Int64
	methods map[string]int
	mode    atomic.Value // "", "redirect", "html", "500", "slow"
}

func newTestDoH(t *testing.T) *testDoH {
	t.Helper()
	d := &testDoH{zone: map[string][]testRR{}, names: map[string]bool{}, methods: map[string]int{}}
	d.mode.Store("")
	d.srv = httptest.NewUnstartedServer(http.HandlerFunc(d.serve))
	d.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	d.srv.EnableHTTP2 = true
	d.srv.StartTLS()
	t.Cleanup(d.srv.Close)
	return d
}

func (d *testDoH) add(name string, typ uint16, ttl uint32, data []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	k := name + "/" + itoa(int(typ))
	d.zone[k] = append(d.zone[k], testRR{name: name, typ: typ, ttl: ttl, data: data})
	d.names[name] = true
}

func (d *testDoH) serve(w http.ResponseWriter, r *http.Request) {
	d.queries.Add(1)
	d.mu.Lock()
	d.methods[r.Method+" "+r.Proto]++
	d.mu.Unlock()
	switch d.mode.Load().(string) {
	case "redirect":
		http.Redirect(w, r, "http://portal.example/login", http.StatusFound)
		return
	case "html":
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html>Sign in to the Wi-Fi</html>")
		return
	case "500":
		http.Error(w, "oops", 500)
		return
	case "slow":
		select {
		case <-r.Context().Done():
		case <-time.After(20 * time.Second):
		}
		return
	}
	if r.Header.Get("Accept") != "application/dns-message" || r.Header.Get("User-Agent") != "" || r.Header.Get("Cookie") != "" {
		http.Error(w, "bad headers", 400)
		return
	}
	var q []byte
	if r.Method == http.MethodGet {
		var err error
		if q, err = base64.RawURLEncoding.DecodeString(r.URL.Query().Get("dns")); err != nil {
			http.Error(w, "bad dns", 400)
			return
		}
	} else {
		if r.Header.Get("Content-Type") != "application/dns-message" {
			http.Error(w, "bad type", 415)
			return
		}
		q, _ = io.ReadAll(io.LimitReader(r.Body, 65536))
	}
	m, err := ParseMessage(q)
	if err != nil || len(m.Questions) != 1 {
		http.Error(w, "bad query", 400)
		return
	}
	qq := m.Questions[0]
	name := strings.ToLower(qq.Name)
	d.mu.Lock()
	rrs, known := d.zone[name+"/"+itoa(int(qq.Type))], d.names[name]
	d.mu.Unlock()
	rcode := RCodeSuccess
	if !known {
		rcode = RCodeNXDomain
	}
	w.Header().Set("Content-Type", "application/dns-message")
	w.Write(buildResponse(t0{}, q, rcode, rrs))
}

// t0 satisfies testing.TB for buildResponse inside the handler (the
// query was already parsed, so it cannot fail).
type t0 struct{ testing.TB }

func (t0) Fatal(...any) {}

// server is the test server as a provider: named example.com (its
// certificate's name), reached through a bootstrap address.
func (d *testDoH) server(t *testing.T, get bool) Server {
	_, port, _ := net.SplitHostPort(d.srv.Listener.Addr().String())
	tmpl := "https://example.com:" + port + "/dns-query"
	if get {
		tmpl += "{?dns}"
	}
	return Server{Name: "Test DNS", Template: tmpl, Bootstrap: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}
}

func (d *testDoH) roots() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(d.srv.Certificate())
	return p
}

// sysResolver is a fake system resolver recording its lookups.
type sysResolver struct {
	mu    sync.Mutex
	names []string
	fail  bool
}

func (s *sysResolver) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	s.mu.Lock()
	s.names = append(s.names, host)
	s.mu.Unlock()
	if s.fail {
		return nil, &net.DNSError{Err: "no network", Name: host}
	}
	return []netip.Addr{netip.MustParseAddr("198.51.100.1")}, nil
}

func (s *sysResolver) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.names...)
}

func newTestResolver(t *testing.T, d *testDoH, mode string, get bool, sys *sysResolver) *Resolver {
	t.Helper()
	r, err := New(Config{Mode: mode, Server: d.server(t, get), ECH: true, System: sys.lookup, RootCAs: d.roots(),
		NoSearchDomains: true, SystemDomains: []string{"corp.example"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r
}

func TestResolveOverHTTP2(t *testing.T) {
	for _, get := range []bool{false, true} {
		d := newTestDoH(t)
		d.add("www.example.test", TypeA, 300, []byte{192, 0, 2, 10})
		d.add("www.example.test", TypeAAAA, 200, netip.MustParseAddr("2001:db8::10").AsSlice())
		d.add("www.example.test", TypeHTTPS, 100, sampleHTTPS())
		sys := &sysResolver{}
		r := newTestResolver(t, d, ModeStrict, get, sys)
		res, err := r.Resolve(context.Background(), "WWW.Example.Test.")
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Addrs) != 2 || res.TTL != 100*time.Second || !ValidECHConfigList(res.ECHConfigList) {
			t.Fatalf("resolution %+v", res)
		}
		if strings.Join(res.ALPN, ",") != "h3,h2,http/1.1" {
			t.Fatalf("ALPN %v", res.ALPN)
		}
		if len(sys.asked()) != 0 {
			t.Fatalf("system resolver asked %v", sys.asked())
		}
		d.mu.Lock()
		want := "POST HTTP/2.0"
		if get {
			want = "GET HTTP/2.0"
		}
		if d.methods[want] != 3 {
			t.Errorf("requests %v, want 3 %s", d.methods, want)
		}
		d.mu.Unlock()
	}
}

func TestResolveHintsOnly(t *testing.T) {
	d := newTestDoH(t)
	d.add("hints.test", TypeHTTPS, 60, sampleHTTPS())
	r := newTestResolver(t, d, ModeStrict, true, &sysResolver{})
	res, err := r.Resolve(context.Background(), "hints.test")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Addrs) != 2 {
		t.Fatalf("addresses from the hints: %v", res.Addrs)
	}
}

func TestResolveLocalNamesUseSystem(t *testing.T) {
	d := newTestDoH(t)
	sys := &sysResolver{}
	r := newTestResolver(t, d, ModeStrict, true, sys)
	for _, h := range []string{"printer", "nas.local", "router.lan", "app.corp.example", "x.home.arpa", "db.internal"} {
		if _, err := r.Resolve(context.Background(), h); err != nil {
			t.Fatalf("%s: %v", h, err)
		}
	}
	if n := len(sys.asked()); n != 6 || d.queries.Load() != 0 {
		t.Fatalf("system lookups %v, DoH queries %d", sys.asked(), d.queries.Load())
	}
	if r.UsesSystem("notcorp.example") || r.UsesSystem("example.com") {
		t.Fatal("suffix match is not label-aligned")
	}
}

func TestResolveNotFound(t *testing.T) {
	d := newTestDoH(t)
	d.add("v4only.test", TypeA, 60, []byte{192, 0, 2, 1})
	sys := &sysResolver{}
	strict := newTestResolver(t, d, ModeStrict, true, sys)
	_, err := strict.Resolve(context.Background(), "missing.test")
	var de *net.DNSError
	if !errors.As(err, &de) || !de.IsNotFound {
		t.Fatalf("strict NXDOMAIN: %v", err)
	}
	if res, err := strict.Resolve(context.Background(), "v4only.test"); err != nil || len(res.Addrs) != 1 {
		t.Fatalf("A only: %v %v", res, err)
	}
	if len(sys.asked()) != 0 {
		t.Fatalf("strict mode asked the system resolver: %v", sys.asked())
	}
	// fallback: a working server's NXDOMAIN is the answer too; asking the
	// system resolver would undo a filtering provider's block and send
	// the name in clear. Company names go there by domain (UsesSystem).
	fb := newTestResolver(t, d, ModeFallback, true, sys)
	if _, err := fb.Resolve(context.Background(), "blocked-malware.test"); !errors.As(err, &de) || !de.IsNotFound {
		t.Fatalf("fallback NXDOMAIN: %v", err)
	}
	if _, err := fb.Resolve(context.Background(), "v4only.test"); err != nil {
		t.Fatal(err)
	}
	if len(sys.asked()) != 0 {
		t.Fatalf("fallback mode asked the system resolver after an answer: %v", sys.asked())
	}
	if res, err := fb.Resolve(context.Background(), "intranet.corp.example"); err != nil || len(res.Addrs) != 1 || len(sys.asked()) != 1 {
		t.Fatalf("configured company domain: %v %v %v", res, err, sys.asked())
	}
}

func TestResolveStrictFailures(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		captive bool
		sysFail bool
	}{
		{"redirect", true, true},
		{"html", true, true},
		{"500", true, false}, // network resolver works: sign-in or blocking
		{"500", false, true}, // nothing works: offline
	} {
		d := newTestDoH(t)
		d.mode.Store(tc.mode)
		sys := &sysResolver{fail: tc.sysFail}
		r := newTestResolver(t, d, ModeStrict, true, sys)
		_, err := r.Resolve(context.Background(), "www.example.test")
		var se *netload.SecureDNSError
		if !errors.As(err, &se) || se.Captive != tc.captive || se.Provider != "Test DNS" {
			t.Fatalf("%s (system fails %v): %v (captive %v)", tc.mode, tc.sysFail, err, se != nil && se.Captive)
		}
		for _, n := range sys.asked() {
			if n == "www.example.test" {
				t.Fatalf("strict mode leaked the name to the system resolver")
			}
		}
		if st := r.Status(); st.LastErr == "" || st.Failures != 1 {
			t.Fatalf("status %+v", st)
		}
		// the user signs in to the network: the system resolver for a while
		r.Bypass(time.Minute)
		if _, err := r.Resolve(context.Background(), "www.example.test"); err != nil && !tc.sysFail {
			t.Fatalf("bypass: %v", err)
		}
	}
}

// Answers from the sign-in network's resolver must not outlive the
// bypass: it flushes the network state when it starts, when the user
// resumes and when it expires, and its answers carry its remaining time.
func TestBypassFlushes(t *testing.T) {
	d := newTestDoH(t)
	sys := &sysResolver{}
	var flushes atomic.Int32
	r, err := New(Config{Mode: ModeStrict, Server: d.server(t, false), System: sys.lookup, RootCAs: d.roots(),
		NoSearchDomains: true})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var _ netload.FlushNotifier = r
	r.SetFlush(func() { flushes.Add(1) })
	r.Bypass(time.Minute)
	if flushes.Load() != 1 {
		t.Fatalf("bypass start: %d flushes", flushes.Load())
	}
	res, err := r.Resolve(context.Background(), "portal.example.test")
	if err != nil || res.TTL <= 0 || res.TTL > time.Minute {
		t.Fatalf("bypass answer: %+v %v", res, err)
	}
	r.Bypass(0) // "Resume secure DNS now"
	if flushes.Load() != 2 {
		t.Fatalf("resume: %d flushes", flushes.Load())
	}
	r.Bypass(30 * time.Millisecond)
	deadline := time.Now().Add(5 * time.Second)
	for flushes.Load() < 4 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if flushes.Load() != 4 {
		t.Fatalf("expiry: %d flushes", flushes.Load())
	}
}

func TestResolveFallbackOnFailure(t *testing.T) {
	d := newTestDoH(t)
	d.mode.Store("500")
	sys := &sysResolver{}
	r := newTestResolver(t, d, ModeFallback, true, sys)
	for range 3 {
		if res, err := r.Resolve(context.Background(), "www.example.test"); err != nil || len(res.Addrs) != 1 {
			t.Fatalf("fallback: %v %v", res, err)
		}
	}
	// the server failed once; the next lookups skip it for a while
	if q := d.queries.Load(); q > 3 {
		t.Fatalf("%d DoH requests; the server should be skipped after a failure", q)
	}
	if st := r.Status(); st.Fallbacks != 3 {
		t.Fatalf("status %+v", st)
	}
}

func TestResolveTimeoutBounded(t *testing.T) {
	d := newTestDoH(t)
	d.mode.Store("slow")
	r := newTestResolver(t, d, ModeFallback, false, &sysResolver{})
	start := time.Now()
	if _, err := r.Resolve(context.Background(), "slow.test"); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el > fallbackTimeout+2*time.Second {
		t.Fatalf("fallback took %v", el)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	strict := newTestResolver(t, d, ModeStrict, false, &sysResolver{})
	if _, err := strict.Resolve(ctx, "slow2.test"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled lookup: %v", err)
	}
}

// TestLoaderOverDoH loads a page through netload with the resolver
// installed: the page's name is answered by the DoH server.
func TestLoaderOverDoH(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "hello over DoH") }))
	defer page.Close()
	_, port, _ := net.SplitHostPort(page.Listener.Addr().String())
	d := newTestDoH(t)
	d.add("site.example.test", TypeA, 60, []byte{127, 0, 0, 1})
	r := newTestResolver(t, d, ModeStrict, true, &sysResolver{fail: true})
	l := netload.NewLoader()
	l.Net = netload.NewNetworkState(false)
	l.Net.SetResolver(r)
	u, _ := url.Parse("http://site.example.test:" + port + "/")
	resp, err := l.Fetch(context.Background(), netload.Request{URL: u})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Body) != "hello over DoH" {
		t.Fatalf("body %q", resp.Body)
	}
	u2, _ := url.Parse("http://missing.example.test:" + port + "/")
	if _, err := l.Fetch(context.Background(), netload.Request{URL: u2}); err == nil || !strings.Contains(err.Error(), "no such host") {
		t.Fatalf("missing host: %v", err)
	}
}

func TestPrefs(t *testing.T) {
	p := ParsePrefs([]byte(`{"mode":"strict","provider":"nextdns","nextdnsID":"abc123","bootstrap":["1.2.3.4","nope"],"systemDomains":["Corp.Example.","bad name",""]}`))
	if p.Mode != ModeStrict || p.Provider != "nextdns" || len(p.Bootstrap) != 1 || len(p.SystemDomains) != 1 || p.SystemDomains[0] != "corp.example" {
		t.Fatalf("parsed %+v", p)
	}
	s, err := p.Server()
	if err != nil || s.Template != "https://dns.nextdns.io/abc123" || len(s.Bootstrap) == 0 {
		t.Fatalf("server %+v %v", s, err)
	}
	if _, err := (Prefs{Mode: ModeStrict, Provider: "nextdns"}).Server(); err == nil {
		t.Fatal("NextDNS without an ID accepted")
	}
	if ParsePrefs([]byte(`{"mode":"bogus","provider":"evil","nextdnsID":"../x"}`)).Mode != ModeOff {
		t.Fatal("bad mode accepted")
	}
	if p := ParsePrefs([]byte(`garbage`)); p.Mode != ModeOff || p.Provider != "cloudflare" {
		t.Fatalf("garbage: %+v", p)
	}
	for _, ok := range []string{"https://dns.example/dns-query", "https://dns.example/q{?dns}", "https://dns.example/q?a=b{&dns}", "https://10.0.0.1:8443/dns-query"} {
		if _, err := ParseTemplate(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://dns.example/dns-query", "https://user:pw@dns.example/", "https://dns.example/{?dns,x}", "https:///x", "https://dns.example/q?a=b{?dns}", "https://dns.example/q{&dns}", "javascript:alert(1)", "https://dns.example/#frag"} {
		if _, err := ParseTemplate(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	for _, pr := range Providers {
		if _, err := ParseTemplate(strings.ReplaceAll(pr.Template, "{id}", "abc")); err != nil {
			t.Errorf("provider %s: %v", pr.ID, err)
		}
		for _, b := range pr.Bootstrap {
			netip.MustParseAddr(b)
		}
	}
}

func TestParseSearchDomains(t *testing.T) {
	got := parseSearchDomains("# comment\nnameserver 192.168.1.1\nsearch corp.example.com Lab.Example.\ndomain home.example\nsearch bad..name\n")
	if strings.Join(got, ",") != "corp.example.com,lab.example,home.example" {
		t.Fatalf("got %v", got)
	}
}

// The search domains come from the network (DHCP): comments are not
// domains, public suffixes are dropped, and strict mode ignores them.
func TestSearchDomainsFromNetwork(t *testing.T) {
	got := parseSearchDomains("search corp.example.com com # org net\ndomain bank.example ; comment\nsearch co.uk github.io corp\n")
	if strings.Join(got, ",") != "corp.example.com,bank.example,corp" {
		t.Fatalf("got %v", got)
	}
	conf := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(conf, []byte("search corp.example.com com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := resolvConf
	resolvConf = conf
	defer func() { resolvConf = old }()
	d := newTestDoH(t)
	for _, mode := range []string{ModeStrict, ModeFallback} {
		r, err := New(Config{Mode: mode, Server: d.server(t, false), System: (&sysResolver{}).lookup})
		if err != nil {
			t.Fatal(err)
		}
		if r.UsesSystem("www.example.com") {
			t.Errorf("%s: a public suffix search domain routes names to the system resolver", mode)
		}
		if got, want := r.UsesSystem("www.corp.example.com"), mode == ModeFallback; got != want {
			t.Errorf("%s: search domain used = %v, want %v", mode, got, want)
		}
		r.Close()
	}
}

// The address bar's host check (netload.HostProber): in strict mode a
// single word is searched for, never sent to the system resolver; names
// with a dot, the user's domains and the sign-in bypass are looked up.
func TestMayProbe(t *testing.T) {
	d := newTestDoH(t)
	sys := &sysResolver{}
	strict := newTestResolver(t, d, ModeStrict, true, sys) // SystemDomains: corp.example
	var _ netload.HostProber = strict
	for host, want := range map[string]bool{
		"weather": false, "Weather.": false, "www.example.test": true, "nas.lan": true,
	} {
		if got := strict.MayProbe(host); got != want {
			t.Errorf("strict MayProbe(%q) = %v, want %v", host, got, want)
		}
	}
	if fb := newTestResolver(t, d, ModeFallback, true, sys); !fb.MayProbe("weather") {
		t.Error("fallback mode refuses to probe a single word")
	}
	strict.Bypass(time.Minute)
	if !strict.MayProbe("weather") {
		t.Error("probe refused during the sign-in bypass")
	}
	if len(sys.asked()) != 0 {
		t.Fatalf("system resolver asked: %v", sys.asked())
	}
}

// In secure-only mode the browser's own clients (a Loader without a
// network state, netload.DialContext for the assistant and update
// checks, LookupNetIP for WebRTC server names, the address bar's
// HostLookup) resolve over DoH: the fake system resolver is never asked.
func TestBrowserClientsStrictNoSystem(t *testing.T) {
	d := newTestDoH(t)
	d.add("own.example.test", TypeA, 60, []byte{127, 0, 0, 1})
	sys := &sysResolver{}
	r := newTestResolver(t, d, ModeStrict, false, sys)
	st := netload.NewNetworkState(false)
	st.SetResolver(r)
	old := netload.DefaultNetworkState()
	netload.SetDefaultNetworkState(st)
	defer netload.SetDefaultNetworkState(old)

	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "own") }))
	defer page.Close()
	_, port, _ := net.SplitHostPort(page.Listener.Addr().String())
	ctx := context.Background()

	l := &netload.Loader{}
	defer l.CloseIdleConnections()
	u, _ := url.Parse("http://own.example.test:" + port + "/")
	if resp, err := l.Fetch(ctx, netload.Request{URL: u}); err != nil || string(resp.Body) != "own" {
		t.Fatalf("loader without state: %v", err)
	}
	c, err := netload.DialContext(ctx, "tcp", "own.example.test:"+port)
	if err != nil {
		t.Fatalf("DialContext: %v", err)
	}
	c.Close()
	if _, err := netload.LookupNetIP(ctx, "own.example.test"); err != nil {
		t.Fatalf("LookupNetIP: %v", err)
	}
	h := netload.HostLookup{}
	if _, err := h.LookupHost(ctx, "own.example.test"); err != nil || h.MayProbe("weather") {
		t.Fatalf("HostLookup: %v, may probe a single word: %v", err, h.MayProbe("weather"))
	}
	if len(sys.asked()) != 0 {
		t.Fatalf("secure-only mode asked the system resolver: %v", sys.asked())
	}
}
