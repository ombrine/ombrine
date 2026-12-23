package engine

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/netload"
	"browser/webapi"
)

// scanForTest runs the preload scanner over markup in a document of
// https://a.test/dir/page.html and returns the fetches it would start
// ("dest url [cors=...] [ref=...]").
func scanForTest(t *testing.T, tp *testPage, markup string, pieces int) []string {
	t.Helper()
	var got []string
	tp.do(func(d *Doc) {
		base, _ := url.Parse("https://a.test/dir/page.html")
		sc := &preloadScanner{base: base}
		sc.start = func(u *url.URL, dest netload.Destination, cors webapi.CORSSetting, prio int, ref string) bool {
			s := dest.String() + " " + u.String()
			switch cors {
			case webapi.CORSAnonymous:
				s += " cors=anonymous"
			case webapi.CORSUseCredentials:
				s += " cors=use-credentials"
			}
			if ref != "" {
				s += " ref=" + ref
			}
			got = append(got, s)
			return true
		}
		if pieces <= 1 {
			d.ds.scanPreloads(sc, markup, 0, true)
			return
		}
		// streamed: the text arrives in pieces; each call resumes where
		// the previous one stopped
		pos := 0
		for i := 1; i <= pieces; i++ {
			end := len(markup) * i / pieces
			pos = d.ds.scanPreloads(sc, markup[:end], pos, i == pieces)
		}
	})
	return got
}

