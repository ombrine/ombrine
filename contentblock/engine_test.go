package contentblock

import (
	"strings"
	"testing"
)

func build(t testing.TB, lists ...string) *Engine {
	t.Helper()
	b := NewBuilder()
	for i, l := range lists {
		b.AddList("t"+string(rune('0'+i)), []byte(l))
	}
	return b.Build()
}

type tc struct {
	url     string
	typ     ReqType
	src     string
	third   bool
	blocked bool
}

func runCases(t *testing.T, e *Engine, cases []tc) {
	t.Helper()
	for _, c := range cases {
		d := e.Check(&Request{URL: c.url, Type: c.typ, SourceHost: c.src, ThirdParty: c.third})
		if d.Blocked != c.blocked {
			t.Errorf("%s (%v, src %s, 3p %v): blocked=%v want %v (filter %q)", c.url, c.typ, c.src, c.third, d.Blocked, c.blocked, d.Filter)
		}
	}
}

func TestNetworkBasics(t *testing.T) {
	e := build(t, `
! comment
[Adblock Plus 2.0]
||ads.example.com^
||tracker.net^$third-party
/banner/*/img^
-ad-300x250.
|https://left.example/
.swf|
&adtype=
@@||ads.example.com/allowed^
||cdn.example.org/ads/$script,domain=news.com|~sports.news.com
||images.example^$image
||noimg.example^$~image
||important.example^$important
@@||important.example^
/ads\d+\.js/$script
||casesensitive.example/Path$match-case
||doc.example^$document
`)
	runCases(t, e, []tc{
		{"https://ads.example.com/x.js", TypeScript, "a.com", true, true},
		{"https://sub.ads.example.com/x.js", TypeScript, "a.com", true, true},
		{"https://notads.example.com/x.js", TypeScript, "a.com", true, false},
		{"https://ads.example.com.evil.org/x.js", TypeScript, "a.com", true, false},
		{"https://ads.example.com:8443/x", TypeImage, "a.com", true, true},
		{"https://ads.example.com/allowed/x.js", TypeScript, "a.com", true, false},
		{"https://tracker.net/p.gif", TypeImage, "a.com", true, true},
		{"https://tracker.net/p.gif", TypeImage, "tracker.net", false, false},
		{"https://x.com/banner/foo/img/a.png", TypeImage, "x.com", false, true},
		{"https://x.com/banner/foo/img.png", TypeImage, "x.com", false, false},
		{"https://x.com/banner/img.png", TypeImage, "x.com", false, false},
		{"https://x.com/a-ad-300x250.png", TypeImage, "x.com", false, true},
		{"https://left.example/x", TypeScript, "x.com", true, true},
		{"https://www.left.example/x", TypeScript, "x.com", true, false},
		{"https://x.com/movie.swf", TypeObject, "x.com", false, true},
		{"https://x.com/movie.swf?x", TypeObject, "x.com", false, false},
		{"https://x.com/q?a=1&adtype=2", TypeXHR, "x.com", false, true},
		{"https://cdn.example.org/ads/a.js", TypeScript, "news.com", true, true},
		{"https://cdn.example.org/ads/a.js", TypeScript, "www.news.com", true, true},
		{"https://cdn.example.org/ads/a.js", TypeScript, "sports.news.com", true, false},
		{"https://cdn.example.org/ads/a.js", TypeScript, "other.com", true, false},
		{"https://cdn.example.org/ads/a.css", TypeStylesheet, "news.com", true, false},
		{"https://images.example/a.png", TypeImage, "x.com", true, true},
		{"https://images.example/a.js", TypeScript, "x.com", true, false},
		{"https://noimg.example/a.png", TypeImage, "x.com", true, false},
		{"https://noimg.example/a.js", TypeScript, "x.com", true, true},
		{"https://important.example/a.js", TypeScript, "x.com", true, true},
		{"https://x.com/ads123.js", TypeScript, "x.com", false, true},
		{"https://x.com/ADS123.JS", TypeScript, "x.com", false, true},
		{"https://x.com/adsx.js", TypeScript, "x.com", false, false},
		{"https://casesensitive.example/Path", TypeScript, "x.com", true, true},
		{"https://casesensitive.example/path", TypeScript, "x.com", true, false},
		// top-level documents only by $document rules
		{"https://ads.example.com/", TypeDocument, "ads.example.com", false, false},
		{"https://doc.example/page", TypeDocument, "doc.example", false, true},
		{"https://doc.example/x.js", TypeScript, "x.com", true, false},
	})
}

