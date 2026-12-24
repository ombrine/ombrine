package contentblock

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/html"
	"browser/netload"
)

// Regression tests for the second blocker review (2026-12-23).

func noPanic(t *testing.T, what string, f func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s panicked: %v", what, r)
		}
	}()
	f()
}

// ":remove()" was cut at an offset of the lowercased selector: case
// mapping changes UTF-8 lengths (Ⱥ 2 bytes -> ⱥ 3 bytes).
func TestReview2RemoveUnicode(t *testing.T) {
	noPanic(t, "AddList", func() {
		NewBuilder().AddList("t", []byte("example.com##div:has-text(ȺȺȺȺȺȺȺȺȺȺ):remove()\n"))
	})
	noPanic(t, "CheckRules", func() { CheckRules("example.com##div:has-text(ȺȺȺȺȺȺȺȺȺȺ):remove()") })
	for _, s := range []string{"div:has-text(İstanbul):remove()", "div:has-text(Kelvin):remove()", "div:has-text(Ⱥbc):remove()"} {
		_, p, ok := parseProceduralRule(s)
		if !ok || p == nil || p.action != actHide {
			t.Errorf("%s: ok=%v p=%v", s, ok, p)
		}
	}
}

func TestReview2CosmeticSelector(t *testing.T) {
	for _, r := range []string{"example.com#?#div:-abp-has(.ad)", "#?#div:has-text(x)", "example.com##div:has-text(Sponsored)"} {
		var ok bool
		var sel string
		noPanic(t, r, func() { _, sel, ok = CosmeticSelector(r) })
		if ok || strings.Contains(sel, procMarker) {
			t.Errorf("%s: %q %v (procedural rules are no injectable selectors)", r, sel, ok)
		}
	}
	if d, sel, ok := CosmeticSelector(" example.com##.ad "); !ok || d != "example.com" || sel != ".ad" {
		t.Errorf("plain rule: %q %q %v", d, sel, ok)
	}
}

// Options of /regex/ rules whose last value ends in '/'.
func TestReview2RegexOptions(t *testing.T) {
	e := build(t, "||ads.example^\n@@/https|unused/$replace=/a/b/\n")
	if d := e.Check(&Request{URL: "https://ads.example/t.js", Type: TypeScript, SourceHost: "news.example", ThirdParty: true}); !d.Blocked {
		t.Errorf("$replace exception became live: %+v", d)
	}
	e = build(t, "/https|unused/$csp=script-src https://ok.example/\n")
	if d := e.Check(&Request{URL: "https://clean.example/app.js", Type: TypeScript, SourceHost: "clean.example"}); d.Blocked {
		t.Errorf("$csp rule became a blocking rule: %+v", d)
	}
	e = build(t, "/example\\.com|other/$removeparam=/^utm_/\n")
	if d := e.Check(&Request{URL: "https://example.com/app.js?utm_source=x", Type: TypeScript, SourceHost: "example.com"}); d.Blocked {
		t.Errorf("$removeparam rule blocks: %+v", d)
	}
	nu, _, ok := e.RemoveParams(&Request{URL: "https://example.com/p?utm_source=x&keep=1", Type: TypeDocument, SourceHost: "example.com"})
	if !ok || nu != "https://example.com/p?keep=1" {
		t.Errorf("regex $removeparam: %q %v", nu, ok)
	}
	// still plain regexes
	for line, want := range map[string]string{
		"/ads\\/[a-z]+\\.js/":    "/ads\\/[a-z]+\\.js/",
		"/a[/]b/$script":         "/a[/]b/",
		"/a\\/b$/$image":         "/a\\/b$/",
		"/banner/$domain=x.test": "/banner/",
	} {
		if p, _ := splitOptions(line); p != want {
			t.Errorf("splitOptions(%q) pattern %q, want %q", line, p, want)
		}
	}
	// uBO's header=/urlskip= rules (values with '/', ' ' and '$') are dropped
	for _, r := range []string{
		`/^https:\/\/[0-9a-z]{7,25}\.com\/(?:js\/)?[0-9_a-z]{6,16}(?:\.js)?$/$script,3p,to=~a.com|~b.com,header=via:/, 1\.1 google$/`,
		`/^https?:\/\/cj\.dotomi\.com\/links\/\d+\/sid\/[^\/]+\/http/$doc,to=cj.dotomi.com,urlskip=/\/sid\/[^\/]+\/(http[^?]+)/`,
	} {
		if k, _, _ := parseLine(r); k == lineNet {
			t.Errorf("unsupported rule live: %s", r)
		}
	}
}

