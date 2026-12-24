package contentblock

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"browser/netload"
)

// consentCulprits are the two EasyPrivacy rules that block Google's
// consent page's logging requests (easyprivacy_general.txt and
// easyprivacy_specific.txt, December 2026).
const consentCulprits = "/log?format=\n||google.com/log^$domain=~accounts.google.com\n"

const consentLogURL = "https://play.google.com/log?format=json&hasfast=true&authuser=0"

func consentEngine(withCulprits bool) *Engine {
	b := NewBuilder()
	b.AddList(BuiltinID, []byte(starterList))
	if withCulprits {
		b.AddList("easyprivacy", []byte(consentCulprits))
	}
	return b.Build()
}

// TestConsentLogStub: on consent.google.* and consent.youtube.com the
// blocked play.google.com/log requests get the empty noop.txt answer
// (failing them makes the consent choice loop); everywhere else they stay
// plain blocks, and nothing that is not blocked is touched.
func TestConsentLogStub(t *testing.T) {
	e := consentEngine(true)
	for _, c := range []struct {
		src      string
		typ      ReqType
		redirect string
	}{
		{"consent.google.com", TypeXHR, "noop.txt"},
		{"consent.google.com", TypePing, "noop.txt"},
		{"consent.google.fr", TypeXHR, "noop.txt"},
		{"consent.youtube.com", TypeXHR, "noop.txt"},
		{"translate.google.com", TypeXHR, ""},
		{"www.google.com", TypeXHR, ""},
		{"www.youtube.com", TypeXHR, ""},
		{"consent.google.com", TypeImage, ""}, // not an xhr/ping: plain block
	} {
		d := e.Check(&Request{URL: consentLogURL, Type: c.typ, SourceHost: c.src})
		if !d.Blocked || d.Redirect != c.redirect {
			t.Errorf("%s %v: blocked %v redirect %q, want blocked, %q", c.src, c.typ, d.Blocked, d.Redirect, c.redirect)
		}
		// the deciding rule is EasyPrivacy's (what about:blocked shows)
		if got := e.RuleList(d); got != "easyprivacy" {
			t.Errorf("%s: deciding list %q (rule %q)", c.src, got, e.RuleText(d))
		}
		if c.src == "consent.google.com" && c.typ == TypeXHR {
			t.Logf("deciding rule for %s from %s: %s (%s)", consentLogURL, c.src, e.RuleText(d), e.RuleList(d))
			if rt := e.RuleText(d); rt != "/log?format=" && rt != "||google.com/log^$domain=~accounts.google.com" {
				t.Errorf("deciding rule %q", rt)
			}
		}
	}
	// accounts.google.com is exempted by the second rule but still
	// matches the generic one
	if d := e.Check(&Request{URL: consentLogURL, Type: TypeXHR, SourceHost: "accounts.google.com"}); !d.Blocked || e.RuleText(d) != "/log?format=" {
		t.Errorf("accounts.google.com: %+v %q", d, e.RuleText(d))
	}
	// the stand-in only answers blocked requests: with the starter list
	// alone the logging request is not blocked at all
	if d := consentEngine(false).Check(&Request{URL: consentLogURL, Type: TypeXHR, SourceHost: "consent.google.com"}); d.Blocked || d.Redirect != "" {
		t.Errorf("starter alone: %+v", d)
	}
	// a user's `@@...$redirect-rule` exception turns the stand-in off
	b := NewBuilder()
	b.AddList(BuiltinID, []byte(starterList))
	b.AddList("easyprivacy", []byte(consentCulprits))
	b.AddList(UserListID, []byte("@@||play.google.com/log^$redirect-rule=noop.txt\n"))
	if d := b.Build().Check(&Request{URL: consentLogURL, Type: TypeXHR, SourceHost: "consent.google.com"}); !d.Blocked || d.Redirect != "" {
		t.Errorf("redirect-rule exception: %+v", d)
	}
}

// TestConsentLogStubLoader: through netload, the consent page's
// credentialed cross-origin POST with custom headers gets its preflight
// granted and the empty stand-in, with nothing dialled; the page log
// records one redirected request (not the preflight too).
func TestConsentLogStubLoader(t *testing.T) {
	s := New(Options{})
	s.eng.Store(consentEngine(true))
	var dials atomic.Int64
	l := &netload.Loader{Blocker: s}
	l.LookupIP = func(ctx context.Context, host string) ([]netipAddr, error) {
		dials.Add(1)
		return nil, context.Canceled
	}
	top := mustURL("https://consent.google.com/c/o?continue=https://translate.google.com/")
	pg := s.NewPage(top, nil)
	ctx := WithPage(context.Background(), pg)
	u := mustURL(consentLogURL)
	ph := http.Header{}
	ph.Set("Origin", "https://consent.google.com")
	ph.Set("Access-Control-Request-Method", "POST")
	ph.Set("Access-Control-Request-Headers", "content-encoding,x-goog-authuser")
	pre, err := l.Fetch(ctx, netload.Request{URL: u, Method: "OPTIONS", Header: ph, Initiator: top, TopLevel: top,
		Credentials: netload.CredentialsOmit, Cache: netload.CacheNoStore})
	if err != nil {
		t.Fatal(err)
	}
	if pre.Status != 204 || pre.Header.Get("Access-Control-Allow-Origin") != "https://consent.google.com" ||
		pre.Header.Get("Access-Control-Allow-Methods") != "POST" ||
		pre.Header.Get("Access-Control-Allow-Headers") != "content-encoding,x-goog-authuser" || len(pre.Body) != 0 {
		t.Fatalf("preflight: %d %v %q", pre.Status, pre.Header, pre.Body)
	}
	h := http.Header{}
	h.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
	h.Set("X-Goog-AuthUser", "0")
	resp, err := l.Fetch(ctx, netload.Request{URL: u, Method: "POST", Header: h, Body: []byte("[[1]]"), Initiator: top, TopLevel: top,
		Credentials: netload.CredentialsInclude})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != 200 || len(resp.Body) != 0 || resp.Method != "POST" ||
		resp.Header.Get("Access-Control-Allow-Credentials") != "true" || !strings.HasPrefix(resp.ContentType, "text/plain") {
		t.Fatalf("stand-in: %d %q %v %q", resp.Status, resp.Method, resp.Header, resp.Body)
	}
	if dials.Load() != 0 {
		t.Errorf("%d lookups", dials.Load())
	}
	log, _ := pg.Log()
	if len(log) != 1 || log[0].Action != ActionRedirected || log[0].Redirect != "noop.txt" || log[0].List != "easyprivacy" {
		t.Errorf("log %+v", log)
	}
	if n := pg.Blocked(); n != 1 {
		t.Errorf("blocked count %d, want 1", n)
	}
	// the same request from Translate itself stays blocked
	tr := mustURL("https://translate.google.com/")
	pg2 := s.NewPage(tr, nil)
	if _, err := l.Fetch(WithPage(context.Background(), pg2), netload.Request{URL: u, Method: "POST", Initiator: tr, TopLevel: tr}); err == nil {
		t.Error("translate.google.com: not blocked")
	}
}
