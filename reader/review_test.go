package reader

import (
	"runtime"
	"strings"
	"testing"

	htmlp "browser/html"
)

// Regression tests for an external review of the reader.

func reviewArticle(inner string) string {
	return "<!doctype html><html><head><title>Review article title words</title></head><body><article><p>" + para + "</p>" +
		inner + "<p>" + para + "</p></article></body></html>"
}

func allocMB(f func()) float64 {
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	f()
	runtime.ReadMemStats(&m1)
	return float64(m1.TotalAlloc-m0.TotalAlloc) / (1 << 20)
}

// Adjacent text pieces (split by comments in the source, or by unwrapped
// elements in the output) are merged in linear time: 25k pieces once
// allocated over 3 GB.
func TestTextMergeLinear(t *testing.T) {
	for name, src := range map[string]string{
		"comments": "<html><body><article><p>" + strings.Repeat("abcdefghij<!---->", 25000) + "</p></article></body></html>",
		"spans":    "<html><body><article><p>" + strings.Repeat("<span>abcdefghij</span>", 20000) + "</p></article></body></html>",
	} {
		doc := parse(t, src)
		var a *Article
		var err error
		mb := allocMB(func() { a, err = Extract(doc, Options{URL: mustURL("https://x.example/")}) })
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if mb > 400 {
			t.Errorf("%s: Extract allocated %.0f MB", name, mb)
		}
		if got := strings.Count(a.Text(0), "abcdefghij"); got < 19000 {
			t.Errorf("%s: %d pieces of text kept", name, got)
		}
		t.Logf("%s: %.0f MB", name, mb)
	}
}

// A <math alttext> is charged to the text budget.
func TestMathAlttextBudget(t *testing.T) {
	big := strings.Repeat("X", 10000)
	src := reviewArticle(strings.Repeat(`<p><math alttext="`+big+`"></math></p>`, 50))
	a, err := Extract(parse(t, src), Options{Limits: Limits{MaxTextBytes: 4096}})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(a.Text(0)); n > 8192 || !a.Truncated {
		t.Errorf("text %d bytes, truncated %v (limit 4096)", n, a.Truncated)
	}
}

// A formula without alttext keeps its text.
func TestMathWithoutAlttext(t *testing.T) {
	src := reviewArticle(`<p>Formula: <math><semantics><mrow><mi>E</mi><mo>=</mo><mi>m</mi><msup><mi>c</mi><mn>2</mn></msup></mrow><annotation encoding="TeX">ANNOT</annotation></semantics></math> end.</p>`)
	a, err := Extract(parse(t, src), Options{})
	if err != nil {
		t.Fatal(err)
	}
	txt := a.Text(0)
	if !strings.Contains(txt, "Formula: E=mc2 end.") || strings.Contains(txt, "ANNOT") {
		t.Errorf("formula text: %q", txt)
	}
}

// data: URLs are recognised whatever the case of the scheme, and only
// raster MIME types (ending at ; or ,) pass.
func TestDataURLCase(t *testing.T) {
	payload := strings.Repeat("A", 300)
	src := `<html><head><title>Lead image test title words</title><meta property="og:image" content="DATA:image/png;base64,` + payload + `"></head><body><article>` +
		strings.Repeat("<p>"+para+"</p>", 3) + `</article></body></html>`
	a, err := Extract(parse(t, src), Options{URL: mustURL("https://x.example/")})
	if err != nil {
		t.Fatal(err)
	}
	if a.LeadImage != "" {
		t.Errorf("LeadImage %.40q", a.LeadImage)
	}
	src = reviewArticle(`<p><img alt="pic" src="DATA:image/png;base64,` + payload + `"></p>` +
		`<p><img alt="spacer" src="DATA:image/gif;base64,R0lGODlhAQABAAAAACw="></p>` +
		`<p><img alt="svgish" src="DATA:image/png+svg+xml,<svg xmlns='http://www.w3.org/2000/svg'></svg>` + payload + `"></p>`)
	if a, err = Extract(parse(t, src), Options{URL: mustURL("https://x.example/")}); err != nil {
		t.Fatal(err)
	}
	md, page := a.Markdown(0), a.Page(DefaultPageOptions())
	if strings.Contains(strings.ToLower(md), "data:") {
		t.Errorf("data: URL in the Markdown: %.200q", md)
	}
	if strings.Contains(page, "R0lGODlhAQABAAAAACw=") || strings.Contains(strings.ToLower(page), "svg+xml") {
		t.Error("spacer or svg data: image kept")
	}
	if !strings.Contains(page, `src="data:image/png;base64,`+payload) {
		t.Error("raster data: image lost")
	}
}

