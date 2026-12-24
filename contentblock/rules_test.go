package contentblock

import (
	"bytes"
	"image/gif"
	"image/png"
	"strings"
	"testing"
)

func TestRedirectRules(t *testing.T) {
	e := build(t, `
||ads.example^$script,redirect=noop.js
||track.example^
||track.example/ga.js$script,redirect-rule=google-analytics_analytics.js
||img.example^$image,redirect=1x1.gif
||both.example^$redirect=noop.js:5
||both.example^$redirect-rule=noop.txt:10
||ok.example^$script,redirect-rule=noop.js
@@||ads.example/keep/*$redirect=noop.js
@@||img.example/plain^$redirect-rule
||wrongtype.example^$image,redirect=noop.js
||imp.example^$important,redirect=noop.css
@@||imp.example^
`)
	check := func(u string, typ ReqType, blocked bool, redirect string) {
		t.Helper()
		d := e.Check(&Request{URL: u, Type: typ, SourceHost: "site.com", ThirdParty: true})
		if d.Blocked != blocked || d.Redirect != redirect {
			t.Errorf("%s %v: blocked=%v redirect=%q, want %v %q (rule %q)", u, typ, d.Blocked, d.Redirect, blocked, redirect, e.RuleText(d))
		}
	}
	check("https://ads.example/x.js", TypeScript, true, "noop.js")
	check("https://ads.example/x.png", TypeImage, false, "")
	check("https://ads.example/keep/x.js", TypeScript, true, "") // redirect exception: blocked only
	check("https://track.example/ga.js", TypeScript, true, "google-analytics_analytics.js")
	check("https://track.example/other.js", TypeScript, true, "")
	check("https://ok.example/x.js", TypeScript, false, "") // redirect-rule alone does not block
	check("https://img.example/a.gif", TypeImage, true, "1x1.gif")
	check("https://img.example/plain", TypeImage, true, "")
	check("https://both.example/x", TypeXHR, true, "noop.txt") // priority 10 wins (noop.js also suits xhr)
	check("https://both.example/x.css", TypeStylesheet, true, "noop.txt")
	check("https://wrongtype.example/x.png", TypeImage, true, "") // noop.js cannot answer an image
	check("https://imp.example/x.css", TypeStylesheet, true, "noop.css")
	// rule text and list of the decision
	d := e.Check(&Request{URL: "https://ads.example/x.js", Type: TypeScript, SourceHost: "site.com", ThirdParty: true})
	if got := e.RuleText(d); got != "||ads.example^$script" {
		t.Errorf("rule text %q", got)
	}
	if got := e.RuleList(d); got != "t0" {
		t.Errorf("rule list %q", got)
	}
	// resources: the images decode, everything has a type
	for _, r := range resources {
		if r.ContentType == "" || r.Types == 0 {
			t.Errorf("%s: no type", r.Name)
		}
	}
	if r, ok := LookupResource("1x1-transparent.gif"); !ok {
		t.Error("alias not found")
	} else if _, err := gif.Decode(bytes.NewReader(r.Body())); err != nil {
		t.Errorf("gif: %v", err)
	}
	if r, ok := LookupResource("32x32-transparent.png"); !ok {
		t.Error("png not found")
	} else if im, err := png.Decode(bytes.NewReader(r.Body())); err != nil || im.Bounds().Dx() != 32 {
		t.Errorf("png: %v", err)
	}
}

