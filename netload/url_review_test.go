package netload

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/internal/whatwgurl"
)

// Regression tests for the URL security review (C1, H3, H4, M1, M2).

// TestReviewDataURLControlBytes (H3): data: URLs keep no raw control
// bytes, so re-parsing their serialization (documents, windows) works and
// never falls back to another URL.
func TestReviewDataURLControlBytes(t *testing.T) {
	for _, in := range []string{
		"data:text/html,\x01<script>1</script>",
		"data:text/html,\x7f\x1f?\x02#\x03",
		"data:,a\u00e9 ?b c#d\x00",
		"data:text/plain;base64,\x0bQUJD",
	} {
		u, err := ParseURL(in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		s := u.String()
		if _, err := url.Parse(s); err != nil {
			t.Errorf("%q -> %q: net/url cannot parse it: %v", in, s, err)
		}
		rec, ok := whatwgurl.Parse(in, nil)
		if !ok || rec.NetURL().String() != s {
			t.Errorf("%q -> %q, URL parser gives %q", in, s, rec.NetURL().String())
		}
		if Origin(u) != "null" || IsPotentiallyTrustworthy(u) {
			t.Errorf("%q: origin %q, trustworthy %v", in, Origin(u), IsPotentiallyTrustworthy(u))
		}
	}
	d, err := ParseDataURL("data:text/plain,\x01a%20b\u00e9", 0)
	if err != nil || string(d.Data) != "\x01a b\u00e9" {
		t.Fatalf("decoded %q, %v", d.Data, err)
	}
}

// TestReviewLargeDataURLMatchesParser: data: URLs over the parser's input
// limit are split by hand; the result must equal the parser's for the
// same shape.
func TestReviewLargeDataURLMatchesParser(t *testing.T) {
	for _, rest := range []string{
		"text/html,\x01a b", "a ?b c", "a #f g", "a b?c#d e", ",x\u00e9?\u00e9#\u00e9`<>\"",
		"?", "#", "a?b?c#d#e", " ", "a%zz|\\^{}", ",\x7f\x00",
	} {
		in := preprocessURL("data:" + rest)
		rec, ok := whatwgurl.Parse(in, nil)
		if !ok {
			t.Fatalf("%q", rest)
		}
		got := splitOpaqueDataURL(in[len("data:"):])
		if got.String() != rec.String() || got.NetURL().String() != rec.NetURL().String() {
			t.Errorf("%q: split %q, parser %q", rest, got.String(), rec.String())
		}
	}
	big := "data:text/plain," + strings.Repeat("a\x01", whatwgurl.MaxInput/2+8)
	u, err := ParseURL(big)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsRune(u.String(), 1) {
		t.Fatal("raw control byte in a large data: URL")
	}
}

func FuzzDataURLSplit(f *testing.F) {
	f.Add("text/html,\x01a b?c#d")
	f.Add("a ?")
	f.Fuzz(func(t *testing.T, rest string) {
		if strings.HasPrefix(rest, "/") || len(rest) > 1<<12 {
			return
		}
		in := preprocessURL("data:" + rest)
		_, r := urlScheme(in)
		if strings.HasPrefix(r, "/") {
			return
		}
		rec, ok := whatwgurl.Parse(in, nil)
		if !ok {
			t.Fatalf("%q does not parse", in)
		}
		if got := splitOpaqueDataURL(r); got.String() != rec.String() {
			t.Fatalf("%q: split %q, parser %q", in, got.String(), rec.String())
		}
	})
}

// TestReviewBlobOrigin (H4, M1): blob: origins come from the URL parser,
// without recursion, only for http(s) inner URLs, canonicalized.
func TestReviewBlobOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"blob:https://example.com/uuid":      "https://example.com",
		"blob:http://example.com:80/uuid":    "http://example.com",
		"blob:http://example.com:080/uuid":   "http://example.com",
		"blob:http://0x7f000001/uuid":        "http://127.0.0.1",
		"blob:http://127.1/uuid":             "http://127.0.0.1",
		"blob:http://[0:0:0:0:0:0:0:1]/uuid": "http://[::1]",
		"blob:https://fa\u00df.de/uuid":      "https://xn--fa-hia.de",
		"blob:http:/victim.com/uuid":         "http://victim.com",
		"blob:http:///127.0.0.1/uuid":        "http://127.0.0.1",
		"blob:http:///a":                     "http://a",
		"blob:ftp://example.com/uuid":        "null",
		"blob:ws://example.com/uuid":         "null",
		"blob:blob:https://example.com/uuid": "null",
		"blob:file:///etc/passwd":            "null",
		"blob:about:blank":                   "null",
		"blob:null/uuid":                     "null",
		"blob:":                              "null",
		"http://example.com:80/":             "http://example.com",
		"https://example.com:443/":           "https://example.com",
		"https://example.com:8443/":          "https://example.com:8443",
		"http://[::1]:8080/":                 "http://[::1]:8080",
	} {
		u, err := ParseURL(in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if got := Origin(u); got != want {
			t.Errorf("Origin(%q) = %q, want %q", in, got, want)
		}
		if rec, _ := whatwgurl.Parse(in, nil); rec.Origin() != want {
			t.Errorf("whatwgurl Origin(%q) = %q, want %q", in, rec.Origin(), want)
		}
	}
	// hand-built URLs: an empty host is never a tuple origin
	a, b := &url.URL{Scheme: "http", Path: "/a"}, &url.URL{Scheme: "http", Path: "/b"}
	if SameOrigin(a, b) || Origin(a) != "null" {
		t.Errorf("empty-host URLs: origin %q, same-origin %v", Origin(a), SameOrigin(a, b))
	}
	// deep nesting: linear, no recursion
	deep, err := ParseURL(strings.Repeat("blob:", 400_000) + "https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if Origin(deep) != "null" || IsPotentiallyTrustworthy(deep) || siteURL(deep) != nullSite {
		t.Error("nested blob: URL has an origin")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("nested blob: took %v", d)
	}
}

