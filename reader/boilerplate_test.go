package reader

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	htmlp "browser/html"
)

// The fixtures in testdata/boilerplate are real pages saved after their
// scripts ran (a media item with a fundraising banner, annotated lyrics
// with a Q&A section, an album page with a recommendation rail, two
// landing pages with a marquee and a consent dialog), anonymized: every
// word is a pseudo-word, except marker words placed in the parts that
// matter (DESCMARK in the content, DONATEMARK in the banner...).
func TestBoilerplateFixtures(t *testing.T) {
	tests := []struct {
		file, url string
		want      []string       // in the article text
		not       []string       // never in it
		count     map[string]int // exact number of occurrences
	}{
		{file: "media-item.html", url: "https://media-archive.example/details/item",
			want: []string{"DESCMARK the description of the item"}, not: []string{"DONATEMARK"}},
		{file: "lyrics.html", url: "https://lyrics.example/song-lyrics",
			want: []string{"VERSEMARK the opening line", "ENDVERSEMARK the closing line"}, not: []string{"QAMARK"}},
		{file: "album.html", url: "https://music.example/album/alpha",
			want: []string{"BUYMARK"}, not: []string{"RECSMARK"}},
		{file: "landing-marquee.html", url: "https://sandbox.example/",
			want:  []string{"FEATUREMARK", "Alex Example Research Analyst, Engine Team"},
			not:   []string{"[logo]", "Alex ExampleResearch"},
			count: map[string]int{"QUOTEMARK": 1}},
		{file: "landing-consent.html", url: "https://ide.example/",
			want: []string{"LANDMARK"}, not: []string{"COOKIEMARK"}},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			src, err := os.ReadFile(filepath.Join("testdata", "boilerplate", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			doc := htmlp.ParseString(string(src), htmlp.ParseOptions{URL: tc.url})
			a, err := Extract(doc, Options{URL: mustURL(tc.url)})
			if err != nil {
				t.Fatal(err)
			}
			text := a.Text(0)
			for _, w := range tc.want {
				if !strings.Contains(text, w) {
					t.Errorf("article lacks %q:\n%s", w, clip(text, 2000))
				}
			}
			for _, w := range tc.not {
				if strings.Contains(text, w) {
					t.Errorf("article has %q:\n%s", w, clip(text, 2000))
				}
			}
			for w, n := range tc.count {
				if k := strings.Count(text, w); k != n {
					t.Errorf("%q %d times, want %d", w, k, n)
				}
			}
		})
	}
}

// A page whose only prose is a consent dialog or a fundraising banner
// has no article: the banner is never served as one.
func TestBannerIsNoArticle(t *testing.T) {
	cookie := strings.Repeat("We use cookies and similar technologies to run the site, measure its use and show you relevant content. ", 3)
	pages := map[string]string{
		"dialog": `<body><header><a href="/">Home</a> <a href="/pricing">Pricing</a></header>
<main><h1>Build software faster</h1><p>Start for free.</p><div>Templates</div><div>Teams</div></main>
<div class="flex fixed bottom-4"><div role="dialog" aria-label="Cookie preferences"><span>` + cookie + `</span>
<span>You can accept or reject the non-necessary cookies below. See our <a href="/privacy">Privacy Policy</a>.</span></div></div></body>`,
		"aria-modal": `<body><nav><a href="/">Home</a></nav><p>Welcome.</p><div aria-modal="true"><p>` + cookie + `</p></div></body>`,
		"donation": `<body><div class="row js-donate-banner"><div class="appeal-text"><b>Can you chip in?</b> ` +
			strings.Repeat("As an independent nonprofit we rely on donations from readers like you to keep the library open for everyone. ", 4) +
			`</div></div><main><h1>Item title</h1><dl><dt>Size</dt><dd>421 MB</dd></dl></main></body>`,
		"fixed": `<body><main><h1>Dashboard</h1><p>Sign in.</p></main><div style="position: fixed; bottom: 0"><p>` + cookie + `</p></div></body>`,
	}
	for name, src := range pages {
		doc := parse(t, src)
		if Probe(doc, nil) {
			t.Errorf("%s: Probe true", name)
		}
		a, err := Extract(doc, Options{})
		if !errors.Is(err, ErrNoArticle) {
			t.Errorf("%s: err %v, want ErrNoArticle (text %q)", name, err, func() string {
				if a == nil {
					return ""
				}
				return a.Text(500)
			}())
		}
	}
}

