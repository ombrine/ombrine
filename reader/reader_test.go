package reader

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/dom"
	htmlp "browser/html"
)

func parse(t testing.TB, src string) *dom.Document {
	t.Helper()
	return htmlp.ParseString(src, htmlp.ParseOptions{URL: "https://news.example/2026/12/story.html"})
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}

const para = "The committee met on Tuesday to discuss the proposal, which has been debated for months, and members agreed that further study was needed before any vote could be held on the matter. "

func newsPage() string {
	return `<!DOCTYPE html><html lang="en"><head><title>Council approves new park plan | Example News</title>
<meta property="og:site_name" content="Example News">
<meta property="og:image" content="/img/lead.jpg">
<meta name="author" content="Jane Doe">
<meta property="article:published_time" content="2026-12-20T09:30:00Z">
<script>var tracking = 1;</script>
<style>.x{color:red}</style>
</head><body>
<header class="site-header"><nav><a href="/">Home</a> <a href="/world">World</a> <a href="/sport">Sport</a></nav></header>
<div class="ad-banner" id="top-ad">Advertisement</div>
<main><article class="story">
<h1>Council approves new park plan</h1>
<div class="share-bar"><a href="https://twitter.example/share">Share on Twitter</a> <a href="#">Share on Facebook</a></div>
<p>` + para + para + `</p>
<p onclick="steal()">` + para + `<a href="javascript:alert(1)">bad link</a> and <a href="/related/page">a good link</a>.</p>
<figure><img src="/img/park.jpg" alt="The park" onerror="x()"><figcaption>The new park, seen from the north.</figcaption></figure>
<p>` + para + para + `</p>
<pre><code>func main() {
	fmt.Println("hello &lt;world&gt;")
}</code></pre>
<table><thead><tr><th>Item</th><th>Cost</th></tr></thead><tbody><tr><td>Trees</td><td>10</td></tr><tr><td>Benches</td><td>5</td></tr></tbody></table>
<ul><li>First point about the plan that matters.</li><li>Second point about the plan that matters.</li></ul>
<iframe src="https://evil.example/frame"></iframe>
<form action="/subscribe"><input name="email"><button>Subscribe</button></form>
<p>` + para + `<span style="color:red">styled</span></p>
</article></main>
<aside class="sidebar"><h3>Most read</h3><ul><li><a href="/a">Other story one</a></li><li><a href="/b">Other story two</a></li></ul></aside>
<section id="comments" class="comments"><h3>Comments</h3><p>` + para + `</p></section>
<footer class="site-footer"><a href="/about">About us</a> Copyright Example News</footer>
</body></html>`
}

func TestExtractNews(t *testing.T) {
	doc := parse(t, newsPage())
	if !Probe(doc, nil) {
		t.Fatal("Probe: article not detected")
	}
	a, err := Extract(doc, Options{URL: mustURL("https://news.example/2026/12/story.html")})
	if err != nil {
		t.Fatal(err)
	}
	if a.Title != "Council approves new park plan" {
		t.Errorf("title %q", a.Title)
	}
	if a.Byline != "Jane Doe" || a.SiteName != "Example News" || a.DateISO != "2026-12-20" || a.Date != "20 December 2026" {
		t.Errorf("meta: byline %q site %q date %q/%q", a.Byline, a.SiteName, a.Date, a.DateISO)
	}
	if a.Lang != "en" || a.Minutes < 1 || a.Words < 100 {
		t.Errorf("lang %q minutes %d words %d", a.Lang, a.Minutes, a.Words)
	}
	out := htmlp.SerializeChildren(a.Content)
	for _, want := range []string{"committee met", "<figure>", "<figcaption>The new park", `src="https://news.example/img/park.jpg"`,
		"<pre><code>func main()", "hello &lt;world&gt;", "<table>", "<th>Item</th>", "<li>First point", `href="https://news.example/related/page"`, "bad link"} {
		if !strings.Contains(out, want) {
			t.Errorf("content lacks %q", want)
		}
	}
	for _, bad := range []string{"Share on", "Advertisement", "Most read", "Other story", "Comments", "About us", "World", "<script", "onclick",
		"onerror", "javascript:", "<iframe", "<form", "<input", "<button", "style=", "tracking", "Subscribe", "<h1"} {
		if strings.Contains(out, bad) {
			t.Errorf("content keeps %q:\n%s", bad, out)
		}
	}
	// the og:image is not in the content: it becomes the lead image only
	// when the content has no image near its start (it has one here)
	if a.LeadImage != "" {
		t.Errorf("lead image %q with an image in the content", a.LeadImage)
	}
	page := a.Page(DefaultPageOptions())
	for _, want := range []string{`<html class="rd t-auto fs-3 w-2 f-serif" lang="en">`, `data-rdr="larger"`, "Example News", "<time datetime=\"2026-12-20\">", "min read", "@media print", "prefers-color-scheme: dark"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// the page round-trips through the parser without scripts
	pd := htmlp.ParseString(page, htmlp.ParseOptions{})
	pd.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode {
			if n.LocalName == "script" || n.LocalName == "iframe" || n.LocalName == "object" {
				t.Errorf("reader page has <%s>", n.LocalName)
			}
			for _, at := range n.Attrs {
				if strings.HasPrefix(at.Name, "on") {
					t.Errorf("reader page has %s on <%s>", at.Name, n.LocalName)
				}
			}
		}
		return true
	})
	md := a.Markdown(0)
	for _, want := range []string{"# Council approves new park plan", "_Jane Doe · 20 December 2026 · Example News", "```\nfunc main()", "| Item | Cost |", "| --- | --- |", "- First point", "![The park](https://news.example/img/park.jpg)", "[a good link](https://news.example/related/page)"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	txt := a.Text(0)
	if !strings.Contains(txt, "committee met") || strings.Contains(txt, "**") {
		t.Errorf("text:\n%s", txt)
	}
}

