package doh

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"browser/netload"
)

// Tests against the real providers and public ECH test servers: run
// with BROWSERGO_DOH_LIVE=1 (they need the internet).

func liveOnly(t *testing.T) {
	if os.Getenv("BROWSERGO_DOH_LIVE") == "" {
		t.Skip("set BROWSERGO_DOH_LIVE=1 to query the real DoH providers")
	}
}

func liveResolver(t *testing.T, provider string) *Resolver {
	t.Helper()
	srv, err := Prefs{Provider: provider}.Server()
	if err != nil {
		t.Fatal(err)
	}
	r, err := New(Config{Mode: ModeStrict, Server: srv, ECH: true, NoSearchDomains: true,
		System: func(ctx context.Context, h string) ([]netip.Addr, error) {
			if !strings.HasPrefix(srv.Template, "https://"+h+"/") { // the captive portal probe may ask for the server's name
				t.Errorf("strict mode asked the system resolver for %s", h)
			}
			return nil, &net.DNSError{Err: "refused by test", Name: h}
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r
}

func TestLiveProviders(t *testing.T) {
	liveOnly(t)
	working := 0
	for _, p := range []string{"quad9", "cloudflare", "mullvad"} {
		r := liveResolver(t, p)
		failed := false
		for _, h := range []string{"example.com", "crypto.cloudflare.com", "www.wikipedia.org", "defo.ie"} {
			start := time.Now()
			res, err := r.Resolve(context.Background(), h)
			if err != nil {
				// some networks block providers (Quad9 refuses French
				// users, by court order): logged, not failed
				t.Logf("%s %s: %v", p, h, err)
				failed = true
				continue
			}
			t.Logf("%-10s %-22s %v ttl=%v ech=%d bytes alpn=%v (%v)", p, h, res.Addrs, res.TTL, len(res.ECHConfigList), res.ALPN, time.Since(start).Round(time.Millisecond))
		}
		if failed {
			continue
		}
		working++
		if _, err := r.Resolve(context.Background(), "does-not-exist.invalid-tld-for-browser-go"); err == nil || !strings.Contains(err.Error(), "no such host") {
			t.Errorf("%s NXDOMAIN: %v", p, err)
		}
	}
	if working == 0 {
		t.Fatal("no provider works from this network")
	}
}

// TestLiveECH fetches the ECH test pages through netload with DoH.
func TestLiveECH(t *testing.T) {
	liveOnly(t)
	r := liveResolver(t, "cloudflare")
	l := netload.NewLoader()
	l.Net = netload.NewNetworkState(false)
	l.Net.SetResolver(r)
	for _, tc := range []struct{ url, want string }{
		{"https://crypto.cloudflare.com/cdn-cgi/trace", "sni=encrypted"},
		{"https://defo.ie/ech-check.php", "SSL_ECH_STATUS: SUCCESS"},
	} {
		u, _ := url.Parse(tc.url)
		resp, err := l.Fetch(context.Background(), netload.Request{URL: u})
		if err != nil {
			if strings.Contains(tc.url, "defo.ie") {
				t.Logf("%s: %v (optional server)", tc.url, err)
				continue
			}
			t.Fatalf("%s: %v", tc.url, err)
		}
		body := string(resp.Body)
		if !strings.Contains(strings.ToUpper(body), strings.ToUpper(tc.want)) {
			t.Errorf("%s: no %q in\n%s", tc.url, tc.want, trunc(body, 2000))
		} else {
			t.Logf("%s: %s", tc.url, tc.want)
		}
	}
}

var latencySites = []string{
	"www.google.com", "www.youtube.com", "www.facebook.com", "www.wikipedia.org", "www.amazon.fr",
	"www.reddit.com", "www.bbc.co.uk", "www.lemonde.fr", "github.com", "stackoverflow.com",
	"www.nytimes.com", "www.apple.com", "www.microsoft.com", "www.netflix.com", "www.twitch.tv",
	"www.linkedin.com", "www.instagram.com", "news.ycombinator.com", "www.cloudflare.com", "www.mozilla.org",
}

// TestLiveLatency compares first lookups of 20 sites through DoH (one
// warm HTTP/2 connection, no cache) with the system resolver.
func TestLiveLatency(t *testing.T) {
	liveOnly(t)
	measure := func(name string, f func(ctx context.Context, h string) error) []time.Duration {
		var ds []time.Duration
		for _, h := range latencySites {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			start := time.Now()
			err := f(ctx, h)
			d := time.Since(start)
			cancel()
			if err != nil {
				t.Logf("%s %s: %v", name, h, err)
				continue
			}
			ds = append(ds, d)
		}
		return ds
	}
	report := func(name string, ds []time.Duration) {
		if len(ds) == 0 {
			t.Logf("%-18s no answers", name)
			return
		}
		s := append([]time.Duration(nil), ds...)
		sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
		var sum time.Duration
		for _, d := range s {
			sum += d
		}
		t.Logf("%-18s n=%2d median=%6.1fms p90=%6.1fms mean=%6.1fms max=%6.1fms", name, len(s),
			ms(s[len(s)/2]), ms(s[len(s)*9/10]), ms(sum/time.Duration(len(s))), ms(s[len(s)-1]))
	}
	sys := measure("system", func(ctx context.Context, h string) error {
		_, err := net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		return err
	})
	report("system", sys)
	for _, p := range []string{"quad9", "cloudflare", "mullvad"} {
		r := liveResolver(t, p)
		// warm the connection (TLS handshake) outside the measurement
		r.Resolve(context.Background(), "example.org")
		ds := measure(p, func(ctx context.Context, h string) error {
			_, err := r.Resolve(ctx, h)
			return err
		})
		report("doh "+p, ds)
		r2 := liveResolver(t, p)
		start := time.Now()
		_, err := r2.Resolve(context.Background(), "example.net")
		t.Logf("%-18s cold first lookup (TCP+TLS+query) %.1fms err=%v", "doh "+p, ms(time.Since(start)), err)
	}
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