// The preload scanner fetches only what the parser would fetch, as its
// consumer would fetch it: URLs come from real attributes only (never
// from attribute values, comments, raw text, foreign content or inert
// template contents that merely contain markup), with the consumer's
// conditions (script type, link rel/disabled, preload type/media,
// loading=lazy, <picture> structure), base URL, CORS mode and referrer
// policy.
func TestPreloadScanMatchesParser(t *testing.T) {
	img := func(p string, extra ...string) string {
		s := "image https://a.test" + p
		for _, e := range extra {
			s += " " + e
		}
		return s
	}
	many := strings.Repeat(" a", 0)
	for i := 0; i < 70; i++ {
		many += " a" + itoa(i)
	}
	cases := []struct {
		name      string
		scripting bool
		markup    string
		want      []string
	}{
		{"src text in another attribute", true, `<img title="x src=/d1.png" src="/r1.png">`, []string{img("/r1.png")}},
		{"tag in a quoted value", true, `<a title="<img src=/d2.png>">x</a><img src=/r2.png>`, []string{img("/r2.png")}},
		{"gt in a quoted value", true, `<p data-x='> <img src="/d3.png">'>y</p>`, nil},
		{"bogus comment", true, `<!x <img src=/d4.png>`, nil},
		{"processing instruction", true, `<?x <img src=/d5.png>`, nil},
		{"end tag attributes", true, `</p <img src=/d6.png>>`, nil},
		{"tag name is not img", true, `<img.x src=/d7.png>`, nil},
		{"numeric reference", true, `<img src="/x&#63;y.png">`, []string{img("/x?y.png")}},
		{"named reference", true, `<img src="/a&amp;b.png">`, []string{img("/a&b.png")}},
		{"legacy reference before alnum", true, `<img src="/a&ampb.png">`, []string{img("/a&ampb.png")}},
		{"unknown reference", true, `<img src="/a&notit;.png">`, []string{img("/a&notit;.png")}},
		{"undecidable reference", true, `<img src="/a&para/b.png">`, nil},
		{"duplicate attribute", true, `<img src=/r36.png src=/d36.png>`, []string{img("/r36.png")}},
		{"upper case", true, `<IMG SRC="/R35.png">`, []string{img("/R35.png")}},
		{"too many attributes", true, `<img` + many + ` src=/d37.png>`, nil},
		{"comment", true, `<!-- <img src=/d34.png> -->`, nil},
		{"abrupt comment", true, `<!--><img src=/r33.png>`, []string{img("/r33.png")}},
		{"bang comment end", true, `<!-- a --!><img src=/r32.png>`, []string{img("/r32.png")}},
		{"double-escaped script", true, `<script><!--<script></script><img src=/d8.png>--></script><img src=/r8.png>`, []string{img("/r8.png")}},
		{"script end tag needs a delimiter", true, `<script></scripty><img src=/d38.png></script>`, nil},
		{"raw text", true, `<iframe><img src=/d19.png></iframe><xmp><img src=/d20.png></xmp><title><img src=/d18.png></title>`, nil},
		{"noscript with scripting", true, `<noscript><img src=/d16.png></noscript>`, nil},
		{"noscript without scripting", false, `<noscript><img src=/r16.png></noscript>`, []string{img("/r16.png")}},
		{"plaintext", true, `<plaintext><img src=/d17.png>`, nil},
		{"svg style is not raw text", true, `<svg><style><!--</style><img src=/d9.png>--></style></svg>`, nil},
		{"svg cdata", true, `<svg><![CDATA[ > <img src=/d10.png> ]]></svg>`, nil},
		{"html integration point", true, `<svg><desc><textarea></svg><img src=/d11.png></textarea></desc></svg>`, nil},
		{"breakout", true, `<svg><img src=/r12.png></svg>`, []string{img("/r12.png")}},
		{"svg script and link", true, `<svg><script src=/d13.js></script><link rel=stylesheet href=/d13.css></svg>`, nil},
		{"template raw text", true, `<template><textarea></template><img src=/d14.png></textarea></template><img src=/r14.png>`, []string{img("/r14.png")}},
		{"nested template", true, `<template><template></template><img src=/d15.png></template><img src=/r15.png>`, []string{img("/r15.png")}},
		{"script types", true, `<script type="text/x-template" src=/d21.js></script><script language=vbscript src=/d22.js></script>` +
			`<script nomodule src=/d23.js></script><script type=importmap src=/d39.js></script>` +
			`<script type=module src=/m.js></script><script src=/c.js crossorigin=use-credentials></script>`,
			[]string{"script https://a.test/m.js cors=anonymous", "script https://a.test/c.js cors=use-credentials"}},
		{"links", true, `<link rel=stylesheet disabled href=/d24.css><link rel="stylesheet alternate" href=/d25.css>` +
			`<link rel="shortcut stylesheet" href=/d40.css><link rel=stylesheet href=" /s.css ">`,
			[]string{"style https://a.test/s.css"}},
		{"link preload", true, `<link rel=preload as=image href=/d26.png media="(max-width: 1px)">` +
			`<link rel=preload as=style type=text/x-foo href=/d27.css>` +
			`<link rel=preload as=image href=/d28.png imagesrcset="/i1.png 1x">` +
			`<link rel=preload as=font href=/f.woff2 type=font/woff2>` +
			`<link rel=preload as=image href=/p.png media="(min-width: 1px)">`,
			[]string{"font https://a.test/f.woff2 cors=anonymous", img("/p.png")}},
		{"lazy", true, `<img src=/lz.png loading=lazy><img src=/lz2.png loading=" LAZY ">`, nil},
		{"lazy without scripting", false, `<img src=/lz.png loading=lazy>`, []string{img("/lz.png")}},
		{"picture with other children", true, `<picture><div><source srcset=/d29.png></div><img src=/d29b.png></picture>`, nil},
		{"picture", true, `<picture><source srcset=/s30.png media="(min-width: 1px)"><img src=/d30.png></picture><img src=/r30.png>`,
			[]string{img("/s30.png"), img("/r30.png")}},
		{"first base with href", true, `<base target=x><base href=""><base href="/sub/"><img src=a.png>`, []string{img("/dir/a.png")}},
		{"base", true, `<img src=a.png><base href="/sub/"><img src=b.png>`, []string{img("/dir/a.png"), img("/sub/b.png")}},
		{"referrer policy", true, `<img src=/rp.png referrerpolicy=no-referrer><meta name=referrer content=never><img src=/rp2.png>` +
			`<meta name=referrer content=origin><img src=/rp3.png referrerpolicy=unsafe-url><img src=/rp4.png referrerpolicy=bogus>`,
			[]string{img("/rp.png", "ref=no-referrer"), img("/rp2.png", "ref=no-referrer"), img("/rp3.png", "ref=unsafe-url"), img("/rp4.png", "ref=origin")}},
		{"meta csp stops the scan", true, `<img src=/r31.png><meta http-equiv="Content-Security-Policy" content="img-src 'none'"><img src=/d31.png>`,
			[]string{img("/r31.png")}},
		{"crossorigin", true, `<img crossorigin=use-credentials src=/c1.png><img crossorigin src=/c2.png>`,
			[]string{img("/c1.png", "cors=use-credentials"), img("/c2.png", "cors=anonymous")}},
		{"image is img", true, `<image src=/r41.png>`, []string{img("/r41.png")}},
	}
	tps := map[bool]*testPage{}
	for _, js := range []bool{true, false} {
		tp := newTestPage(t, js)
		tp.load("about:blank")
		tps[js] = tp
	}
	for _, c := range cases {
		for _, pieces := range []int{1, 7} {
			got := scanForTest(t, tps[c.scripting], c.markup, pieces)
			if !reflect.DeepEqual(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
				t.Errorf("%s (%d pieces):\n%s\ngot  %q\nwant %q", c.name, pieces, c.markup, got, c.want)
			}
		}
	}
}