func TestLeadImage(t *testing.T) {
	src := `<html><head><title>A long title for the leading image test</title><meta property="og:image" content="https://cdn.example/lead.jpg"></head><body><article>` +
		strings.Repeat("<p>"+para+"</p>", 6) + `</article></body></html>`
	a, err := Extract(parse(t, src), Options{URL: mustURL("https://news.example/x")})
	if err != nil {
		t.Fatal(err)
	}
	if a.LeadImage != "https://cdn.example/lead.jpg" {
		t.Errorf("lead image %q", a.LeadImage)
	}
}

func TestNotArticle(t *testing.T) {
	src := `<html><head><title>Shop</title></head><body><nav><a href="/">Home</a></nav><ul>` +
		strings.Repeat(`<li><a href="/p">Product name</a> 9.99</li>`, 40) + `</ul><form><input name=q></form></body></html>`
	doc := parse(t, src)
	if Probe(doc, nil) {
		t.Error("Probe: a product list detected as an article")
	}
}

// Old table-and-font essays (td > font > br) and noscript content that
// was parsed as markup (scripting off) count for Probe.
func TestProbeLayouts(t *testing.T) {
	font := `<html><body><table><tr><td><font size=2>` + strings.Repeat(para+"<br><br>", 6) + `</font></td></tr></table></body></html>`
	if !Probe(parse(t, font), nil) {
		t.Error("Probe: td > font > br essay not detected")
	}
	nos := `<html><body><noscript><div class="post">` + strings.Repeat("<p>"+para+"</p>", 6) + `</div></noscript></body></html>`
	if !Probe(parse(t, nos), nil) {
		t.Error("Probe: noscript posts (scripting off) not detected")
	}
	if Probe(htmlp.ParseString(nos, htmlp.ParseOptions{ScriptingEnabled: true}), nil) {
		t.Error("Probe: raw-text noscript (scripting on) counted")
	}
}

// Layout tables become blocks, data tables stay, spacer images go.
func TestLayoutTables(t *testing.T) {
	src := `<html><head><title>Layout table article title words</title></head><body><article>` + strings.Repeat("<p>"+para+"</p>", 3) +
		`<table role="presentation"><tr><td><img src="/s.gif" width="40" height="1"></td><td><p>Layout cell. ` + para + `</p></td></tr></table>
<table><thead><tr><th>Name</th><th>Value</th></tr></thead><tr><td>a</td><td>1</td></tr></table></article></body></html>`
	a, err := Extract(parse(t, src), Options{URL: mustURL("https://news.example/p")})
	if err != nil {
		t.Fatal(err)
	}
	out := htmlp.SerializeChildren(a.Content)
	if strings.Count(out, "<table") != 1 || !strings.Contains(out, "<th>Name</th>") {
		t.Errorf("tables: %s", out)
	}
	if strings.Contains(out, "s.gif") || !strings.Contains(out, "Layout cell.") {
		t.Errorf("layout table content: %s", out)
	}
	if md := a.Markdown(0); !strings.Contains(md, "| Name | Value |") || strings.Contains(md, "| Layout cell") {
		t.Errorf("markdown: %s", md)
	}
}