func TestUnsupportedOptionsIgnored(t *testing.T) {
	e := build(t, `
||redirect.example^$script,redirect=no-such-resource.js
||removeparam.example^$removeparam=~utm_source
||csp.example^$csp=script-src 'none'
||popup.example^$popup
||method.example^$method=post
||mixed.example^$script,popup
||entity.example^$domain=google.*
||header.example^$header=via:1.1 google
`)
	runCases(t, e, []tc{
		{"https://redirect.example/a.js", TypeScript, "x.com", true, false},
		{"https://removeparam.example/a?utm_source=1", TypeXHR, "x.com", true, false},
		{"https://csp.example/", TypeSubdocument, "x.com", true, false},
		{"https://popup.example/a", TypeScript, "x.com", true, false},
		{"https://method.example/a", TypeXHR, "x.com", true, false},
		{"https://mixed.example/a.js", TypeScript, "x.com", true, true},
		{"https://mixed.example/a.png", TypeImage, "x.com", true, false},
		{"https://entity.example/a.js", TypeScript, "google.com", true, true}, // entities are supported now
		{"https://entity.example/a.js", TypeScript, "example.com", true, false},
		{"https://header.example/a.js", TypeScript, "x.com", true, false},
	})
}

func TestBadfilterAndDocumentException(t *testing.T) {
	e := build(t, `
||bad.example^
||bad.example^$badfilter
||ads.example^
@@||allowlisted.example^$document
@@||nogeneric.example^$generichide
@@||nocosm.example^$elemhide
`)
	runCases(t, e, []tc{
		{"https://bad.example/a.js", TypeScript, "x.com", true, false},
		{"https://ads.example/a.js", TypeScript, "x.com", true, true},
	})
	if pf := e.CheckPage("https://www.allowlisted.example/page", "", false); !pf.Document || !pf.ElemHide {
		t.Errorf("document exception: %+v", pf)
	}
	if pf := e.CheckPage("https://nogeneric.example/", "", false); pf.Document || !pf.GenericHide || pf.ElemHide {
		t.Errorf("generichide: %+v", pf)
	}
	if pf := e.CheckPage("https://nocosm.example/", "", false); pf.Document || !pf.ElemHide {
		t.Errorf("elemhide: %+v", pf)
	}
	if pf := e.CheckPage("https://other.example/", "", false); pf != (PageFlags{}) {
		t.Errorf("no flags expected: %+v", pf)
	}
	// $generichide must not act as a request exception
	e2 := build(t, "||nogeneric.example^\n@@||nogeneric.example^$generichide\n")
	if !e2.Check(&Request{URL: "https://nogeneric.example/a.js", Type: TypeScript, SourceHost: "x.com", ThirdParty: true}).Blocked {
		t.Error("generichide exception unblocked a request")
	}
	// DocAllowed lets only important rules through
	e3 := build(t, "||a.example^\n||b.example^$important\n")
	if e3.Check(&Request{URL: "https://a.example/", Type: TypeScript, DocAllowed: true}).Blocked {
		t.Error("DocAllowed: plain rule blocked")
	}
	if !e3.Check(&Request{URL: "https://b.example/", Type: TypeScript, DocAllowed: true}).Blocked {
		t.Error("DocAllowed: important rule did not block")
	}
}