// Hostile markup cannot make the scanner slow: deeply nested templates,
// long runs of '<', unterminated tags and script escapes are linear.
func TestPreloadScanLinear(t *testing.T) {
	tp := newTestPage(t, true)
	tp.load("about:blank")
	for _, src := range []string{
		strings.Repeat("<template>", 100000) + "</template><img src=/x.png>",
		strings.Repeat("<", 1<<20),
		strings.Repeat("<a b='", 100000),
		"<script>" + strings.Repeat("<!--<script>", 100000),
		strings.Repeat("<svg>", 100000),
		strings.Repeat("<!--", 100000),
	} {
		start := time.Now()
		scanForTest(t, tp, src, 1)
		scanForTest(t, tp, src, 50)
		if d := time.Since(start); d > 2*time.Second*raceSlowdown {
			t.Errorf("scan of %q... took %v", src[:20], d)
		}
	}
}

// End to end: markup that only looks like an element inside attribute
// values or raw text is never requested; the real image is requested
// once (the preload is reused).
func TestPreloadScannerAttributeText(t *testing.T) {
	var mu sync.Mutex
	counts := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		counts[r.URL.RequestURI()]++
		mu.Unlock()
		if r.URL.Path == "/page" {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!DOCTYPE html><html><body>
<a title="<img src=/inert-attr.png>">x</a>
<p data-x='> <img src="/inert-attr2.png">'>y</p>
<a title="<script src=/inert-attr.js></script>">z</a>
<img title="x src=/inert-attr3.png" src="/real.png">
<iframe><img src="/iframe-raw.png"></iframe>
<xmp><img src="/xmp-raw.png"></xmp>
<script><!--<script></script><img src="/script-escaped.png">--></script>
</body></html>`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	tp := newTestPage(t, true)
	tp.load(srv.URL + "/page")
	mu.Lock()
	defer mu.Unlock()
	for _, p := range []string{"/inert-attr.png", "/inert-attr2.png", "/inert-attr.js", "/inert-attr3.png",
		"/iframe-raw.png", "/xmp-raw.png", "/script-escaped.png"} {
		if counts[p] != 0 {
			t.Errorf("%s requested %d times (not an element)", p, counts[p])
		}
	}
	if counts["/real.png"] != 1 {
		t.Errorf("/real.png requested %d times, want 1 (requests %v)", counts["/real.png"], counts)
	}
}

// End to end: a preloaded image honours the element's referrerpolicy.
func TestPreloadScannerReferrerPolicy(t *testing.T) {
	var mu sync.Mutex
	refs := map[string][]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		refs[r.URL.Path] = append(refs[r.URL.Path], r.Header.Get("Referer"))
		mu.Unlock()
		if r.URL.Path == "/page" {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!DOCTYPE html><html><body><img src="/nr.png" referrerpolicy="no-referrer"></body></html>`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	tp := newTestPage(t, true)
	tp.load(srv.URL + "/page")
	mu.Lock()
	defer mu.Unlock()
	got := refs["/nr.png"]
	if len(got) == 0 {
		t.Fatalf("/nr.png not requested")
	}
	if got[0] != "" {
		t.Errorf("first /nr.png request (the preload) sent Referer %q under referrerpolicy=no-referrer", got[0])
	}
}

// Random markup: the scanner never panics, and a document scanned as it
// streams in finds exactly what a scan of the whole text finds.
func TestPreloadScanStreamingConsistent(t *testing.T) {
	frags := []string{"<", ">", "/", "'", `"`, "=", " ", "-", "!", "?", "&", "#", ";", "x", "a", "<img src=/i.png>",
		"<img srcset='/s.png 1x'>", "<script>", "</script>", "<script src=/s.js>", "<!--", "-->", "--!>", "<template>",
		"</template>", "<svg>", "</svg>", "<desc>", "<textarea>", "</textarea>", "<![CDATA[", "]]>", "<style>", "</style>",
		"<picture>", "<source srcset=/p.png>", "</picture>", "<base href=/b/>", "<math>", "<mi>", "<p>", "&amp;", "&#",
		"<link rel=stylesheet href=/c.css>", "<noscript>", "<title>", "</title>", "<IMG SRC=", "\r\n", "\x00"}
	tp := newTestPage(t, true)
	tp.load("about:blank")
	seed := uint32(1)
	rnd := func(n int) int {
		seed = seed*1664525 + 1013904223
		return int(seed>>8) % n
	}
	for iter := 0; iter < 400; iter++ {
		var b strings.Builder
		for i, n := 0, 1+rnd(40); i < n; i++ {
			b.WriteString(frags[rnd(len(frags))])
		}
		src := b.String()
		whole := scanForTest(t, tp, src, 1)
		for _, pieces := range []int{3, 13} {
			if got := scanForTest(t, tp, src, pieces); !reflect.DeepEqual(got, whole) && !(len(got) == 0 && len(whole) == 0) {
				t.Fatalf("%q: streamed in %d pieces %q, whole %q", src, pieces, got, whole)
			}
		}
	}
}
