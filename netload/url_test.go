package netload

import (
	"net/url"
	"strings"
	"testing"

	"browser/internal/whatwgurl"
)

func TestResolve(t *testing.T) {
	base, _ := url.Parse("http://example.com/a/b/c?q=1#frag")
	for _, tc := range []struct {
		ref, want string
		bad       bool
	}{
		{ref: "d", want: "http://example.com/a/b/d"},
		{ref: "../d", want: "http://example.com/a/d"},
		{ref: "/x/../y", want: "http://example.com/y"},
		{ref: "?z", want: "http://example.com/a/b/c?z"},
		{ref: "#f", want: "http://example.com/a/b/c?q=1#f"},
		{ref: "", want: "http://example.com/a/b/c?q=1"},
		{ref: "//other.org/p", want: "http://other.org/p"},
		{ref: "  \t/sp ace\n ", want: "http://example.com/sp%20ace"},
		{ref: "\\\\other.org\\p\\q?a\\b", want: "http://other.org/p/q?a\\b"},
		{ref: "..\\x", want: "http://example.com/a/x"},
		{ref: "http:foo", want: "http://example.com/a/b/foo"},
		{ref: "http:/foo", want: "http://example.com/foo"},
		{ref: "https:host.org/p", want: "https://host.org/p"},
		{ref: "HTTP://EXAMPLE.ORG:80/A", want: "http://example.org/A"},
		{ref: "https://example.org:443", want: "https://example.org/"},
		{ref: "https://example.org:8443/x", want: "https://example.org:8443/x"},
		{ref: "http://bücher.de/", want: "http://xn--bcher-kva.de/"},
		{ref: "http://[::1]:8080/x", want: "http://[::1]:8080/x"},
		{ref: "http://127.0.0.1/x", want: "http://127.0.0.1/x"},
		{ref: "/p?a b&c=\"d\"", want: "http://example.com/p?a%20b&c=%22d%22"},
		{ref: "/p?ü", want: "http://example.com/p?%C3%BC"},
		{ref: "/100%", want: "http://example.com/100%25"},
		{ref: "/a%2fb", want: "http://example.com/a%2fb"},
		{ref: "mailto:x@y.z", want: "mailto:x@y.z"},
		{ref: "javascript:alert(1)", want: "javascript:alert(1)"},
		{ref: "about:blank", want: "about:blank"},
		{ref: "data:text/plain,100%zz#f", want: "data:text/plain,100%zz#f"},
		{ref: "file:///tmp/x y", want: "file:///tmp/x%20y"},
		{ref: "http://a.b.c.XN--pokxncvks/", want: "http://a.b.c.xn--pokxncvks/"},
		{ref: "http://xn--a.ß/", bad: true},
		{ref: "https://u:@h.test/", want: "https://u@h.test/"},
		{ref: "http://h/a|b", want: "http://h/a%7Cb"},
		{ref: "file://example:1/", bad: true},
		{ref: "file:C|/x", want: "file:///C:/x"},
		{ref: "data://:443", bad: true},
		{ref: "http:\\\\h.test\\p", want: "http://h.test/p"},
		{ref: "http://", bad: true},
		{ref: "http://a:99999/", bad: true},
		{ref: "http://a b/", bad: true},
	} {
		u, err := Resolve(base, tc.ref)
		if tc.bad {
			if err == nil {
				t.Errorf("Resolve(%q) = %v, want error", tc.ref, u)
			}
			continue
		}
		if err != nil {
			t.Errorf("Resolve(%q): %v", tc.ref, err)
			continue
		}
		if u.String() != tc.want {
			t.Errorf("Resolve(%q) = %q want %q", tc.ref, u.String(), tc.want)
		}
	}
	if _, err := ParseURL("relative/path"); err == nil {
		t.Error("ParseURL accepted relative")
	}
	if u, err := ParseURL("https://Example.COM"); err != nil || u.String() != "https://example.com/" {
		t.Errorf("ParseURL: %v %v", u, err)
	}
}