func TestReview2ProceduralCost(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("<!doctype html><body><ul>")
	for i := 0; i < 4000; i++ {
		sb.WriteString("<li>x</li>")
	}
	sb.WriteString("</ul></body>")
	doc := html.ParseString(sb.String(), html.ParseOptions{})
	for _, r := range []string{"li:nth-child(99999):has-text(x)", "li:has(~ .nope):has-text(x)"} {
		p, ok := ParseProcedural(r)
		if !ok {
			t.Fatalf("%s refused", r)
		}
		b := NewProcBudget()
		t0 := time.Now()
		p.Select(&doc.Node, &ProcEnv{Budget: b})
		// the deadline is 50ms; allow for slow, loaded test machines
		if d := time.Since(t0); d > 400*time.Millisecond {
			t.Errorf("%s: %v", r, d)
		}
	}
	// :has() argument steps count against maxProcSteps
	chain := strings.Repeat("a ", 23) + "a"
	if _, ok := ParseProcedural("div:has(" + chain + ":has-text(x)):has(" + chain + ":has-text(y)):has(" + chain + ":has-text(z))"); ok {
		t.Error("78-step rule accepted")
	}
	// empty elements are charged
	sb.Reset()
	sb.WriteString("<!doctype html><body>")
	for i := 0; i < 5000; i++ {
		sb.WriteString("<div></div>")
	}
	doc = html.ParseString(sb.String(), html.ParseOptions{})
	p, ok := ParseProcedural("div:has-text(/" + strings.Repeat("(a|b)", 20) + "z/)")
	if !ok {
		t.Fatal("regex rule refused")
	}
	b := &ProcBudget{Visits: 400_000, Text: 8 << 20}
	p.Select(&doc.Node, &ProcEnv{Budget: b})
	if used := 400_000 - b.Visits; used < 10_000 {
		t.Errorf("5000 empty divs charged %d visits", used)
	}
	// :upward(selector) arguments are CSS: quotes protect ')'
	if _, ok := ParseProcedural(`span:upward(div[data-x="a)b"])`); !ok {
		t.Error(`:upward with a quoted ")" refused`)
	}
}

func TestReview2FixRule(t *testing.T) {
	for _, r := range []string{
		"||example.com^$domain=bank.example|badfilter",
		"||bank.example^$document,domain=bank.example|badfilter",
		"||example.com^$removeparam=badfilter",
		"||example.com^$script,domain=badfilter",
		"@@||example.com^$badfilter", // cancels an exception: blocks more
		"||example.com^",
		"example.com##.ad",
	} {
		if FixRule(r) {
			t.Errorf("FixRule(%q) accepted", r)
		}
	}
	for _, r := range []string{"@@||ads.test/a.js$domain=news.example", "||ads.test^$script,badfilter", "||ads.test^$badfilter"} {
		if !FixRule(r) {
			t.Errorf("FixRule(%q) refused", r)
		}
	}
	for _, r := range []string{"(deceptive site)", "(malware site)", "JavaScript: first-party scripts only", "@@||x.test^", "example.com##.ad"} {
		if got := DisableRule(r); got != "" {
			t.Errorf("DisableRule(%q) = %q", r, got)
		}
	}
	if got := DisableRule("/ads\\/x/"); got != "/ads\\/x/$badfilter" {
		t.Errorf("regex: %q", got)
	}
	if got := DisableRule("||ads.test^$script"); got != "||ads.test^$script,badfilter" {
		t.Errorf("options: %q", got)
	}
	for site, want := range map[string]string{
		"www.com":          "@@||ads.test/a.js$domain=www.com",
		"www.news.example": "@@||ads.test/a.js$domain=news.example",
		"www.co.uk":        "@@||ads.test/a.js$domain=www.co.uk",
		"[::1]":            "",
		"":                 "",
	} {
		if got := AllowRuleFor("https://ads.test/a.js", site); got != want {
			t.Errorf("AllowRuleFor(%q) = %q, want %q", site, got, want)
		}
	}
	for h, want := range map[string]string{"www.com": "www.com", "WWW.Example.COM.": "example.com", "::1": "", "[2001:db8::1]": "", "10.0.0.1": "10.0.0.1"} {
		if got := RuleHost(h); got != want {
			t.Errorf("RuleHost(%q) = %q, want %q", h, got, want)
		}
	}
}