// Video embeds are recognised by host, not by a substring anywhere.
func TestVideoURLAnchored(t *testing.T) {
	for v, want := range map[string]bool{
		"https://www.youtube.com/embed/abc":                 true,
		"//player.vimeo.com/video/1":                        true,
		"https://evil.example/phish?x=//youtube.com":        false,
		"https://youtube.com.evil.example/embed/x":          false,
		"https://peertube.evil.example/watch":               false,
		"https://peertube.example.org/videos/embed/abc-def": true,
		"javascript://youtube.com/%0aalert(1)":              false,
	} {
		if got := isVideoURL(v); got != want {
			t.Errorf("isVideoURL(%q) = %v", v, got)
		}
	}
	src := reviewArticle(`<iframe src="https://evil.example/phish?x=//youtube.com"></iframe><iframe src="https://www.youtube.com/embed/abc"></iframe>`)
	a, err := Extract(parse(t, src), Options{URL: mustURL("https://news.example/")})
	if err != nil {
		t.Fatal(err)
	}
	page := a.Page(DefaultPageOptions())
	if strings.Contains(page, "evil.example") || !strings.Contains(page, "youtube.com/embed/abc") {
		t.Errorf("video links: %s", page)
	}
}

// An Article without content renders without panicking.
func TestNilContent(t *testing.T) {
	a := &Article{Title: "Only a title"}
	if md := a.Markdown(0); !strings.Contains(md, "Only a title") {
		t.Errorf("markdown %q", md)
	}
	if txt := a.Text(0); !strings.Contains(txt, "Only a title") {
		t.Errorf("text %q", txt)
	}
}

// <ol reversed> survives, and code cannot close its Markdown fence.
func TestReversedAndFences(t *testing.T) {
	bt := strings.Repeat("`", 16)
	src := reviewArticle(`<ol reversed><li>First</li><li>Second</li></ol>` +
		"<pre>before\n" + bt + "\n[injected](https://evil.example)\n" + bt + "</pre>" +
		"<p>Inline <code>a" + strings.Repeat("`", 9) + "b</code> code.</p>")
	a, err := Extract(parse(t, src), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if page := a.Page(DefaultPageOptions()); !strings.Contains(page, "<ol reversed") {
		t.Error("<ol reversed> dropped")
	}
	md := a.Markdown(0)
	fence := strings.Repeat("`", 17)
	if !strings.Contains(md, fence+"\nbefore\n") {
		t.Errorf("pre fence not longer than its content: %s", md)
	}
	if !strings.Contains(md, strings.Repeat("`", 10)+"a") {
		t.Errorf("inline code fence: %s", md)
	}
}

// Huge class and id strings are cut before the scoring regexps see them.
func TestLongClassCut(t *testing.T) {
	cls := strings.Repeat("x", 1<<20)
	src := reviewArticle(strings.Repeat(`<div class="`+cls+`" id="`+cls+`"><p>`+para+`</p></div>`, 20))
	doc := htmlp.ParseString(src, htmlp.ParseOptions{})
	c := &copier{lim: Limits{}.withDefaults()}
	tree := c.copyTree(doc.Body())
	for n := tree.first; n != nil; n = n.following(tree, false) {
		if len(n.class) > maxAttrName || len(n.id) > maxAttrName {
			t.Fatalf("class %d bytes, id %d bytes", len(n.class), len(n.id))
		}
	}
	if _, err := Extract(doc, Options{}); err != nil {
		t.Fatal(err)
	}
}