// Boilerplate inside or next to a real article goes; the article stays,
// also when a wrapper around it is named after a cookie state.
func TestBoilerplateAroundArticle(t *testing.T) {
	body := `<p>` + para + para + `</p><p>` + para + `</p><p>` + para + para + `</p>`
	src := `<body><div class="page cookie-consent-shown"><main><article><h1>Council approves new park plan</h1>` + body + `
<div class="newsletter-signup"><p>Get the morning briefing in your inbox every day, with the stories that matter most to you.</p></div>
</article></main>
<div class="recommendations-container"><h2>You may also like</h2><ul><li><p>Another story that the editors picked for you, with a summary that goes on.</p></li><li><p>Yet another story that the editors picked for you, with a summary.</p></li></ul></div>
<div role="alertdialog"><p>Your session is about to expire, please choose whether to stay signed in to the site.</p></div>
</div></body>`
	doc := parse(t, src)
	if !Probe(doc, nil) {
		t.Error("Probe false for an article in a wrapper named after a cookie state")
	}
	a, err := Extract(doc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	text := a.Text(0)
	if !strings.Contains(text, "committee met") {
		t.Errorf("article lost:\n%s", text)
	}
	for _, w := range []string{"morning briefing", "editors picked", "session is about to expire"} {
		if strings.Contains(text, w) {
			t.Errorf("boilerplate %q kept:\n%s", w, text)
		}
	}
}

// MediaWiki wraps section headings in div.mw-heading next to an edit
// link: the headings stay. Interlinear annotation characters become
// ruby (base text in the text output, never the raw characters).
func TestWikiHeadingsAndAnnotations(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("testdata", "boilerplate", "wiki-headings.html"))
	if err != nil {
		t.Fatal(err)
	}
	doc := htmlp.ParseString(string(src), htmlp.ParseOptions{URL: "https://wiki.example/wiki/x"})
	a, err := Extract(doc, Options{URL: mustURL("https://wiki.example/wiki/x")})
	if err != nil {
		t.Fatal(err)
	}
	text := a.Text(0)
	for _, h := range []string{"配置の考え方", "すべてに振る", "一部に振る", "画面での表示"} {
		if !strings.Contains(text, h+"\n") {
			t.Errorf("heading %q lost:\n%s", h, text)
		}
	}
	md := a.Markdown(0)
	if !strings.Contains(md, "## 配置の考え方") || !strings.Contains(md, "### すべてに振る") {
		t.Errorf("markdown headings:\n%s", md)
	}
	if strings.Contains(text, "編集") {
		t.Errorf("edit links kept:\n%s", text)
	}
	if strings.ContainsAny(text+md, "\uFFF9\uFFFA\uFFFB") {
		t.Errorf("annotation characters leak:\n%s", text)
	}
	if !strings.Contains(text, "たとえば漢字のように") || !strings.Contains(text, "マークアップでは文字のように") {
		t.Errorf("ruby base text:\n%s", text)
	}
	out := htmlp.SerializeChildren(a.Content)
	if !strings.Contains(out, "<ruby>漢字<rt>かんじ</rt></ruby>") {
		t.Errorf("annotation not turned into ruby:\n%s", out)
	}
}

