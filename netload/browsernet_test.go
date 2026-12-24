package netload

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

// recordingResolver answers every name with one address and counts.
type recordingResolver struct {
	addr  netip.Addr
	calls atomic.Int64
}

func (r *recordingResolver) Resolve(ctx context.Context, host string) (Resolution, error) {
	r.calls.Add(1)
	return Resolution{Addrs: []netip.Addr{r.addr}}, nil
}

// withDefaultState installs a default state whose resolver sends every
// name to 127.0.0.1, for the test's duration.
func withDefaultState(t *testing.T) *recordingResolver {
	t.Helper()
	r := &recordingResolver{addr: netip.MustParseAddr("127.0.0.1")}
	st := NewNetworkState(false)
	st.SetResolver(r)
	old := DefaultNetworkState()
	SetDefaultNetworkState(st)
	t.Cleanup(func() { SetDefaultNetworkState(old) })
	return r
}

// The browser's own clients resolve through the default state's
// resolver: a bare Loader (list and dictionary downloads without a
// profile), NewTransport (any http.Client built on it), DialContext,
// LookupNetIP and HostLookup. The names used do not exist, so a system
// lookup would fail the test.
func TestBrowserClientsUseResolver(t *testing.T) {
	r := withDefaultState(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") }))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	name := "own-client.invalid"

	l := &Loader{} // no NetworkState
	defer l.CloseIdleConnections()
	resp, err := l.Fetch(context.Background(), Request{URL: mustURL(t, "http://"+name+":"+port+"/")})
	if err != nil || string(resp.Body) != "ok" {
		t.Fatalf("bare loader: %v", err)
	}
	n := r.calls.Load()
	if n == 0 {
		t.Fatal("bare loader did not use the default resolver")
	}

	tr := NewTransport()
	tr.Proxy = nil
	hc := &http.Client{Transport: tr}
	hresp, err := hc.Get("http://" + name + ":" + port + "/")
	if err != nil {
		t.Fatalf("NewTransport client: %v", err)
	}
	hresp.Body.Close()
	tr.CloseIdleConnections()
	if r.calls.Load() == n {
		t.Fatal("NewTransport did not use the default resolver")
	}
	n = r.calls.Load()

	c, err := DialContext(context.Background(), "tcp", name+":"+port)
	if err != nil {
		t.Fatalf("DialContext: %v", err)
	}
	c.Close()
	if ips, err := LookupNetIP(context.Background(), name); err != nil || len(ips) != 1 {
		t.Fatalf("LookupNetIP: %v %v", ips, err)
	}
	if hs, err := (HostLookup{}).LookupHost(context.Background(), name); err != nil || len(hs) != 1 || hs[0] != "127.0.0.1" {
		t.Fatalf("HostLookup: %v %v", hs, err)
	}
	if r.calls.Load() != n+3 {
		t.Fatalf("%d resolver calls, want %d", r.calls.Load(), n+3)
	}
	// IP literals need no lookup
	if ips, _ := LookupNetIP(context.Background(), "[::1]"); len(ips) != 1 || r.calls.Load() != n+3 {
		t.Fatalf("literal looked up: %v", ips)
	}
}

// A state's own resolver wins over the default one; a state without one
// (secure DNS off in that profile) uses the system resolver.
func TestBrowserLookupPerState(t *testing.T) {
	def := withDefaultState(t)
	own := &recordingResolver{addr: netip.MustParseAddr("192.0.2.7")}
	st := NewNetworkState(false)
	st.SetResolver(own)
	if ips, err := st.LookupNetIP(context.Background(), "x.invalid"); err != nil || ips[0] != own.addr {
		t.Fatalf("state lookup: %v %v", ips, err)
	}
	if def.calls.Load() != 0 {
		t.Fatal("default resolver asked for a state with its own")
	}
	if _, err := NewNetworkState(false).LookupNetIP(context.Background(), "x.invalid"); err == nil {
		t.Fatal("a state without resolver did not use the system resolver (x.invalid resolved)")
	}
}

// proberResolver forbids probing single words.
type proberResolver struct{ recordingResolver }

func (p *proberResolver) MayProbe(host string) bool { return strings.Contains(host, ".") }

func TestHostLookupMayProbe(t *testing.T) {
	st := NewNetworkState(false)
	st.SetResolver(&proberResolver{recordingResolver{addr: netip.MustParseAddr("192.0.2.1")}})
	h := HostLookup{State: st}
	if h.MayProbe("weather") || !h.MayProbe("weather.example") {
		t.Fatal("prober policy not applied")
	}
	if !(HostLookup{State: NewNetworkState(false)}).MayProbe("weather") {
		t.Fatal("no resolver: probing refused")
	}
}

// TestNoResolverBypass keeps network clients from going around the
// resolver policy: outside the allowlist, non-test code must not use the
// system resolver, plain dialers or the net/http defaults, and an
// http.Transport literal must dial with netload.DialContext.
func TestNoResolverBypass(t *testing.T) {
	root := ".."
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skip("repository root not found")
	}
	// path prefix -> why it may
	allow := map[string]string{
		"netload/":              "owns the policy (guard dialer, system resolver when no resolver is set)",
		"doh/":                  "the DoH client's bootstrap dial; the system resolver for local names by policy",
		"internal/ipp/":         "printers on the local network (addresses from mDNS/the user)",
		"platform/":             "Unix sockets, D-Bus, display and sound servers",
		"rtc/pc/netroute.go":    "a UDP connect for the default route (sends nothing); rtc dials go through netload (MR-1)",
		"mcp/client.go":         "http.DefaultClient default; the assistant sets its own (assistant/mcptools.go)",
		"internal/oracle/":      "developer tool",
		"internal/perfbench/":   "developer tool",
		"internal/wpt/":         "developer tool",
		"internal/rtctest/":     "developer tool",
		"cmd/wsproxy/":          "developer tool",
		"cmd/wasmdemo/":         "developer tool",
		"wasm/internal/wazero/": "vendored",
		// its one dial is net.DialTimeout("unix", ...) to instance.sock in
		// the profile directory: never the network, no names to resolve
		"cmd/browser/instance.go": "single-instance hand-off over a local Unix socket",
	}
	bad := regexp.MustCompile(`\bnet\.DefaultResolver\b|\bnet\.Resolver\{|\bnet\.Lookup[A-Z]\w*\(|\bhttp\.DefaultClient\b|\bhttp\.DefaultTransport\b|\bhttp\.(Get|Post|Head|PostForm)\(|\bnet\.Dial(Timeout|TCP|UDP|IP|Unix)?\(|\bnet\.Dialer\{|\btls\.Dial(WithDialer)?\(|\btls\.Dialer\{`)
	transport := regexp.MustCompile(`\bhttp\.Transport\{`)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && rel != "." || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		for p := range allow {
			if strings.HasPrefix(rel, p) {
				return nil
			}
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.HasPrefix(string(data), "//go:build ignore\n") {
			return nil // never compiled (files queued for deletion)
		}
		for i, line := range strings.Split(string(data), "\n") {
			code := line
			if j := strings.Index(code, "//"); j >= 0 {
				code = code[:j]
			}
			if m := bad.FindString(code); m != "" {
				t.Errorf("%s:%d: %s bypasses the secure DNS policy (use netload.DialContext/LookupNetIP or a Loader)", rel, i+1, m)
			}
		}
		if transport.Match(data) && !strings.Contains(string(data), "netload.DialContext") {
			t.Errorf("%s: an http.Transport without netload.DialContext", rel)
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}