// TestReviewTrustworthy (H3, M1): about: is trustworthy only for
// about:blank and about:srcdoc; blob: only by an http(s) inner URL.
func TestReviewTrustworthy(t *testing.T) {
	for in, want := range map[string]bool{
		"about:blank":                   true,
		"about:srcdoc":                  true,
		"about:blank#x":                 true,
		"about:invalid":                 false,
		"about:config":                  false,
		"blob:https://a.example/u":      true,
		"blob:http://a.example/u":       false,
		"blob:http://0x7f000001/u":      true,
		"blob:http://127.1/u":           true,
		"blob:file:///etc/passwd":       false,
		"blob:about:blank":              false,
		"blob:blob:https://a.example/u": false,
		"data:text/html,x":              false,
		"http://localhost./":            true,
		"http://[::1]/":                 true,
		"http://127.0.0.2/":             true,
		"http://example.com/":           false,
	} {
		u, err := ParseURL(in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if got := IsPotentiallyTrustworthy(u); got != want {
			t.Errorf("IsPotentiallyTrustworthy(%q) = %v, want %v", in, got, want)
		}
	}
}

// TestReviewSiteURL (M1): the site of a blob: URL is its inner http(s)
// URL as the URL parser reads it, else an opaque site.
func TestReviewSiteURL(t *testing.T) {
	for in, want := range map[string]string{
		"blob:http://0x7f000001/u": "http://127.0.0.1/u",
		"blob:http:/victim.com/u":  "http://victim.com/u",
		"blob:file:///x":           "data:",
		"blob:null/u":              "data:",
		"https://a.example/":       "https://a.example/",
	} {
		u, _ := ParseURL(in)
		if got := siteURL(u).String(); got != want {
			t.Errorf("siteURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestReviewHostBytesNotLoaded (M2): hosts with bytes an HTTP Host header
// cannot carry are rejected before anything is dialed; requests are built
// without a String()/Parse round trip.
func TestReviewHostBytesNotLoaded(t *testing.T) {
	dialed := false
	tr := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed = true
		return nil, errors.New("no network")
	}}
	ld := &Loader{Client: &http.Client{Transport: tr}, AllowPrivateNetwork: true}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, in := range []string{"http://a{b}/p", "http://a}b/p", "http://a`b/p", "http://a\"b/p", "http://a\uff5bb\uff5d/p"} {
		u, err := ParseURL(in)
		if err != nil {
			continue // rejected by the parser: fine too
		}
		if _, err := ld.Fetch(ctx, Request{URL: u}); err == nil {
			t.Errorf("%q fetched", in)
		}
		ws := *u
		ws.Scheme = "ws"
		if _, err := ld.DialWebSocket(ctx, WebSocketRequest{URL: &ws, Origin: "http://example.com"}); err == nil {
			t.Errorf("ws %q connected", in)
		}
	}
	if dialed {
		t.Error("a host with invalid Host-header bytes was dialed")
	}
	// The request URL is the parser's URL, not a re-parse of its String().
	u, _ := ParseURL("http://h.test/a|b%zz?q=\"x\"")
	req, err := httpRequest(ctx, "GET", u)
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.String() != u.String() || req.Host != "h.test" || req.URL.RequestURI() != "/a%7Cb%25zz?q=%22x%22" {
		t.Errorf("request URL %q, host %q, request URI %q", req.URL, req.Host, req.URL.RequestURI())
	}
}

// TestReviewCookieTrailingDot (M5): "example.com." is another host than
// "example.com" and gets none of its host-only or __Host- cookies; a
// trailing dot does not hide a public suffix.
func TestReviewCookieTrailingDot(t *testing.T) {
	jar := NewCookieJar()
	u1, _ := ParseURL("https://example.com/")
	u2, _ := ParseURL("https://example.com./")
	jar.SetCookies(u1, []*http.Cookie{{Name: "__Host-sid", Value: "secret", Path: "/", Secure: true}, {Name: "h", Value: "1"}})
	if got := jar.CookieHeader(u2, CookieContext{}); got != "" {
		t.Errorf("example.com. got %q", got)
	}
	jar.SetCookies(u2, []*http.Cookie{{Name: "h", Value: "2"}})
	if got := jar.CookieHeader(u1, CookieContext{}); !strings.Contains(got, "h=1") || strings.Contains(got, "h=2") {
		t.Errorf("example.com cookies %q", got)
	}
	a, _ := ParseURL("https://a.com./")
	b, _ := ParseURL("https://b.com./")
	jar.SetCookies(a, []*http.Cookie{{Name: "super", Value: "1", Domain: "com."}})
	if got := jar.CookieHeader(b, CookieContext{}); strings.Contains(got, "super") {
		t.Errorf("Domain=com. cookie reached b.com.: %q", got)
	}
}

// TestReviewNormHostDots (S1): every trailing dot is ignored for host
// classification ("localhost.." is localhost).
func TestReviewNormHostDots(t *testing.T) {
	if normHost("LocalHost..") != "localhost" || normHost("[::1]") != "::1" {
		t.Errorf("normHost: %q %q", normHost("LocalHost.."), normHost("[::1]"))
	}
}