func TestSanitize(t *testing.T) {
	src := `<html><head><title>Sanitizer test article title here</title></head><body><article>` + strings.Repeat("<p>"+para+"</p>", 4) +
		`<p>x <a href="  JaVaScRiPt:alert(1)">j</a> <a href="data:text/html,<script>alert(1)</script>">d</a> <a href="vbscript:x">v</a>
<a href="#fn1" id="ref1">[1]</a> <a href="https://user:pw@news.example/p#frag">creds</a> <a href="mailto:a@b.example">mail</a>` + para + `</p>
<p><img src="data:image/svg+xml,<svg onload=alert(1)>"> <img src="data:image/png;base64,` + strings.Repeat("A", 400) + `" alt="inline">
<img src="javascript:alert(1)"> <img src="/a.jpg" srcset="/a-1x.jpg 1x, javascript:x 2x, /a-2x.jpg 2x" width="99999" height="12"></p>
<svg><script>alert(1)</script><text>svg text</text></svg>
<math><mi>x</mi></math>
<object data="/x.swf"></object><embed src="/y.swf"><video src="/v.mp4"></video>
<p id="fn1" class="footnote" style="position:fixed;top:0">Footnote text that explains things in more detail.` + para + `</p>
<div onmouseover="x()"><template><p>tpl</p></template><noscript><img src="/ns.jpg"></noscript></div>
</article></body></html>`
	a, err := Extract(parse(t, src), Options{URL: mustURL("https://news.example/p")})
	if err != nil {
		t.Fatal(err)
	}
	out := htmlp.SerializeChildren(a.Content)
	for _, bad := range []string{"javascript", "JaVaScRiPt", "data:text", "vbscript", "svg", "onload", "<script", "alert", "user:pw", "<object", "<embed", "<video",
		"style=", "onmouseover", "position:fixed", "99999", "tpl", "class="} {
		if strings.Contains(out, bad) {
			t.Errorf("sanitized content keeps %q:\n%s", bad, out)
		}
	}
	for _, want := range []string{`href="#rd-fn1"`, `id="rd-ref1"`, `id="rd-fn1"`, `href="#rd-frag"`, `href="mailto:a@b.example"`,
		`data:image/png;base64,AAAA`, `src="https://news.example/a.jpg"`, `srcset="https://news.example/a-1x.jpg 1x, https://news.example/a-2x.jpg 2x"`, `height="12"`, "Footnote text"} {
		if !strings.Contains(out, want) {
			t.Errorf("sanitized content lacks %q:\n%s", want, out)
		}
	}
}

func TestLazyImages(t *testing.T) {
	src := `<html><head><title>Lazy images in an article page</title></head><body><article>` + strings.Repeat("<p>"+para+"</p>", 4) +
		`<figure><img src="data:image/gif;base64,R0lGODlhAQABAAAAACw=" data-src="/real.jpg" alt="real"><figcaption>Caption</figcaption></figure>
<figure><picture><source type="image/avif" srcset="/p.avif 1x"><img src="/placeholder.png" data-srcset="/p-800.jpg 800w, /p-1600.jpg 1600w"></picture><figcaption>Pic</figcaption></figure>
</article></body></html>`
	a, err := Extract(parse(t, src), Options{URL: mustURL("https://news.example/")})
	if err != nil {
		t.Fatal(err)
	}
	out := htmlp.SerializeChildren(a.Content)
	for _, want := range []string{`src="https://news.example/real.jpg"`, `srcset="https://news.example/p-800.jpg 800w, https://news.example/p-1600.jpg 1600w"`, "<figcaption>Pic"} {
		if !strings.Contains(out, want) {
			t.Errorf("lazy images: lacks %q:\n%s", want, out)
		}
	}
}