func TestOriginHelpers(t *testing.T) {
	a, _ := ParseURL("https://a.example.com:8443/x")
	b, _ := ParseURL("https://a.example.com:8443/y?z")
	c, _ := ParseURL("http://a.example.com:8443/x")
	if Origin(a) != "https://a.example.com:8443" || !SameOrigin(a, b) || SameOrigin(a, c) {
		t.Error("origin")
	}
	d, _ := ParseURL("data:text/html,x")
	if Origin(d) != "null" || SameOrigin(d, d) {
		t.Error("opaque origin")
	}
	for s, want := range map[string]bool{
		"https://x.org/": true, "http://localhost:8080/": true, "http://127.0.0.1/": true,
		"http://x.org/": false, "file:///tmp": true, "http://foo.localhost/": true,
		"blob:https://x.org/0b2c": true, "blob:http://x.org/0b2c": false, "blob:http://localhost/0b2c": true,
		"blob:null/0b2c": false, "blob:blob:https://x.org/0b2c": false, "blob:": false,
	} {
		u, _ := ParseURL(s)
		if IsPotentiallyTrustworthy(u) != want {
			t.Errorf("trustworthy(%s) != %v", s, want)
		}
	}
}

func TestReferrerFor(t *testing.T) {
	p := func(s string) *url.URL { u, _ := ParseURL(s); return u }
	ref := p("https://user:pw@a.org/page?q=1#frag")
	same := p("https://a.org/other")
	cross := p("https://b.org/x")
	insecure := p("http://a.org/x")
	for _, tc := range []struct {
		policy string
		target *url.URL
		want   string
	}{
		{"", same, "https://a.org/page?q=1"},
		{"", cross, "https://a.org/"},
		{"", insecure, ""},
		{PolicyNoReferrer, same, ""},
		{PolicyUnsafeURL, cross, "https://a.org/page?q=1"},
		{PolicyUnsafeURL, insecure, ""}, // hardened: no downgrade leaks
		{PolicyOrigin, same, "https://a.org/"},
		{PolicySameOrigin, cross, ""},
		{PolicySameOrigin, same, "https://a.org/page?q=1"},
		{PolicyOriginWhenCrossOrigin, cross, "https://a.org/"},
		{PolicyNoReferrerWhenDowngrade, cross, "https://a.org/page?q=1"},
		{PolicyStrictOrigin, cross, "https://a.org/"},
	} {
		if got := ReferrerFor(tc.policy, ref, tc.target); got != tc.want {
			t.Errorf("ReferrerFor(%q, %v) = %q want %q", tc.policy, tc.target, got, tc.want)
		}
	}
	if ReferrerFor("", p("file:///etc/passwd"), cross) != "" || ReferrerFor("", p("data:text/html,x"), cross) != "" {
		t.Error("non-http referrer leaked")
	}
	if ParseReferrerPolicy("bogus, origin, nonsense") != "origin" || ParseReferrerPolicy("x") != "" {
		t.Error("ParseReferrerPolicy")
	}
}

// FuzzResolveConsistency: the *url.URL netload loads from has exactly
// the scheme, host and port of the URL record the URL API exposes, and
// resolving its serialization again is the identity (policy checks, the
// dialer and script all see one host).
func FuzzResolveConsistency(f *testing.F) {
	for _, s := range []string{"http://0x7f.1/a|b", "https://user:p%zz@h:8443/p?q#f#g", "file:///C|/x", "http://[::ffff:1.2.3.4]/",
		"sc:/.//p", "http://faß.de/^{}", "ws://h/?'", "blob:https://a/b", "http://a/%2e%2E/x", "javascript:alert(1)//\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		rec, ok := whatwgurl.Parse(in, nil)
		if !ok {
			if _, err := ParseURL(in); err == nil && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(in)), "data:") {
				t.Fatalf("ParseURL(%q) succeeded where the URL parser fails", in)
			}
			return
		}
		u := URLFromRecord(rec)
		if u.Scheme != rec.Scheme || u.Host != rec.HostPort() {
			t.Fatalf("%q: url.URL scheme/host %q %q, record %q %q", in, u.Scheme, u.Host, rec.Scheme, rec.HostPort())
		}
		s := u.String()
		re, ok := whatwgurl.Parse(s, nil)
		if !ok {
			t.Fatalf("%q -> %q does not parse", in, s)
		}
		if !rec.Special() {
			return // net/url escapes some opaque-host bytes; never loaded
		}
		if re.Scheme != rec.Scheme || re.Host != rec.Host || re.Port != rec.Port {
			t.Fatalf("%q -> %q: record changed: %v", in, s, re)
		}
		u2, err := ParseURL(s)
		if err != nil || u2.String() != s {
			t.Fatalf("%q -> %q -> %v %v", in, s, u2, err)
		}
	})
}