func TestSplitInterlinear(t *testing.T) {
	render := func(s string) string {
		var b strings.Builder
		for _, n := range splitInterlinear(s) {
			if n.isText() {
				b.WriteString(n.text)
				continue
			}
			b.WriteString("[" + n.first.text)
			if rt := n.first.next; rt != nil {
				b.WriteString("|" + rt.first.text)
			}
			b.WriteString("]")
		}
		return b.String()
	}
	for in, want := range map[string]string{
		"a\uFFF9漢字\uFFFAかんじ\uFFFBb":         "a[漢字|かんじ]b",
		"\uFFF9x\uFFFAy\uFFFB\uFFF9z\uFFFA": "[x|y]z",
		"stray \uFFFB and \uFFFA":           "stray  and ",
		"\uFFF9\uFFFAonly\uFFFB tail":       " tail",
		"no annotation":                     "no annotation",
	} {
		if got := render(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	// many annotations: bounded, the rest keeps its text
	s := strings.Repeat("\uFFF9a\uFFFAb\uFFFB", 3000)
	if n := len(splitInterlinear(s)); n > 1100 {
		t.Errorf("%d nodes", n)
	}
}

// Marquee and carousel clones are dropped; repeated text that belongs to
// the content (a chorus sung twice, the same note in two sections, two
// identical code samples, references) stays.
func TestDedupe(t *testing.T) {
	card := func(q, who string) string {
		return `<div class="card"><p>` + q + `</p><div><img src="/` + who + `.jpg" alt="` + who + `"><span>` + who + `</span></div></div>`
	}
	track := card("It dramatically improved the way our whole team shares ideas.", "Ann") + card("It feels much more like working in a local environment.", "Bob")
	chorus := `<p>Sing it loud, sing it all the night<br>Sing it loud until the morning light<br>Every voice is joining in the song<br>Sing it loud and carry it along</p>`
	note := `<p>Note: this function is deprecated and will be removed in a later release.</p>`
	code := `<pre><code>for i := range n {
	fmt.Println(i)
}</code></pre>`
	src := `<body><article><h1>Title</h1><p>` + para + para + `</p>
<div class="marquee"><div class="track">` + track + `</div><div class="track">` + track + `</div></div>
<div class="logos"><div><img src="/a.png" alt="logo"></div><div><img src="/b.png" alt="logo"></div><div><img src="/c.png" alt="logo"></div><div><img src="/a.png" alt="logo"></div><div><img src="/b.png" alt="logo"></div><div><img src="/c.png" alt="logo"></div></div>
<p>` + para + `</p>` + chorus + chorus + `<h2>Section one</h2>` + note + `<p>` + para + `</p>` + code + `<h2>Section two</h2>` + note + `<p>` + para + `</p>` + code + `
<ol><li>"Release History". The Go Programming Language.</li><li>"Go FAQ". Retrieved March 9, 2013.</li><li>"Release History". The Go Programming Language.</li></ol>
<p>` + para + para + `</p></article></body>`
	a, err := Extract(parse(t, src), Options{})
	if err != nil {
		t.Fatal(err)
	}
	text := a.Text(0)
	for w, n := range map[string]int{
		"dramatically improved":           1,
		"local environment":               1,
		"Sing it loud until the morning":  2,
		"function is deprecated":          2,
		"fmt.Println(i)":                  2,
		"\"Release History\"":             2,
		"[logo]":                          0,
		"Section two":                     1,
		"Ann Ann":                         0,
		"The committee met on Tuesday to": 7,
	} {
		if k := strings.Count(text, w); k != n {
			t.Errorf("%q %d times, want %d:\n%s", w, k, n, text)
		}
	}
}

// Adjacent inline elements that the page stacks with CSS get a space
// when their texts would run together across a case change; letters
// split for animation and CJK text do not.
func TestSpaceInlines(t *testing.T) {
	src := `<body><article><p>` + para + para + `</p>
<div class="who"><span>Jane Doe</span><span>Staff Engineer, Platform Team</span></div>
<div class="price"><span>Total:</span><span>12 USD</span></div>
<h2><span>S</span><span>a</span><span>n</span><span>d</span><span>b</span><span>o</span><span>x</span><span>es</span></h2>
<p><b>Mo</b><b>dern</b> tooling and <span>東京</span><span>大阪</span> offices.</p>
<p>` + para + para + `</p></article></body>`
	a, err := Extract(parse(t, src), Options{})
	if err != nil {
		t.Fatal(err)
	}
	text := a.Text(0)
	for _, w := range []string{"Jane Doe Staff Engineer", "Total: 12 USD", "Sandboxes", "Modern tooling", "東京大阪"} {
		if !strings.Contains(text, w) {
			t.Errorf("want %q:\n%s", w, text)
		}
	}
}

// Links that make up whole lines of line-broken text (annotated lyrics)
// count as text; a list of headline links stays a list of links.
func TestLineLinks(t *testing.T) {
	var lyr strings.Builder
	lyr.WriteString(`<div class="verses"><p>`)
	for i := 0; i < 12; i++ {
		lyr.WriteString(`<a href="/annotation/` + string(rune('a'+i)) + `"><span>Walking down the river where the willows grow</span></a><br>`)
	}
	lyr.WriteString(`</p></div>`)
	e := &ex{maxSteps: 1 << 30, flags: flagWeightClasses}
	c := &copier{lim: Limits{}.withDefaults()}
	tree := c.copyTree(parse(t, `<body>`+lyr.String()+`</body>`).Body())
	if ld := e.linkDensity(tree.first); ld > 0.1 {
		t.Errorf("lyrics link density %.2f", ld)
	}
	if vs := e.verseScore(tree.first.first); vs < 12 {
		t.Errorf("verse score %.1f", vs)
	}
	tree = c.copyTree(parse(t, `<body><ul><li><a href="/a">Council approves the new park plan after months</a></li><li><a href="/b">Storm closes the coastal road for the whole weekend</a></li></ul><p>Short text<br><a href="/c">Home</a><br><a href="/d">About</a></p></body>`).Body())
	if ld := e.linkDensity(tree.first); ld < 0.9 {
		t.Errorf("headline list link density %.2f", ld)
	}
	if ld := e.linkDensity(tree.last); ld < 0.4 {
		t.Errorf("menu link density %.2f", ld)
	}
}