func TestPreprocessorAndHosts(t *testing.T) {
	e := build(t, `
!#if env_chromium
||chromium-only.example^
!#else
||not-chromium.example^
!#endif
!#if !cap_html_filtering
||nohtml.example^
!#endif
0.0.0.0 hosts.example
127.0.0.1 localhost
`)
	runCases(t, e, []tc{
		{"https://chromium-only.example/", TypeScript, "x.com", true, false},
		{"https://not-chromium.example/", TypeScript, "x.com", true, true},
		{"https://nohtml.example/", TypeScript, "x.com", true, true},
		{"https://hosts.example/", TypeImage, "x.com", true, true},
	})
}

func TestGlobMatcher(t *testing.T) {
	cases := []struct {
		p      string
		flags  uint16
		u      string
		expect bool
	}{
		{"ads", 0, "https://x.com/ads.js", true},
		{"a*b*c", 0, "https://x.com/aXXbYYc", true},
		{"a*b*c", 0, "https://x.com/aXXcYYb", false},
		{"foo^", 0, "https://x.com/foo", true},
		{"foo^", 0, "https://x.com/foo/", true},
		{"foo^", 0, "https://x.com/foobar", false},
		{"foo^bar", 0, "https://x.com/foo?bar", true},
		{"foo^bar", 0, "https://x.com/foo.bar", false},
		{"x.com/", fHostAnchor, "https://www.x.com/", true},
		{"x.com/", fHostAnchor, "https://wwwx.com/", false},
		{"js", fRightAnchor, "https://x.com/a.js", true},
		{"js", fRightAnchor, "https://x.com/a.jsx", false},
		{"https:", fLeftAnchor, "https://x.com/", true},
		{"x.com^", fHostAnchor | fRightAnchor, "https://x.com/", true},
		{"x.com^", fHostAnchor | fRightAnchor, "https://x.com/a", false},
		{"x.com/^", fHostAnchor | fRightAnchor, "https://x.com/", true},
	}
	for _, c := range cases {
		hs, he, _ := hostSpan(c.u)
		if got := matchPattern(c.p, c.flags, c.u, hs, he); got != c.expect {
			t.Errorf("match(%q, %b, %q) = %v", c.p, c.flags, c.u, got)
		}
	}
}

func TestCosmetic(t *testing.T) {
	e := build(t, `
##.ad-banner
##.sponsor > img
###top-ad
##div[id^="google_ads_"]
##a[href*="/adclick?"]
example.com##.example-only
example.com,~shop.example.com##.not-shop
~nogen.example##.generic-excluded
example.com#@#.ad-banner
##.ad-banner:has-text(Sponsored)
##+js(set-constant, x, 1)
example.com##+js(abort-on-property-read, y)
##.bad{color:red}
###x;y
#@#.globally-off
##.globally-off
`)
	st := e.Stats()
	if st.GenericKeyed != 4 || st.GenericAttrKeyed != 1 || st.GenericOther != 1 {
		t.Errorf("stats %+v", st)
	}
	c := e.Cosmetic("www.example.com", PageFlags{})
	if c == nil {
		t.Fatal("nil cosmetic")
	}
	if !c.NoteElement("x sponsor y", "") {
		t.Error("sponsor not keyed")
	}
	if c.NoteElement("ad-banner", "") {
		t.Error("ad-banner excepted on example.com")
	}
	c.NoteElement("", "top-ad")
	c.NoteElement("generic-excluded", "")
	if !c.NoteElement("", "google_ads_1") {
		t.Error("id prefix not keyed")
	}
	sels := strings.Join(c.Selectors(), "\n")
	for _, want := range []string{`div[id^="google_ads_"]`, `a[href*="/adclick?"]`, ".example-only", ".not-shop", ".sponsor > img", "#top-ad", ".generic-excluded"} {
		if !strings.Contains(sels, want) {
			t.Errorf("missing %q in\n%s", want, sels)
		}
	}
	for _, bad := range []string{"has-text", "+js", "color:red", "globally-off", "x;y"} {
		if strings.Contains(sels, bad) {
			t.Errorf("unexpected %q in\n%s", bad, sels)
		}
	}
	sheets := c.Sheets()
	if len(sheets) != 2 {
		t.Fatalf("sheets: %d", len(sheets))
	}
	// shop.example.com: not-shop excluded
	c2 := e.Cosmetic("shop.example.com", PageFlags{})
	if s := strings.Join(c2.Selectors(), "\n"); strings.Contains(s, ".not-shop") || !strings.Contains(s, ".example-only") {
		t.Errorf("shop: %s", s)
	}
	c3 := e.Cosmetic("nogen.example", PageFlags{})
	c3.NoteElement("generic-excluded", "")
	if s := strings.Join(c3.Selectors(), "\n"); strings.Contains(s, ".generic-excluded") {
		t.Errorf("nogen: %s", s)
	}
	if e.Cosmetic("example.com", PageFlags{ElemHide: true}) != nil {
		t.Error("elemhide: cosmetic not nil")
	}
	c4 := e.Cosmetic("example.com", PageFlags{GenericHide: true})
	c4.NoteElement("", "google_ads_1")
	if s := strings.Join(c4.Selectors(), "\n"); strings.Contains(s, "google_ads") || !strings.Contains(s, ".example-only") {
		t.Errorf("generichide: %s", s)
	}
}