func TestReview2RedirectStubs(t *testing.T) {
	e := build(t, "||www.google-analytics.com/analytics.js$redirect=google-analytics_analytics.js\n")
	if d := e.Check(&Request{URL: "https://www.google-analytics.com/analytics.js", Type: TypeXHR, SourceHost: "news.example", ThirdParty: true}); d.Redirect != "" {
		t.Errorf("library stub answers an XHR: %+v", d)
	}
	// the same stub at two priorities: dedup kept the first (lower) one
	e = build(t, "||t.example^$script,redirect=noop.js:1\n||t.example^$script,redirect=google-analytics_analytics.js:5\n||t.example^$script,redirect=noop.js:10\n")
	if d := e.Check(&Request{URL: "https://t.example/x.js", Type: TypeScript, SourceHost: "news.example", ThirdParty: true}); d.Redirect != "noop.js" {
		t.Errorf("priority: %q", d.Redirect)
	}
}

func TestReview2RemoveParam(t *testing.T) {
	e := build(t, "||auth.example^$removeparam,doc\n")
	for _, u := range []string{
		"https://auth.example/oauth?oauth_consumer_key=k&oauth_signature=sig&oauth_nonce=n&oauth_timestamp=1&oauth_token=t",
		"https://auth.example/cb?code=abc&state=xyz&iss=https%3A%2F%2Fidp.example&request=jwt",
		"https://auth.example/logout?id_token_hint=jwt&post_logout_redirect_uri=https%3A%2F%2Fapp&state=s",
		"https://auth.example/obj?X-Amz-Algorithm=A&X-Amz-Credential=c&X-Amz-Date=d&X-Amz-Signature=s",
		"https://auth.example/acs?SAMLart=AAQ&RelayState=r",
	} {
		if nu, _, ok := e.RemoveParams(&Request{URL: u, Type: TypeDocument, SourceHost: "auth.example"}); ok {
			t.Errorf("%s -> %s", u, nu)
		}
	}
	var rules strings.Builder
	for i := 0; i < 80; i++ {
		fmt.Fprintf(&rules, "$removeparam=p%d\n", i)
	}
	e = build(t, rules.String())
	if nu, _, ok := e.RemoveParams(&Request{URL: "https://site.example/x?p75=1&keep=2", Type: TypeDocument, SourceHost: "site.example"}); !ok || nu != "https://site.example/x?keep=2" {
		t.Errorf("rule 76 of 80: %q %v", nu, ok)
	}
	s := New(Options{Rules: "@@||site.example^$document\n||site.example^$removeparam=track,document,important\n"})
	u, _ := url.Parse("https://site.example/page?track=1&keep=2")
	res := s.Decide(context.Background(), &netload.Request{URL: u, Dest: netload.DestDocument}, u)
	if res.Block || res.Rewrite == nil || res.Rewrite.String() != "https://site.example/page?keep=2" {
		t.Errorf("$removeparam,important under @@$document: %+v", res)
	}
	s.Close()
}

func TestReview2ListIntegrity(t *testing.T) {
	for _, body := range []string{
		"\ufeff\n<!DOCTYPE html><html><head><title>503</title></head><body>\n/\nError 503</body></html>",
		"\ufeff  <html><body>/</body></html>",
		"! Title: x\n<html><body>oops</body></html>",
		"503 Service Temporarily Unavailable\nPlease try again later.\n/\n",
	} {
		if looksLikeFilterList([]byte(body)) {
			t.Errorf("accepted: %q", body)
		}
	}
	for _, body := range []string{
		"\ufeff[Adblock Plus 2.0]\n! Title: x\n||ads.example^\n",
		"0.0.0.0 ads.example\n0.0.0.0 t.example # tracker\n",
		"example.com##.ad\nexample.com#@#.ok\n||a.test^$csp=script-src 'self'\n",
		"||ads.example^\n",
	} {
		if !looksLikeFilterList([]byte(body)) {
			t.Errorf("refused: %q", body)
		}
	}
	// prose lines are no network rules
	if k, _, _ := parseLine("Please try again later."); k == lineNet {
		t.Error("prose became a rule")
	}
	ff := newFake()
	ff.mu.Lock()
	ff.body[listURL("easylist")] = "\ufeff\n<!DOCTYPE html><html><body>\n/\n</body></html>"
	ff.body[listURL("easyprivacy")] = "503 Service Temporarily Unavailable\nPlease try again later.\n/\n"
	ff.mu.Unlock()
	s := New(Options{Fetch: ff.fetch})
	s.updateDue(context.Background())
	if blocks(s, "https://example.org/app.js", netload.DestScript, "https://example.org/") {
		t.Error("an error page blocks the web")
	}
	s.Close()
}

