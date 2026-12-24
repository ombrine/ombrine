package csp

import (
	"crypto/sha256"
	"encoding/base64"
	"net/url"
	"strings"
	"testing"
)

func mustURL(t testing.TB, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

var selfA = Self{Scheme: "https", Host: "a.test"}

func list(t testing.TB, hdr string) *List {
	return NewList(ParseHeader(hdr, Enforce, selfA)...)
}

func TestParseBasics(t *testing.T) {
	ps := ParseHeader("default-src 'self'; IMG-SRC *; img-src 'none'; foo bar, script-src 'none'", Enforce, selfA)
	if len(ps) != 2 {
		t.Fatalf("policies = %d", len(ps))
	}
	if txt, ok := ps[0].Directive(ImgSrc); !ok || txt != "IMG-SRC *" {
		t.Errorf("img-src = %q %v (first wins, text as delivered)", txt, ok)
	}
	w := strings.Join(ps[0].Warnings, "|")
	if !strings.Contains(w, "Ignoring duplicate Content-Security-Policy directive 'img-src'.") ||
		!strings.Contains(w, "Unrecognized Content-Security-Policy directive 'foo'.") {
		t.Errorf("warnings: %q", w)
	}
	if ps[1].Raw != "script-src 'none'" {
		t.Errorf("raw = %q", ps[1].Raw)
	}
	if len(ParseHeader(" , ;, ", Enforce, selfA)) != 1 {
		// ";" alone is a policy with no directives
		t.Errorf("empty policies")
	}
}

func TestMetaDropsDirectives(t *testing.T) {
	ps := ParseMeta("sandbox; frame-ancestors 'none'; report-uri /r; img-src 'none'", selfA)
	if len(ps) != 1 {
		t.Fatal(len(ps))
	}
	p := ps[0]
	for _, d := range []string{Sandbox, FrameAncestors, ReportURI} {
		if _, ok := p.Directive(d); ok {
			t.Errorf("meta kept %s", d)
		}
	}
	if len(p.Warnings) != 3 {
		t.Errorf("warnings %q", p.Warnings)
	}
	if len(NewList(ps...).SandboxTokens()) != 0 {
		t.Errorf("meta sandbox applied")
	}
}

func TestRequestFallback(t *testing.T) {
	l := list(t, "default-src 'none'; script-src 'self' https://cdn.test/js/")
	cases := []struct {
		dir, u string
		ok     bool
	}{
		{ImgSrc, "https://a.test/x.png", false},
		{ScriptSrcElem, "https://a.test/x.js", true},
		{ScriptSrcElem, "https://cdn.test/js/a.js", true},
		{ScriptSrcElem, "https://cdn.test/other.js", false},
		{ScriptSrcElem, "http://cdn.test/js/a.js", false},
		{WorkerSrc, "https://a.test/w.js", true},
		{ConnectSrc, "https://a.test/api", false},
		{BaseURI, "https://evil.test/", true}, // no fallback
		{FormAction, "https://evil.test/", true},
	}
	for _, c := range cases {
		r := l.CheckRequest(Request{Directive: c.dir, URL: mustURL(t, c.u)})
		if r.Allowed != c.ok {
			t.Errorf("%s %s: allowed=%v want %v", c.dir, c.u, r.Allowed, c.ok)
		}
		if !r.Allowed && len(r.Violations) != 1 {
			t.Errorf("%s %s: violations %d", c.dir, c.u, len(r.Violations))
		}
	}
	r := l.CheckRequest(Request{Directive: ImgSrc, URL: mustURL(t, "https://u:p@a.test/x.png#f")})
	v := r.Violations[0]
	if v.EffectiveDirective != ImgSrc || v.Directive != DefaultSrc || v.BlockedURI != "https://a.test/x.png" {
		t.Errorf("violation %+v", v)
	}
	want := `Loading the image 'https://a.test/x.png#f' violates the following Content Security Policy directive: "default-src 'none'". Note that 'img-src' was not explicitly set, so 'default-src' is used as a fallback. The action has been blocked.`
	if got := v.ConsoleMessage(); got != want {
		t.Errorf("message\n got %s\nwant %s", got, want)
	}
}

func TestSourceMatching(t *testing.T) {
	cases := []struct {
		src, u string
		ok     bool
	}{
		{"*", "https://x.test/", true},
		{"*", "wss://x.test/", true},
		{"*", "data:image/png,x", false},
		{"*", "blob:https://a.test/1", false},
		{"data:", "data:image/png,x", true},
		{"http:", "https://x.test/", true},
		{"https:", "http://x.test/", false},
		{"'self'", "https://a.test:443/p", true},
		{"'self'", "wss://a.test/", true},
		{"'self'", "http://a.test/", false},
		{"'self'", "https://a.test:8443/", false},
		{"*.b.test", "https://c.b.test/", true},
		{"*.b.test", "https://b.test/", false},
		{"b.test", "https://B.TEST/", true},
		{"b.test", "http://b.test/", false}, // self scheme https
		{"http://b.test", "https://b.test/", true},
		{"http://b.test:80", "https://b.test/", true},
		{"b.test:8080", "https://b.test:8080/", true},
		{"b.test:*", "https://b.test:9/", true},
		{"b.test", "https://b.test:8080/", false},
		{"b.test/p/", "https://b.test/p/q", true},
		{"b.test/p", "https://b.test/p/q", false},
		{"b.test/p", "https://b.test/p", true},
		{"b.test/a%20b", "https://b.test/a%20b", true},
		{"'none'", "https://a.test/", false},
		{"[::1]", "https://[::1]/", false},
	}
	for _, c := range cases {
		l := list(t, "img-src "+c.src)
		if got := l.CheckRequest(Request{Directive: ImgSrc, URL: mustURL(t, c.u)}).Allowed; got != c.ok {
			t.Errorf("img-src %s vs %s: %v want %v", c.src, c.u, got, c.ok)
		}
	}
	// paths are ignored after a redirect
	l := list(t, "img-src b.test/only")
	if !l.CheckRequest(Request{Directive: ImgSrc, URL: mustURL(t, "https://b.test/other"), Redirected: true}).Allowed {
		t.Errorf("redirect path")
	}
}

func b64sha256(s string) string {
	h := sha256.Sum256([]byte(s))
	return base64.StdEncoding.EncodeToString(h[:])
}

func TestInlineScript(t *testing.T) {
	src := "alert(1)"
	h := b64sha256(src)
	cases := []struct {
		pol   string
		kind  InlineKind
		nonce string
		ok    bool
	}{
		{"script-src 'unsafe-inline'", InlineScript, "", true},
		{"script-src 'self'", InlineScript, "", false},
		{"script-src 'nonce-abc'", InlineScript, "abc", true},
		{"script-src 'nonce-abc'", InlineScript, "abd", false},
		{"script-src 'nonce-abc' 'unsafe-inline'", InlineScript, "", false},
		{"script-src 'sha256-" + h + "'", InlineScript, "", true},
		{"script-src 'sha256-" + strings.NewReplacer("+", "-", "/", "_").Replace(strings.TrimRight(h, "=")) + "'", InlineScript, "", true},
		{"script-src 'sha256-" + h + "'", InlineScriptAttr, "", false},
		{"script-src 'unsafe-hashes' 'sha256-" + h + "'", InlineScriptAttr, "", true},
		{"script-src 'unsafe-inline'", InlineScriptAttr, "", true},
		{"script-src 'unsafe-inline' 'strict-dynamic'", InlineScriptAttr, "", false},
		{"script-src 'nonce-abc'", InlineScriptAttr, "abc", false},
		{"script-src-attr 'unsafe-inline'; script-src 'none'", InlineScriptAttr, "", true},
		{"script-src-elem 'none'; script-src 'unsafe-inline'", InlineScript, "", false},
		{"style-src 'unsafe-inline'", InlineScript, "", true},
		{"default-src 'self'", InlineNavigation, "", false},
		{"style-src 'nonce-n'", InlineStyle, "n", true},
		{"style-src 'nonce-n'", InlineStyleAttr, "n", false},
	}
	for _, c := range cases {
		r := list(t, c.pol).CheckInline(c.kind, c.nonce, src)
		if r.Allowed != c.ok {
			t.Errorf("%q kind %d nonce %q: %v want %v", c.pol, c.kind, c.nonce, r.Allowed, c.ok)
		}
	}
	r := list(t, "script-src 'self'").CheckInline(InlineScript, "", src)
	want := `Executing inline script violates the following Content Security Policy directive 'script-src 'self''. Either the 'unsafe-inline' keyword, a hash ('sha256-` + h + `'), or a nonce ('nonce-...') is required to enable inline execution. The action has been blocked.`
	if got := r.Violations[0].ConsoleMessage(); got != want {
		t.Errorf("message\n got %s\nwant %s", got, want)
	}
	if r.Violations[0].BlockedURI != "inline" || r.Violations[0].EffectiveDirective != ScriptSrcElem {
		t.Errorf("%+v", r.Violations[0])
	}
	// report-sample
	r = list(t, "script-src 'report-sample'").CheckInline(InlineScript, "", strings.Repeat("é", 50))
	if s := r.Violations[0].Sample; s != strings.Repeat("é", 40) {
		t.Errorf("sample %q", s)
	}
}

func TestStrictDynamic(t *testing.T) {
	l := list(t, "script-src 'nonce-n' 'strict-dynamic' https://a.test")
	u := mustURL(t, "https://a.test/x.js")
	if l.CheckRequest(Request{Directive: ScriptSrcElem, URL: u, ParserInserted: true}).Allowed {
		t.Errorf("parser-inserted host match allowed under strict-dynamic")
	}
	if !l.CheckRequest(Request{Directive: ScriptSrcElem, URL: u, ParserInserted: true, Nonce: "n"}).Allowed {
		t.Errorf("nonce")
	}
	if !l.CheckRequest(Request{Directive: ScriptSrcElem, URL: mustURL(t, "https://z.test/x.js")}).Allowed {
		t.Errorf("non-parser-inserted")
	}
	if !l.CheckRequest(Request{Directive: WorkerSrc, URL: mustURL(t, "https://z.test/w.js")}).Allowed {
		t.Errorf("worker via script-src strict-dynamic")
	}
	if l.CheckRequest(Request{Directive: ImgSrc, URL: mustURL(t, "https://z.test/i.png")}).Allowed != true {
		t.Errorf("img-src unaffected")
	}
	if l.CheckInlineScript("", "x()", true).Allowed {
		t.Errorf("parser-inserted inline script allowed by strict-dynamic")
	}
	if !l.CheckInlineScript("", "x()", false).Allowed {
		t.Errorf("script-inserted inline script blocked under strict-dynamic")
	}
	if list(t, "script-src 'nonce-n'").CheckInlineScript("", "x()", false).Allowed {
		t.Errorf("script-inserted inline script allowed without strict-dynamic")
	}
	if l.CheckInline(InlineScriptAttr, "", "x()").Allowed {
		t.Errorf("handler allowed by strict-dynamic")
	}
}

func TestHeaderDelivered(t *testing.T) {
	self := SelfOf(mustURL(t, "https://a.test/"))
	m := NewList(ParseMeta("script-src 'none'", self)...)
	if m.HeaderDelivered() || !m.With(ParseHeader("img-src 'none'", Report, self)...).HeaderDelivered() {
		t.Errorf("HeaderDelivered")
	}
}

func TestIntegrity(t *testing.T) {
	h := b64sha256("x")
	l := list(t, "script-src 'sha256-"+h+"'")
	u := mustURL(t, "https://z.test/x.js")
	if !l.CheckRequest(Request{Directive: ScriptSrcElem, URL: u, Integrity: "sha256-" + h}).Allowed {
		t.Errorf("integrity match")
	}
	if l.CheckRequest(Request{Directive: ScriptSrcElem, URL: u, Integrity: "sha256-" + h + " sha384-AAAA"}).Allowed {
		t.Errorf("all hashes must match")
	}
}

func TestEval(t *testing.T) {
	for _, c := range []struct {
		pol        string
		eval, wasm bool
	}{
		{"img-src 'none'", true, true},
		{"script-src 'self'", false, false},
		{"script-src 'unsafe-eval'", true, true},
		{"script-src 'wasm-unsafe-eval'", false, true},
		{"default-src 'unsafe-eval'", true, true},
		{"default-src 'none'; script-src-elem 'unsafe-eval'", false, false},
	} {
		l := list(t, c.pol)
		if l.CheckEval("x").Allowed != c.eval || l.CheckWasmEval().Allowed != c.wasm {
			t.Errorf("%q", c.pol)
		}
	}
	r := list(t, "script-src 'self'").CheckEval("")
	want := `Evaluating a string as JavaScript violates the following Content Security Policy directive because 'unsafe-eval' is not an allowed source of script: "script-src 'self'".`
	if r.Violations[0].ConsoleMessage() != want || r.Violations[0].BlockedURI != "eval" {
		t.Errorf("%q", r.Violations[0].ConsoleMessage())
	}
}

func TestReportOnly(t *testing.T) {
	l := NewList(ParseHeader("img-src 'none'", Report, selfA)...)
	r := l.CheckRequest(Request{Directive: ImgSrc, URL: mustURL(t, "https://a.test/i")})
	if !r.Allowed || len(r.Violations) != 1 || !r.Violations[0].ReportOnly {
		t.Fatalf("%+v", r)
	}
	if m := r.Violations[0].ConsoleMessage(); !strings.HasPrefix(m, "Loading the image") || !strings.HasSuffix(m, "no further action has been taken.") {
		t.Errorf("%s", r.Violations[0].ConsoleMessage())
	}
	l2 := l.With(ParseHeader("img-src 'none'", Enforce, selfA)...)
	if r := l2.CheckRequest(Request{Directive: ImgSrc, URL: mustURL(t, "https://a.test/i")}); r.Allowed || len(r.Violations) != 2 {
		t.Errorf("%+v", r)
	}
	if !l.CheckRequest(Request{Directive: ImgSrc, URL: mustURL(t, "https://a.test/i")}).Allowed {
		t.Errorf("With modified the receiver")
	}
}

func TestSandboxAndUpgrade(t *testing.T) {
	l := NewList(ParseHeader("sandbox allow-scripts; upgrade-insecure-requests", Enforce, selfA)...)
	l = l.With(ParseHeader("sandbox", Report, selfA)...)
	st := l.SandboxTokens()
	if len(st) != 1 || len(st[0]) != 1 || st[0][0] != "allow-scripts" {
		t.Errorf("%q", st)
	}
	if !l.UpgradeInsecureRequests() {
		t.Errorf("uir")
	}
}

func TestBounds(t *testing.T) {
	big := strings.Repeat("img-src a.test; ", 10000)
	ps := ParseHeader(big, Enforce, selfA)
	if len(ps) != 1 || len(ps[0].dirs) > MaxDirectives {
		t.Errorf("bounds")
	}
	many := strings.Repeat("img-src a,", 1000)
	if n := len(ParseHeader(many, Enforce, selfA)); n > MaxPolicies {
		t.Errorf("policies %d", n)
	}
	srcs := "img-src" + strings.Repeat(" a.test", 2000)
	if n := len(ParseHeader(srcs, Enforce, selfA)[0].dirs[ImgSrc].list.hosts); n > MaxSources {
		t.Errorf("sources %d", n)
	}
}

func TestSelfOf(t *testing.T) {
	if s := SelfOf(mustURL(t, "https://A.test:443/x")); s != (Self{"https", "a.test", ""}) {
		t.Errorf("%+v", s)
	}
	if s := SelfOf(mustURL(t, "blob:https://a.test/uuid")); s.Host != "a.test" {
		t.Errorf("%+v", s)
	}
	if s := SelfOf(mustURL(t, "data:text/html,x")); s != (Self{}) {
		t.Errorf("%+v", s)
	}
	// zero self: 'self' matches nothing
	l := NewList(ParseHeader("img-src 'self' b.test", Enforce, Self{})...)
	if l.CheckRequest(Request{Directive: ImgSrc, URL: mustURL(t, "https://b.test/")}).Allowed {
		t.Errorf("scheme-less host-source with zero self")
	}
}

func TestBlockedURIFrameOrigin(t *testing.T) {
	l := list(t, "frame-src 'none'; img-src 'none'")
	for _, c := range []struct{ dir, u, want string }{
		{FrameSrc, "http://b.test:8080/p?q#f", "http://b.test:8080"},
		{FrameSrc, "https://a.test/p?q#f", "https://a.test/p?q"},
		{ImgSrc, "http://b.test/p?q#f", "http://b.test/p?q"},
	} {
		r := l.CheckRequest(Request{Directive: c.dir, URL: mustURL(t, c.u)})
		if len(r.Violations) != 1 || r.Violations[0].BlockedURI != c.want {
			t.Errorf("%s %s: %+v", c.dir, c.u, r.Violations)
		}
	}
}

func TestNonASCIIDirectiveSkipped(t *testing.T) {
	ps := ParseHeader("script-src 'none' pol\u00edtica; script-src 'self'; img-src 'none'", Enforce, selfA)
	if txt, _ := ps[0].Directive(ScriptSrc); len(ps) != 1 || txt != "script-src 'self'" || len(ps[0].Warnings) == 0 {
		t.Fatalf("%+v", ps)
	}
}