func TestAttrMatters(t *testing.T) {
	e := build(t, "##div[id^=\"google_ads_\"]\n##.sponsor > img\n##[data-ad]\n")
	c := e.Cosmetic("x.com", PageFlags{})
	c.Sheets()
	c.NoteElement("sponsor", "")
	c.NoteElement("", "google_ads_0")
	c.Sheets()
	if !c.AttrMatters("id", "", "google_ads_1", false, true) {
		t.Error("id prefix")
	}
	if c.AttrMatters("id", "a", "b", true, true) {
		t.Error("unrelated id")
	}
	if !c.AttrMatters("class", "a", "a sponsor", true, true) {
		t.Error("class added")
	}
	if c.AttrMatters("class", "a", "a b", true, true) {
		t.Error("unrelated class")
	}
	if c.AttrMatters("data-ad", "", "", false, true) {
		t.Error("[data-ad] is attribute-keyed: not active before NoteAttr")
	}
	if !c.NoteAttr("data-ad", "") {
		t.Error("NoteAttr did not activate [data-ad]")
	}
	c.Sheets()
	if !c.AttrMatters("data-ad", "", "", false, true) {
		t.Error("presence")
	}
	if c.AttrMatters("title", "", "x", false, true) {
		t.Error("unrelated attr")
	}
}

func TestSerializeRoundTrip(t *testing.T) {
	src := `
||ads.example.com^
||tracker.net^$third-party
/banner/*/img^
||cdn.example.org/ads/$script,domain=news.com|~sports.news.com
/ads\d+\.js/$script
@@||ads.example.com/allowed^
||important.example^$important
##.ad-banner
example.com##.example-only
example.com#@#.ad-banner
##div[id^="google_ads_"]
`
	e := build(t, src)
	data := e.Encode("meta-1")
	d, meta, err := Decode(data)
	if err != nil || meta != "meta-1" {
		t.Fatalf("decode: %v %q", err, meta)
	}
	if m, err := DecodeMeta(data); err != nil || m != "meta-1" {
		t.Fatalf("DecodeMeta: %v %q", err, m)
	}
	for _, c := range []tc{
		{"https://ads.example.com/x.js", TypeScript, "a.com", true, true},
		{"https://ads.example.com/allowed/x.js", TypeScript, "a.com", true, false},
		{"https://cdn.example.org/ads/a.js", TypeScript, "news.com", true, true},
		{"https://cdn.example.org/ads/a.js", TypeScript, "sports.news.com", true, false},
		{"https://x.com/ads42.js", TypeScript, "x.com", false, true},
		{"https://important.example/", TypeImage, "x.com", true, true},
	} {
		r := &Request{URL: c.url, Type: c.typ, SourceHost: c.src, ThirdParty: c.third}
		if a, b := e.Check(r).Blocked, d.Check(r).Blocked; a != b || a != c.blocked {
			t.Errorf("%s: orig %v decoded %v want %v", c.url, a, b, c.blocked)
		}
	}
	if a, b := strings.Join(e.Cosmetic("example.com", PageFlags{}).Selectors(), ","), strings.Join(d.Cosmetic("example.com", PageFlags{}).Selectors(), ","); a != b {
		t.Errorf("cosmetic differs: %q vs %q", a, b)
	}
	// corruption is detected
	for _, i := range []int{0, 8, len(data) / 2, len(data) - 1} {
		bad := append([]byte(nil), data...)
		bad[i] ^= 0x55
		if _, _, err := Decode(bad); err == nil {
			t.Errorf("corruption at %d not detected", i)
		}
	}
	if _, _, err := Decode(data[:len(data)/2]); err == nil {
		t.Error("truncation not detected")
	}
}