func TestRemoveParam(t *testing.T) {
	e := build(t, `
$removeparam=utm_source
$removeparam=/^utm_/
$removeparam=fbclid
||shop.example^$removeparam,xhr
||shopdoc.example^$removeparam
||shopnav.example^$removeparam,doc
@@||keep.example^$removeparam=fbclid
@@||nothing.example^$removeparam
||img.example^$image,removeparam=gclid
@@||allowed.example^$document
`)
	cases := []struct {
		url  string
		typ  ReqType
		want string // "" unchanged
	}{
		{"https://a.example/p?utm_source=x&id=3&utm_medium=y#top", TypeDocument, "https://a.example/p?id=3#top"},
		{"https://a.example/p?fbclid=1", TypeScript, "https://a.example/p"},
		{"https://a.example/p?id=1", TypeScript, ""},
		{"https://a.example/p", TypeScript, ""},
		{"https://shop.example/p?a=1&b=2", TypeXHR, "https://shop.example/p"},
		{"https://shop.example/p?a=1&b=2", TypeDocument, ""}, // every parameter: never on documents unless $doc
		{"https://shopdoc.example/p?a=1", TypeXHR, ""},       // every parameter needs a type option
		{"https://shopnav.example/p?a=1", TypeDocument, "https://shopnav.example/p"},
		// protected parameters (OAuth, PKCE, SAML, CSRF) are never stripped
		{"https://shopnav.example/cb?code=1&code_verifier=3&csrf_token=4&RelayState=5&x=6", TypeDocument,
			"https://shopnav.example/cb?code=1&code_verifier=3&csrf_token=4&RelayState=5"},
		// an OAuth response (code + state) or a signed query: left alone
		{"https://shopnav.example/cb?code=1&state=2&x=6", TypeDocument, ""},
		{"https://shopnav.example/cb?SAMLResponse=5&x=6", TypeDocument, ""},
		{"https://shopnav.example/cb?st%61te=1&_xsrf=2", TypeDocument, ""},
		{"https://keep.example/p?fbclid=1&utm_source=2", TypeDocument, "https://keep.example/p?fbclid=1"},
		{"https://nothing.example/p?fbclid=1", TypeDocument, ""},
		{"https://img.example/i.png?gclid=1&x=2", TypeImage, "https://img.example/i.png?x=2"},
		{"https://img.example/i.js?gclid=1", TypeScript, ""},
		{"https://a.example/p?&&fbclid=1&&", TypeDocument, "https://a.example/p"},
		{"https://a.example/p?UTM_SOURCE=1", TypeDocument, ""}, // names are case-sensitive
	}
	for _, c := range cases {
		got, d, ok := e.RemoveParams(&Request{URL: c.url, Type: c.typ, SourceHost: "site.com", ThirdParty: true})
		if !ok {
			got = ""
		}
		if got != c.want {
			t.Errorf("%s: got %q want %q", c.url, got, c.want)
		}
		if ok && e.RuleText(d) == "" {
			t.Errorf("%s: no rule text", c.url)
		}
	}
	if _, _, ok := e.RemoveParams(&Request{URL: "https://a.example/?fbclid=1", Type: TypeScript, DocAllowed: true}); ok {
		t.Error("removeparam on an allowlisted page")
	}
	// many parameters: bounded, the rest kept as is
	u := "https://a.example/?" + strings.Repeat("x=1&", 400) + "fbclid=2"
	if got, _, ok := e.RemoveParams(&Request{URL: u, Type: TypeScript}); ok && strings.HasSuffix(got, "fbclid=2") == false {
		t.Errorf("parameters beyond the limit must be kept: %q", got[len(got)-20:])
	}
	// removeparam rules never block
	if e.Check(&Request{URL: "https://shop.example/p?a=1", Type: TypeXHR}).Blocked {
		t.Error("removeparam rule blocked")
	}
}

func TestEntityDomains(t *testing.T) {
	e := build(t, `
||ads.example^$domain=google.*
||ads2.example^$domain=~google.*
google.*##.gad
~google.co.uk,google.*##.gad2
example.*#@#.ad
##.ad
`)
	runCases(t, e, []tc{
		{"https://ads.example/x", TypeScript, "www.google.co.uk", true, true},
		{"https://ads.example/x", TypeScript, "google.fr", true, true},
		{"https://ads.example/x", TypeScript, "notgoogle.fr", true, false},
		{"https://ads.example/x", TypeScript, "google.example.com", true, false},
		{"https://ads2.example/x", TypeScript, "google.de", true, false},
		{"https://ads2.example/x", TypeScript, "bing.com", true, true},
	})
	sels := func(host string) string {
		c := e.Cosmetic(host, PageFlags{})
		c.NoteElement("ad gad gad2", "")
		return strings.Join(c.Selectors(), " ")
	}
	if s := sels("www.google.com"); !strings.Contains(s, ".gad") || !strings.Contains(s, ".gad2") {
		t.Errorf("google.com: %s", s)
	}
	if s := sels("google.co.uk"); !strings.Contains(s, ".gad") || strings.Contains(s, ".gad2") {
		t.Errorf("google.co.uk: %s", s)
	}
	if s := sels("example.org"); strings.Contains(s, ".ad ") || strings.HasSuffix(s, ".ad") {
		t.Errorf("example.org: entity exception not applied: %s", s)
	}
	// cache round trip keeps entities, redirects and removeparam
	e2, _, err := Decode(e.Encode("m"))
	if err != nil {
		t.Fatal(err)
	}
	if !e2.Check(&Request{URL: "https://ads.example/x", Type: TypeScript, SourceHost: "google.fr"}).Blocked {
		t.Error("decoded engine lost the entity")
	}
}

