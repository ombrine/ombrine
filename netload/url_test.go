package netload

import (
	"net/url"
	"testing"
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