func TestParseExpires(t *testing.T) {
	for in, want := range map[string]int{"4 days (update frequency)": 96, "12 hours": 12, "1 day": 24, "soon": 0, "": 0} {
		if got := parseExpires(in); got != want {
			t.Errorf("parseExpires(%q) = %d want %d", in, got, want)
		}
	}
}

func TestAttrKeyedGeneric(t *testing.T) {
	for _, tc := range []struct{ sel, key string }{
		{`a[href^="https://ads.example.com/click?"]`, "h:ads.example.com"},
		{`a[href="http://x.test"]`, "h:x.test"},
		{`a[href^="https://ads.example"]`, ""}, // the host may go on
		{`[href^="https://t.test/"] > img`, "h:t.test"},
		{`div[data-ad-slot]`, "a:data-ad-slot"},
		{`div[data-ad^="x" i]`, ""},
		{`div:not([data-x])`, ""},
		{`div[style] [data-sponsor="1"]`, "a:data-sponsor"},
		{`a[href*="/adclick?"]`, ""},
		{`.cls[data-x]`, "a:data-x"},
		{`[a="x"],[b]`, ""},
		{`div[id^="google_ads_iframe"]`, "i:goo"},
		{`[class^="ad-"]`, "c:ad-"},
		{`[class^="ad"]`, ""},
		{`div[data-x][id^="abcd"]`, "i:abc"},
		{`div[id*="sponsor"]`, ""},
	} {
		if got := attrKey(tc.sel); got != tc.key {
			t.Errorf("attrKey(%s) = %q, want %q", tc.sel, got, tc.key)
		}
	}
	e := build(t, "##a[href^=\"https://ads.example.com/\"]\n##div[data-ad-slot]\n##a[href*=\"/adclick?\"]\n")
	if st := e.Stats(); st.GenericAttrKeyed != 2 || st.GenericOther != 1 {
		t.Fatalf("stats %+v", st)
	}
	c := e.Cosmetic("news.test", PageFlags{})
	if got := c.Selectors(); len(got) != 1 {
		t.Fatalf("initial selectors %q", got)
	}
	if c.NoteAttr("href", "https://other.test/") || c.NoteAttr("href", "/rel") || c.NoteAttr("title", "x") {
		t.Error("unrelated attributes activated selectors")
	}
	if !c.NoteAttr("href", "https://ads.example.com/x") || !c.NoteAttr("data-ad-slot", "") {
		t.Error("keyed attributes did not activate")
	}
	if c.NoteAttr("href", "https://ads.example.com/y") {
		t.Error("activated twice")
	}
	if got := c.Selectors(); len(got) != 3 {
		t.Errorf("selectors %q", got)
	}
	e = build(t, "##div[id^=\"google_ads_iframe\"]\n##[class^=\"ad-box\"]\n")
	c = e.Cosmetic("news.test", PageFlags{})
	if c.NoteElement("x", "goal") || c.NoteElement("adx", "") {
		t.Error("prefix keys activated by unrelated values")
	}
	if !c.NoteElement("", "google_ads_iframe_1") || !c.NoteElement("ad-boxed big", "") {
		t.Error("prefix keys not activated")
	}
}
