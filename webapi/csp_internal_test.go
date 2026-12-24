package webapi

import (
	"net/url"
	"testing"

	"browser/internal/csp"
)

func TestCSPUpgradeURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://a.test/x?y":     "https://a.test/x?y",
		"http://a.test:80/x":    "https://a.test:443/x",
		"http://a.test:8080/x":  "https://a.test:8080/x",
		"ws://a.test/s":         "wss://a.test/s",
		"https://a.test/x":      "https://a.test/x",
		"data:text/plain,hello": "data:text/plain,hello",
	} {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := cspUpgradeURL(u).String(); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
		if u.String() != in {
			t.Errorf("%s modified in place", in)
		}
	}
}

func TestCSPCheckHops(t *testing.T) {
	self := csp.SelfOf(&url.URL{Scheme: "https", Host: "a.test"})
	l := csp.NewList(csp.ParseHeader("connect-src 'self' https://b.test/only/", csp.Enforce, self)...)
	parse := func(ss ...string) []*url.URL {
		var out []*url.URL
		for _, s := range ss {
			u, _ := url.Parse(s)
			out = append(out, u)
		}
		return out
	}
	base := csp.Request{Directive: csp.ConnectSrc}
	// the first URL (checked before the request) is not checked again
	if r := cspCheckHops(l, base, parse("https://c.test/")); !r.Allowed || len(r.Violations) != 0 {
		t.Errorf("single URL: %+v", r)
	}
	// host-source paths are ignored after a redirect (CSP3 §6.7.2.8)
	if r := cspCheckHops(l, base, parse("https://a.test/r", "https://b.test/elsewhere")); !r.Allowed {
		t.Errorf("redirect path: %+v", r)
	}
	r := cspCheckHops(l, base, parse("https://a.test/r", "https://a.test/r2", "https://c.test/x", "https://a.test/z"))
	if r.Allowed || len(r.Violations) != 1 || r.Violations[0].BlockedURI != "https://c.test/x" {
		t.Errorf("blocked hop: %+v", r)
	}
	// report-only: reported, allowed
	ro := csp.NewList(csp.ParseHeader("connect-src 'self'", csp.Report, self)...)
	r = cspCheckHops(ro, base, parse("https://a.test/r", "https://c.test/x"))
	if !r.Allowed || len(r.Violations) != 1 || !r.Violations[0].ReportOnly {
		t.Errorf("report-only hop: %+v", r)
	}
	if r := cspCheckHops(nil, base, parse("https://a.test/r", "https://c.test/x")); !r.Allowed {
		t.Errorf("nil list blocks")
	}
}