func TestTitleDerivation(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"An interesting story about things | Site Name", "An interesting story about things"},
		{"Site Name - An interesting story about many things", "An interesting story about many things"},
		{"Short | Site", "Short | Site"},
		{"Blog: An interesting story about many things", "An interesting story about many things"},
	} {
		if got := articleTitle(c.in, nil, nil); got != c.want {
			t.Errorf("articleTitle(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestPageOptions(t *testing.T) {
	o := DefaultPageOptions()
	for i := 0; i < 20; i++ {
		o, _ = o.Apply(ActLarger)
	}
	if o.Size != len(FontSizes)-1 {
		t.Errorf("size %d", o.Size)
	}
	o, _ = o.Apply(ActTheme + "sepia")
	o, _ = o.Apply(ActFont)
	if o.RootClass() != "rd t-sepia fs-8 w-2 f-sans" {
		t.Errorf("class %q", o.RootClass())
	}
	if _, ok := o.Apply("bogus"); ok {
		t.Error("unknown action accepted")
	}
	o.Theme = `"><script>`
	if o.Normalize().Theme != ThemeAuto {
		t.Error("bad theme kept")
	}
}

func TestJSONLD(t *testing.T) {
	src := `<html><head><title>x</title><script type="application/ld+json">{"@context":"https://schema.org","@graph":[{"@type":"WebSite","name":"W"},
{"@type":["NewsArticle"],"headline":"Headline from JSON-LD","author":[{"@type":"Person","name":"A. Writer"},{"name":"B. Writer"}],"datePublished":"2025-03-04T10:00:00+01:00","publisher":{"name":"Pub"},"image":{"url":"https://cdn.example/i.jpg"}}]}</script></head><body><article>` +
		strings.Repeat("<p>"+para+"</p>", 4) + `</article></body></html>`
	a, err := Extract(parse(t, src), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if a.Title != "Headline from JSON-LD" || a.Byline != "A. Writer, B. Writer" || a.DateISO != "2025-03-04" || a.SiteName != "Pub" || a.LeadImage != "https://cdn.example/i.jpg" {
		t.Errorf("JSON-LD: %+v", a)
	}
}

// JSON-LD name beats a descriptive headline (Wikipedia), and doubly
// escaped meta content is decoded.
func TestJSONLDNameAndEntities(t *testing.T) {
	body := `<body><article>` + strings.Repeat("<p>"+para+"</p>", 4) + `</article></body></html>`
	src := `<html><head><title>Go (programming language) - Wikipedia</title><script type="application/ld+json">{"@type":"Article","name":"Go (programming language)","headline":"programming language developed by Google"}</script></head>` + body
	a, err := Extract(parse(t, src), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if a.Title != "Go (programming language)" {
		t.Errorf("title %q", a.Title)
	}
	src = `<html><head><title>x</title><meta property="og:title" content="Codice della strada&amp;#44; ecco cosa cambia &amp;#124; Corriere"></head>` + body
	if a, err = Extract(parse(t, src), Options{}); err != nil {
		t.Fatal(err)
	}
	if a.Title != "Codice della strada, ecco cosa cambia | Corriere" {
		t.Errorf("title %q", a.Title)
	}
}

// Pathological DOMs finish quickly and never panic.
func TestPathological(t *testing.T) {
	cases := map[string]string{
		"deep":        strings.Repeat("<div>", 20000) + para + strings.Repeat("</div>", 20000),
		"deep-p":      strings.Repeat("<div><p>"+para+"</p>", 3000),
		"deep-inline": strings.Repeat("<b><i>", 20000) + para,
		"wide":        strings.Repeat("<p>"+para+"</p>", 30000),
		"huge-text":   "<p>" + strings.Repeat("word, ", 2_000_000) + "</p>",
		"brs":         strings.Repeat("text<br><br>", 50000),
		"tables":      strings.Repeat("<table><tr><td>", 3000) + para,
		"lists":       strings.Repeat("<ul><li>", 5000) + para,
		"empty":       "",
	}
	for name, body := range cases {
		doc := parse(t, "<html><head><title>Pathological page title words</title></head><body>"+body+"</body></html>")
		start := time.Now()
		Probe(doc, nil)
		a, err := Extract(doc, Options{URL: mustURL("https://x.example/")})
		if err == nil {
			_ = a.Page(DefaultPageOptions())
			_ = a.Markdown(1 << 20)
			_ = a.Text(1 << 20)
		}
		if d := time.Since(start); d > 20*time.Second {
			t.Errorf("%s: took %v", name, d)
		} else {
			t.Logf("%s: %v (err %v)", name, d, err)
		}
	}
}

// A DOM built by script can nest far deeper than the parser allows.
func TestDeepDOM(t *testing.T) {
	d := dom.NewDocument()
	html := d.CreateElement("html")
	d.AppendChild(html)
	body := d.CreateElement("body")
	html.AppendChild(body)
	cur := body
	for i := 0; i < 100000; i++ {
		c := d.CreateElement("div")
		cur.AppendChild(c)
		if i%50 == 0 {
			p := d.CreateElement("p")
			p.AppendChild(d.CreateTextNode(para))
			c.AppendChild(p)
		}
		cur = c
	}
	start := time.Now()
	if _, err := Extract(d, Options{}); err != nil && err != ErrNoArticle && err != ErrTooComplex {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("deep DOM took %v", d)
	} else {
		t.Logf("deep DOM: %v", d)
	}
}