func TestDecodeKeepsRedirectAndParams(t *testing.T) {
	e := build(t, "||a.example^$script,redirect=noop.js\n$removeparam=utm_source\n||b.example^$domain=x.com|~y.x.com\n")
	e2, _, err := Decode(e.Encode("m"))
	if err != nil {
		t.Fatal(err)
	}
	d := e2.Check(&Request{URL: "https://a.example/x.js", Type: TypeScript})
	if !d.Blocked || d.Redirect != "noop.js" {
		t.Errorf("decoded redirect: %+v", d)
	}
	if u, _, ok := e2.RemoveParams(&Request{URL: "https://q.example/?utm_source=1&a=2", Type: TypeScript}); !ok || u != "https://q.example/?a=2" {
		t.Errorf("decoded removeparam: %q", u)
	}
	d = e2.Check(&Request{URL: "https://b.example/x.js", Type: TypeScript, SourceHost: "x.com"})
	if got := e2.RuleText(d); got != "||b.example^$domain=x.com|~y.x.com" {
		t.Errorf("rule text %q", got)
	}
}

func TestHostileListBounds(t *testing.T) {
	// CB-1: a trailing dot names the same host
	e := build(t, "||ads.test^\n||tracker.test^$third-party\n||cdn.test/collect/v2^\n")
	for _, u := range []string{"https://ads.test./x.js", "https://sub.ads.test../x.js", "https://tracker.test./p.gif",
		"https://cdn.test./collect/v2/", "https://ADS.TEST./x"} {
		if !e.Check(&Request{URL: u, Type: TypeScript, SourceHost: "site.com", ThirdParty: true}).Blocked {
			t.Errorf("CB-1: %s not blocked", u)
		}
	}
	// CB-2: huge compiled regexes are refused, their number is bounded
	big := "/" + strings.Repeat(".{1000}", 20) + "/\n"
	if st := build(t, big).Stats(); st.Network != 0 {
		t.Errorf("CB-2: a huge regex was accepted")
	}
	var lb strings.Builder
	for i := 0; i < maxRegexRules+100; i++ {
		lb.WriteString("/ad" + itoa(i+1) + "[0-9]x/\n")
	}
	if st := build(t, lb.String()).Stats(); st.Network > maxRegexRules {
		t.Errorf("CB-2: %d regex rules accepted", st.Network)
	}
	// CB-3: token-less rules and crowded buckets are bounded
	lb.Reset()
	for i := 0; i < maxNoTokRules+500; i++ {
		lb.WriteString("*" + strings.Repeat("-", i%50+1) + "^" + strings.Repeat("_", i/50) + "\n")
	}
	if st := build(t, lb.String()).Stats(); st.NoToken > maxNoTokRules {
		t.Errorf("CB-3: %d token-less rules", st.NoToken)
	}
	lb.Reset()
	for i := 0; i < maxBucketRules+500; i++ {
		lb.WriteString("/zzbucket" + strings.Repeat("-", i%40+1) + strings.Repeat("_", i/40) + "/\n")
	}
	e = build(t, lb.String())
	if n := len(e.idx[idxBlock].tokIDs); n > maxBucketRules+20 {
		t.Errorf("CB-3: bucket of %d rules", n)
	}
	// CB-3: generic selectors with a universal subject or :has() are not
	// injected everywhere; keyed or typed ones are
	e = build(t, "##:not(.z1):nth-child(100000)\n##div > :not(.a)\n##*:first-child\n##div:has(> .x)\n##div > span\n##a[href^=\"/ad\"]\n##*.ok\n")
	got := strings.Join(e.Cosmetic("x.com", PageFlags{}).Selectors(), " | ")
	if got != "div > span | a[href^=\"/ad\"] | *.ok" {
		t.Errorf("CB-3: generic sheet %q", got)
	}
	// CB-9: a padded URL still finds token-indexed rules
	e = build(t, "/trackme/pixel.gif\n||cdn.example/collect/v2^\n")
	for _, u := range []string{"https://cdn.example/" + strings.Repeat("a/", 300) + "trackme/pixel.gif?x=1",
		"https://" + strings.Repeat("a.", 270) + "cdn.example/collect/v2/",
		"https://cdn.example/" + strings.Repeat("q"+"x/", 1) + func() string {
			var b strings.Builder
			for i := 0; i < 400; i++ {
				b.WriteString("t" + itoa(i+1) + "/")
			}
			return b.String()
		}() + "trackme/pixel.gif"} {
		if !e.Check(&Request{URL: u, Type: TypeImage}).Blocked {
			var c reqCtx
			c.prepare(&Request{URL: u})
			t.Errorf("CB-9: padded URL of %d bytes not blocked (%d tokens)", len(u), len(c.tokens()))
		}
	}
}
