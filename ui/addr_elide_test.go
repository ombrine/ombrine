package ui

import (
	"net/url"
	"strings"
	"testing"

	"browser/profile"
)

func TestSplitAddrHost(t *testing.T) {
	for _, c := range []struct{ in, pre, site, post string }{
		{"https://www.example.com/a?b#c", "https://www.", "example.com", "/a?b#c"},
		{"https://a.b.example.co.uk:8443/x", "https://a.b.", "example.co.uk:8443", "/x"},
		{"https://example.com", "https://", "example.com", ""},
		{"http://127.0.0.1:9/p", "http://", "127.0.0.1:9", "/p"},
		{"http://[::1]:8080/", "http://", "[::1]:8080", "/"},
		{"view-source:https://x.example.org/", "view-source:https://x.", "example.org", "/"},
		{"https://user.github.io/r", "https://", "user.github.io", "/r"},
	} {
		pre, site, post, ok := splitAddrHost(c.in)
		if !ok || pre != c.pre || site != c.site || post != c.post {
			t.Errorf("splitAddrHost(%q) = %q %q %q %v", c.in, pre, site, post, ok)
		}
	}
	for _, in := range []string{"", "search words", "about:blank", "data:text/html,x", "file:///tmp/x", "a b://c"} {
		if _, _, _, ok := splitAddrHost(in); ok {
			t.Errorf("splitAddrHost(%q) ok", in)
		}
	}
}

// A host too long for the address bar or the site information header
// loses subdomains from the left: the registrable domain stays visible.
func TestAddrElideKeepsDomain(t *testing.T) {
	const long = "https://accounts.google.com.signin.security.verify.session-0123456789abcdef0123456789abcdef0123456789abcdef.evil.example/login"
	srv := browsePagesServer(t)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: srv.URL + "/root"})
	h.waitTitle("Page root")
	h.call(func() {
		// widths from the font in use (lab hosts and platforms differ):
		// roomy, the site popup's, and just room for "…" + the domain;
		// measurements of joined strings may differ by kerning (+0.5)
		p := h.b.painter(nil)
		u, _ := url.Parse(long)
		dom := p.measure("….evil.example")
		if full := p.measure(u.Hostname()); full < dom+200 {
			t.Fatalf("font too narrow for the test: host %.0fpx", full)
		}
		// and the width paintChrome gives the unfocused text
		barW := h.b.addrTextRight() - h.b.addrTextX()
		for _, w := range []float64{dom + 200, dom + 80, dom + 2, barW} {
			got := elideHostLeft(p, u.Hostname(), w)
			if !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, ".evil.example") || p.measure(got) > w+0.5 {
				t.Errorf("header at %vpx: %q (%.0fpx)", w, got, p.measure(got))
			}
			pre, site, _, _ := splitAddrHost(long)
			shown := leftElide(p, pre, w-p.measure(site)) + site
			if !strings.HasSuffix(shown, "evil.example") || p.measure(shown) > w+0.5 {
				t.Errorf("address bar at %vpx: %q", w, shown)
			}
		}
		if got := elideHostLeft(p, "data:text/html,"+strings.Repeat("a", 300), 100); !strings.HasPrefix(got, "data:") {
			t.Errorf("a URL left-elided: %q", got)
		}
		if got := elideHostLeft(p, "www.example.com", p.measure("www.example.com")+1); got != "www.example.com" {
			t.Errorf("short host elided: %q", got)
		}
		// a registrable domain wider than the space: its end shows
		narrow := p.measure("…a.com") + 1
		if got := elideHostLeft(p, strings.Repeat("a", 300)+".com", narrow); !strings.HasSuffix(got, "a.com") || p.measure(got) > narrow+0.5 {
			t.Errorf("narrow (%.0fpx): %q", narrow, got)
		}
		if tb := h.b.cur(); tb != nil { // as if the engine reported the URL (syncURL)
			tb.mu.Lock()
			tb.engURL, tb.engSeq = long, tb.engSeq+1
			tb.mu.Unlock()
			h.b.dirtyCh = true
		}
	})
	h.browseShot("addr-long-subdomain.png")
	h.call(func() { h.b.openPopup(popupSiteInfo, false) })
	h.browseShot("siteinfo-long-subdomain.png")
}

// A listed or lookalike site never shows the padlock: the site icon is
// the warning triangle and the popup leads with the warning, the
// encrypted connection demoted.
func TestSiteInfoWarningDemotesPadlock(t *testing.T) {
	b := &Browser{}
	const look = "https://xn--80ak6aa92e.com/login"
	if !b.siteDanger(look) || !b.siteDanger(look) || b.siteDanger("https://apple.com/") {
		t.Error("siteDanger")
	}
	b.pop.url = look
	items := b.siteInfoItems()
	if len(items) < 3 || items[1].id != "lookalike" {
		t.Fatalf("items %+v", items)
	}
	for _, it := range items {
		if it.label == "Connection is secure" || it.kind == itemSecurity && it.icon == siteSecure {
			t.Errorf("padlock row on a lookalike: %+v", it)
		}
	}
	if items[2].label != "Encrypted, but flagged as unsafe" {
		t.Errorf("connection row %+v", items[2])
	}
	b.pop.url = "https://apple.com/"
	if items := b.siteInfoItems(); len(items) < 2 || items[1].label != "Connection is secure" || items[1].icon != siteSecure {
		t.Errorf("ordinary site: %+v", items)
	}
}

// The warning page of a listed site and the site after "continue
// anyway" show the warning icon.
func TestUIThreatSiteIcon(t *testing.T) {
	srv := browsePagesServer(t)
	svc := threatService(t, "127.0.0.1\n")
	lh := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: lh + "/root", ContentBlock: svc})
	h.waitTitle("Page root")
	var danger bool
	h.call(func() { danger = h.b.siteDanger(h.b.cur().url) })
	if danger {
		t.Error("unlisted site flagged")
	}
	h.typeURL(srv.URL + "/evil")
	h.waitTitle("Dangerous site")
	h.call(func() { danger = h.b.siteDanger(h.b.cur().url) })
	if !danger {
		t.Error("warning page: no warning icon")
	}
	h.browseShot("threat-warning-icon.png")
}