func TestReview2StyleAttrMatters(t *testing.T) {
	e := build(t, "example.com##body.no-scroll:style(overflow: auto !important)\nexample.com##body[data-locked]:style(overflow: auto !important)\n")
	c := e.Cosmetic("example.com", PageFlags{})
	_ = c.Sheets()
	if !c.AttrMatters("class", "", "no-scroll", false, true) || !c.AttrMatters("data-locked", "", "1", false, true) {
		t.Error(":style() selectors do not make their attributes matter")
	}
}

// FixRule accepts only exceptions and $badfilter rules cancelling a
// blocking rule; DisableRule's output passes FixRule; nothing panics.
func FuzzFixRule(f *testing.F) {
	for _, s := range []string{
		"||example.com^$domain=bank.example|badfilter", "example.com#?#div:-abp-has(.ad)",
		"example.com##div:has-text(ȺȺȺȺȺȺȺȺȺȺ):remove()", "@@/a|b/$replace=/x/y/", "(deceptive site)",
		"JavaScript: first-party scripts only", "||ads.test^$script", "/ads\\/x/",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 4096 {
			return
		}
		if FixRule(s) {
			k, nr, _ := parseLine(strings.TrimSpace(s))
			if k != lineNet || (nr.flags&fException != 0) == nr.badfilter {
				t.Fatalf("FixRule(%q) accepted kind=%v exc=%v badfilter=%v", s, k, nr.flags&fException != 0, nr.badfilter)
			}
		}
		if d := DisableRule(s); d != "" && !FixRule(d) {
			t.Fatalf("DisableRule(%q) = %q, refused by FixRule", s, d)
		}
		_, sel, ok := CosmeticSelector(s)
		if ok && (strings.Contains(sel, procMarker) || !ValidSelector(sel)) {
			t.Fatalf("CosmeticSelector(%q) = %q", s, sel)
		}
		_ = AllowRuleFor("https://ads.test/"+s, s)
		_ = RuleHost(s)
	})
}

// My filters explains procedural rules accurately: they must name a
// site (evaluated per document, never generic).
func TestCheckRuleProceduralMessages(t *testing.T) {
	for rule, want := range map[string]string{
		"##div:has-text(Sponsored)":         "procedural rules must name a site: example.com##div:has-text(Sponsored)",
		"#?#div:-abp-contains(ad)":          "procedural rules must name a site: example.com##div:-abp-contains(ad)",
		"*##div:has-text(x)":                "procedural rules must name a site",
		"~a.example##div:has-text(x)":       "procedural rules must name a site",
		"example.com##div:xpath(//div)":     "procedural operator :xpath() is not supported",
		"##div:matches-path(/x/)":           "procedural operator :matches-path() is not supported",
		"example.com##div:has-text(x):bad(": "invalid procedural filter",
		"example.com#$?#div { color: red }": "scriptlets and style injection are not supported",
		"#$#abort-on-property-read x":       "scriptlets and style injection are not supported",
		"#%#window.x=1":                     "scriptlets and style injection are not supported",
	} {
		st, msg := CheckRule(rule)
		if st == RuleOK || !strings.HasPrefix(msg, want) {
			t.Errorf("CheckRule(%q) = %v %q, want %q", rule, st, msg, want)
		}
	}
	// plain CSS after conversion: fine without a site
	for _, rule := range []string{"example.com##div:has-text(Sponsored)", "example.com#?#div:-abp-has(.ad)", "#?#div:-abp-has(.ad)", "##div:has(> .ad)", "##div:has-text(x):remove()"} {
		if st, msg := CheckRule(rule); st != RuleOK && !(rule == "##div:has-text(x):remove()" && strings.HasPrefix(msg, "procedural rules must name a site")) {
			t.Errorf("CheckRule(%q) = %v %q", rule, st, msg)
		}
	}
}
