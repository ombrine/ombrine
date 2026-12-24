package engine

import (
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"browser/doh"
	"browser/netload"
	"browser/profile"
)

type sdnsFailTransport struct{ n atomic.Int64 }

func (f *sdnsFailTransport) RoundTrip(*http.Request) (*http.Response, error) {
	f.n.Add(1)
	return nil, &netload.SecureDNSError{Provider: "Cloudflare", Captive: true,
		Err: errors.New(`Post "https://cloudflare-dns.com/dns-query": net/http: TLS handshake timeout`)}
}

func TestSecureDNSErrorPageLinks(t *testing.T) {
	se := &netload.SecureDNSError{Provider: "Cloudflare", Captive: true, Err: errors.New("TLS handshake timeout")}
	u := `https://example.com/a?q="x"&b=<c>`
	h := secureDNSPage(u, se, "abc123", true)
	for _, want := range []string{
		`id="sdns-retry" href="https://example.com/a?q=&#34;x&#34;&amp;b=&lt;c&gt;">Try again</a>`,
		`href="about:securednsaction?do=bypass&amp;token=abc123">Use network DNS for 5 minutes</a>`,
		`href="about:securednsaction?do=settings&amp;token=abc123">Secure DNS settings</a>`,
		"This network may need you to sign in",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in\n%s", want, h)
		}
	}
	if strings.Contains(h, `"x"`) || strings.Contains(h, "<c>") {
		t.Errorf("URL not escaped:\n%s", h)
	}
	// without a token (frames): only "Try again"
	h, ok := secureDNSErrorPageHTML("http://example.com/", se)
	if !ok || !strings.Contains(h, `>Try again</a>`) || strings.Contains(h, "securednsaction") {
		t.Errorf("tokenless page:\n%s", h)
	}
	// not strict (no bypass): settings only
	h = secureDNSPage("http://example.com/", &netload.SecureDNSError{Provider: "Quad9"}, "t", false)
	if strings.Contains(h, "do=bypass") || !strings.Contains(h, "do=settings") || !strings.Contains(h, "could not be reached") {
		t.Errorf("non-captive page:\n%s", h)
	}
}

// The error page of a failed secure lookup offers "Try again" and
// "Secure DNS settings" as links; the settings link works from the page
// itself after its input delay, never when typed or forged.
func TestSecureDNSErrorPageActions(t *testing.T) {
	prof := profile.OpenInMemory()
	l := prof.NewLoader()
	ft := &sdnsFailTransport{}
	l.Client = &http.Client{Transport: ft}
	tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.Loader = l })
	title := func() string {
		var ti string
		tp.do(func(d *Doc) { ti = d.Document().Title() })
		return ti
	}
	tp.load("https://example.com/a")
	if ti := title(); ti != "This network may need you to sign in" {
		t.Fatalf("title %q: %q", ti, docText(tp))
	}
	for _, href := range []string{"https://example.com/a", "about:securednsaction?do=settings&token="} {
		if findHref(tp, href) == "" {
			t.Fatalf("no link %q: %q", href, docText(tp))
		}
	}
	if findHref(tp, "about:securednsaction?do=bypass") != "" {
		t.Fatal("bypass offered without a strict resolver")
	}
	// a typed or forged action does nothing
	tp.load("about:securednsaction?do=settings&token=00")
	if u := tp.url(); strings.HasPrefix(u, "about:settings") {
		t.Fatalf("typed action opened %q", u)
	}
	tp.load("https://example.com/a")
	// "Try again" loads the address again
	n := ft.n.Load()
	waitInputDelay(t, tp)
	tp.click("sdns-retry")
	tp.waitFor("retry", func(d *Doc) bool { return ft.n.Load() > n })
	tp.idle()
	if ti := title(); ti != "This network may need you to sign in" {
		t.Fatalf("after retry: %q", ti)
	}
	// "Secure DNS settings" opens the section
	waitInputDelay(t, tp)
	tp.click("sdns-settings")
	tp.waitFor("settings", func(d *Doc) bool { return strings.HasPrefix(d.URL(), "about:settings") })
	if u := tp.url(); u != "about:settings#secure-dns" {
		t.Fatalf("settings url %q", u)
	}
}

// In strict mode the page offers the network sign-in bypass: following
// it from the page turns the bypass on and loads the address again.
func TestSecureDNSErrorPageBypass(t *testing.T) {
	prof := profile.OpenInMemory()
	p := doh.Prefs{Mode: doh.ModeStrict, Provider: "custom", Template: "https://127.0.0.1:9/dns-query", Bootstrap: []string{"127.0.0.1"}}
	if err := prof.Prefs().SetExtra(doh.PrefsKey, p.Marshal()); err != nil {
		t.Fatal(err)
	}
	l := prof.NewLoader()
	r, err := prof.SecureDNS()
	if r == nil {
		t.Fatalf("no strict resolver: %v", err)
	}
	ft := &sdnsFailTransport{}
	l.Client = &http.Client{Transport: ft}
	tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.Loader = l })
	tp.load("https://example.com/a")
	if findHref(tp, "about:securednsaction?do=bypass&token=") == "" {
		t.Fatalf("no bypass link: %q", docText(tp))
	}
	// typed: nothing
	tp.load("about:securednsaction?do=bypass&token=00")
	if !r.Status().BypassUntil.IsZero() {
		t.Fatal("typed action started the bypass")
	}
	tp.load("https://example.com/a")
	n := ft.n.Load()
	waitInputDelay(t, tp)
	tp.click("sdns-bypass")
	tp.waitFor("replay", func(d *Doc) bool { return ft.n.Load() > n })
	if r.Status().BypassUntil.IsZero() {
		t.Fatal("bypass not started")
	}
	r.Bypass(0)
}
