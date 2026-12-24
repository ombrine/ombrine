package contentblock

import (
	"strings"
	"testing"
)

// The starter list (always on while blocking is) answers blocked ad and
// analytics scripts with the local stand-ins, and strips click-tracking
// parameters from links, authentication parameters kept.
func TestStarterRedirectsAndParams(t *testing.T) {
	e := starterEngine()
	for u, want := range map[string]string{
		"https://www.google-analytics.com/analytics.js":                      "google-analytics_analytics.js",
		"https://ssl.google-analytics.com/ga.js":                             "google-analytics_ga.js",
		"https://www.googletagservices.com/tag/js/gpt.js":                    "googletagservices_gpt.js",
		"https://securepubads.g.doubleclick.net/tag/js/gpt.js":               "googletagservices_gpt.js",
		"https://pagead2.googlesyndication.com/pagead/js/adsbygoogle.js?x=1": "googlesyndication_adsbygoogle.js",
	} {
		d := e.Check(&Request{URL: u, Type: TypeScript, SourceHost: "news.example", ThirdParty: true})
		if !d.Blocked || d.Redirect != want {
			t.Errorf("%s: blocked %v redirect %q, want %q", u, d.Blocked, d.Redirect, want)
		}
		if _, ok := LookupResource(d.Redirect); !ok {
			t.Errorf("%s: no resource %q", u, d.Redirect)
		}
	}
	// a stand-in only replaces what is blocked: first-party analytics.js
	// on google-analytics.com itself is not touched
	if d := e.Check(&Request{URL: "https://www.google-analytics.com/analytics.js", Type: TypeScript, SourceHost: "www.google-analytics.com"}); d.Blocked {
		t.Errorf("first-party: %+v", d)
	}
	for _, typ := range []ReqType{TypeDocument, TypeSubdocument, TypeXHR} {
		r := &Request{URL: "https://shop.example/p?id=7&utm_source=nl&utm_campaign=x&fbclid=abc&gclid=1&state=s&iss=i", Type: typ, SourceHost: "mail.example", ThirdParty: true}
		nu, _, ok := e.RemoveParams(r)
		if !ok || nu != "https://shop.example/p?id=7&state=s&iss=i" {
			t.Errorf("%v: %q %v", typ, nu, ok)
		}
		// an OAuth callback (code + state: exact redirect_uri match) and
		// signed URLs are left alone entirely
		for _, u := range []string{"https://app.example/cb?code=C&state=S&utm_source=x",
			"https://idp.example/sso?SAMLRequest=a&RelayState=b&SigAlg=rsa&Signature=S&utm_source=x",
			"https://b.s3.example/o?X-Amz-Signature=s&X-Amz-Date=d&utm_source=x"} {
			if nu, _, ok := e.RemoveParams(&Request{URL: u, Type: typ, SourceHost: "mail.example", ThirdParty: true}); ok {
				t.Errorf("signed or callback URL changed: %s -> %s", u, nu)
			}
		}
	}
	res, _ := LookupResource("googletagservices_gpt.js")
	body := string(res.Body())
	for _, want := range []string{"googletag", "cmd", "pubads", "defineSlot", "enableServices"} {
		if !strings.Contains(body, want) {
			t.Errorf("gpt stub lacks %s", want)
		}
	}
}

// The request log's fixes: an exception for one request on one site, a
// $badfilter turning a list rule off; both undo the block.
func TestRequestLogFixes(t *testing.T) {
	list := "||media.example^$domain=news.example\n||ads.example/x/*.js\n/track[0-9]+/$script\n||cdn.example^\n"
	r := &Request{URL: "https://media.example/v/12/main.mpd?t=9", Type: TypeXHR, SourceHost: "www.news.example", ThirdParty: true}
	build := func(extra string) *Engine {
		b := NewBuilder()
		b.AddList("l", []byte(list))
		b.AddList(UserListID, []byte(extra))
		return b.Build()
	}
	e := build("")
	d := e.Check(r)
	if !d.Blocked {
		t.Fatal("not blocked")
	}
	allow := AllowRuleFor(r.URL, "www.news.example")
	if allow != "@@||media.example/v/12/main.mpd$domain=news.example" || !FixRule(allow) {
		t.Fatalf("allow rule %q", allow)
	}
	if e2 := build(allow); e2.Check(r).Blocked {
		t.Error("allow rule does not allow")
	} else if r2 := (&Request{URL: "https://media.example/v/12/main.mpd", Type: TypeXHR, SourceHost: "other.example", ThirdParty: true}); e2.Check(r2).Blocked != e.Check(r2).Blocked {
		t.Error("allow rule leaks to other sites")
	}
	for _, c := range []struct{ url string }{{r.URL}, {"https://ads.example/x/a.js"}, {"https://x.example/track12/"}, {"https://cdn.example/a"}} {
		rq := &Request{URL: c.url, Type: TypeScript, SourceHost: "news.example", ThirdParty: true}
		if c.url == r.URL {
			rq = r
		}
		d := e.Check(rq)
		if !d.Blocked {
			t.Fatalf("%s not blocked", c.url)
		}
		off := DisableRule(e.RuleText(d))
		if off == "" || !FixRule(off) {
			t.Fatalf("%s: disable rule %q from %q", c.url, off, e.RuleText(d))
		}
		if build(off).Check(rq).Blocked {
			t.Errorf("%s: %q does not turn %q off", c.url, off, e.RuleText(d))
		}
	}
	for _, bad := range []string{"||x.example^", "example.com##.ad", "@@||a.example^#x", ""} {
		if FixRule(bad) {
			t.Errorf("FixRule(%q)", bad)
		}
	}
	if DisableRule("example.com##.ad") != "" || DisableRule("@@||a^") != "" || AllowRuleFor("javascript:x", "a") != "" {
		t.Error("fix rules for the wrong kinds")
	}
}
