package netload

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"testing"
)

func TestHTTPSOnlyExempt(t *testing.T) {
	for in, want := range map[string]bool{
		"http://example.com/":          false,
		"http://www.example.co.uk:81/": false,
		"http://8.8.8.8/":              false,
		"http://[2001:4860::8888]/":    false,
		"http://localhost/":            true,
		"http://app.localhost:3000/":   true,
		"http://127.0.0.5/":            true,
		"http://[::1]/":                true,
		"http://10.1.2.3/":             true,
		"http://172.16.0.1/":           true,
		"http://192.168.1.1/":          true,
		"http://100.64.1.1/":           true,
		"http://169.254.1.1/":          true,
		"http://[fd00::1]/":            true,
		"http://[fe80::1]/":            true,
		"http://0.0.0.0/":              true,
		"http://router/":               true,
		"http://router./":              true,
		"http://nas.local/":            true,
		"http://grafana.internal/":     true,
		"http://box.lan/":              true,
		"http://hub.home.arpa/":        true,
		"http://site.test/":            true,
		"http://home.arpa/":            true,
		"http://localhost./":           true,
		"http://0.1.2.3/":              true,
		"http://198.18.0.1/":           true,
		"http://198.19.255.254/":       true,
		"http://[::ffff:10.0.0.1]/":    true,
		"http://198.20.0.1/":           false,
		"http://notlocal.example/":     false,
		"http://myhome.arpa.example/":  false,
		"file:///x":                    true,
		"data:text/plain,x":            true,
	} {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := HTTPSOnlyExempt(u); got != want {
			t.Errorf("HTTPSOnlyExempt(%s) = %v, want %v", in, got, want)
		}
	}
	if !HTTPSOnlyExempt(nil) {
		t.Error("nil URL not exempt")
	}
}

func TestHTTPSOnlyUpgrade(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/loop" && r.TLS != nil:
			http.Redirect(w, r, "http://"+r.Host+"/loop", http.StatusMovedPermanently)
			return
		case r.URL.Path == "/loop1" && r.TLS != nil:
			http.Redirect(w, r, "http://"+r.Host+"/loop2", http.StatusFound)
			return
		case r.URL.Path == "/loop2" && r.TLS != nil:
			http.Redirect(w, r, "http://"+r.Host+"/loop1", http.StatusFound)
			return
		case r.URL.Path == "/hop" && r.TLS != nil:
			http.Redirect(w, r, "http://secure.example/landed", http.StatusFound)
			return
		}
		if r.TLS != nil {
			w.Write([]byte("tls"))
		} else {
			w.Write([]byte("plain"))
		}
	})
	l, _, _ := dualLoader(t, h, false, "secure.example")
	on := func(*url.URL) bool { return true }
	fetch := func(raw string, up func(*url.URL) bool) (*Response, error) {
		return l.Fetch(context.Background(), Request{URL: mustURL(t, raw), Dest: DestDocument, UpgradeHTTP: up})
	}

	resp, err := fetch("http://secure.example/x?b", on) // /a and /b are the redirect loop below
	if err != nil || string(resp.Body) != "tls" || resp.URL.String() != "https://secure.example/x?b" {
		t.Fatalf("upgrade: %v %+v", err, resp)
	}
	// the policy decides per URL
	resp, err = fetch("http://secure.example/", func(*url.URL) bool { return false })
	if err != nil || string(resp.Body) != "plain" {
		t.Fatalf("not upgraded: %v %v", err, resp)
	}
	// exempt hosts are never asked
	asked := false
	resp, err = fetch("http://printer.local/", func(*url.URL) bool { asked = true; return true })
	if err != nil || string(resp.Body) != "plain" || asked {
		t.Fatalf("exempt host: %v asked=%v", err, asked)
	}
	// every redirect hop is upgraded
	resp, err = fetch("http://secure.example/hop", on)
	if err != nil || resp.URL.String() != "https://secure.example/landed" || string(resp.Body) != "tls" {
		t.Fatalf("redirect hop: %v %v", err, resp)
	}
	// an https site redirecting back to http: interstitial, not a loop
	_, err = fetch("http://secure.example/loop", on)
	var he *HTTPSOnlyError
	if !errors.As(err, &he) || he.URL.String() != "http://secure.example/loop" || !errors.Is(err, errHTTPSOnlyLoop) {
		t.Fatalf("redirect loop: %v", err)
	}
	// a loop over two hops (https /loop1 -> http /loop2 -> https /loop2 -> http /loop1)
	_, err = fetch("http://secure.example/loop1", on)
	if !errors.As(err, &he) || he.URL.String() != "http://secure.example/loop1" || !errors.Is(err, errHTTPSOnlyLoop) {
		t.Fatalf("two-hop redirect loop: %v", err)
	}
	// a certificate for another name: the upgrade fails
	_, err = fetch("http://wrong.example/x", on)
	if !errors.Is(err, ErrHTTPSOnly) || !errors.As(err, &he) || he.URL.String() != "http://wrong.example/x" {
		t.Fatalf("failed upgrade: %v", err)
	}
	// https URLs and HSTS failures are not HTTPS-Only errors
	if _, err = fetch("https://wrong.example/x", on); err == nil || errors.Is(err, ErrHTTPSOnly) {
		t.Fatalf("https failure reported as HTTPS-Only: %v", err)
	}
	// subresources without the hook are untouched
	resp, err = l.Fetch(context.Background(), Request{URL: mustURL(t, "http://secure.example/"), Dest: DestImage})
	if err != nil || string(resp.Body) != "plain" {
		t.Fatalf("no hook: %v", err)
	}
}

// Errors that plain http would hit as well are not upgrade failures: a
// secure DNS failure keeps its own error page (captive portal sign-in),
// cancellation stays cancellation.
func TestHTTPSOnlyKeepsOtherErrors(t *testing.T) {
	l := NewLoader()
	l.Net = NewNetworkState(false)
	l.Net.SetResolver(&fakeResolver{err: &SecureDNSError{Provider: "Test DNS", Captive: true, Err: errors.New("certificate error")}})
	on := func(*url.URL) bool { return true }
	_, err := l.Fetch(context.Background(), Request{URL: mustURL(t, "http://captive.example/"), Dest: DestDocument, UpgradeHTTP: on})
	var se *SecureDNSError
	if errors.Is(err, ErrHTTPSOnly) || !errors.As(err, &se) || !se.Captive {
		t.Fatalf("secure DNS failure under HTTPS-Only: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = l.Fetch(ctx, Request{URL: mustURL(t, "http://captive.example/"), Dest: DestDocument, UpgradeHTTP: on})
	if err == nil || errors.Is(err, ErrHTTPSOnly) {
		t.Fatalf("cancelled fetch under HTTPS-Only: %v", err)
	}
	for _, e := range []error{ErrLocalNetworkAccess, ErrCloudMetadata, ErrBadPort, ErrTooLarge, fmt.Errorf("x: %w", ErrBlockedByClient)} {
		if httpsOnlyFailure(context.Background(), e) {
			t.Errorf("%v counted as an upgrade failure", e)
		}
	}
	if !httpsOnlyFailure(context.Background(), errors.New("tls: handshake failure")) {
		t.Error("TLS failure not counted")
	}
}
