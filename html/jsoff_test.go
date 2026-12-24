package html

import (
	"strings"
	"testing"

	"browser/dom"
)

func jsoffDoc(t testing.TB, src string) *dom.Document {
	t.Helper()
	return ParseString(src, ParseOptions{URL: "https://example.com/dir/page.html", ScriptingEnabled: false})
}

// firstTag returns the first HTML element named tag (inside in, if not
// nil).
func firstTag(doc *dom.Document, tag string, in *dom.Node) *dom.Node {
	if in == nil {
		in = &doc.Node
	}
	var found *dom.Node
	in.Descendants(func(n *dom.Node) bool {
		if found == nil && n.IsHTMLElement(tag) {
			found = n
		}
		return found == nil
	})
	return found
}

func editsOf(n *dom.Node) map[string]string {
	m := map[string]string{}
	for _, e := range LazyEdits(n) {
		if e.Remove {
			m[e.Name] = "<removed>"
		} else {
			m[e.Name] = e.Value
		}
	}
	return m
}

func TestLazyEditsImg(t *testing.T) {
	cases := []struct {
		name, html string
		want       map[string]string
	}{
		{"data-src", `<img data-src="/a.jpg" src="data:image/gif;base64,R0lGOD">`, map[string]string{"src": "/a.jpg"}},
		{"data-lazy-src", `<img data-lazy-src="b.jpg">`, map[string]string{"src": "b.jpg"}},
		{"data-original", `<img data-original=" https://cdn.example/c.jpg ">`, map[string]string{"src": "https://cdn.example/c.jpg"}},
		{"srcset", `<img data-srcset="a.jpg 1x, b.jpg 2x" srcset="data:image/gif;base64,R0">`, map[string]string{"srcset": "a.jpg 1x, b.jpg 2x"}},
		{"placeholder srcset dropped", `<img data-src="a.jpg" srcset="data:image/gif;base64,R0 1x">`, map[string]string{"src": "a.jpg", "srcset": "<removed>"}},
		{"real srcset kept", `<img data-src="a.jpg" srcset="b.jpg 2x">`, map[string]string{"src": "a.jpg"}},
		{"sizes", `<img data-srcset="a.jpg 100w" data-sizes="50vw">`, map[string]string{"srcset": "a.jpg 100w", "sizes": "50vw"}},
		{"sizes auto", `<img data-srcset="a.jpg 100w" data-sizes="auto">`, map[string]string{"srcset": "a.jpg 100w"}},
		{"already set", `<img data-src="a.jpg" src="a.jpg">`, map[string]string{}},
		{"javascript url", `<img data-src="javascript:alert(1)">`, map[string]string{}},
		{"data url", `<img data-src="data:image/png;base64,AAAA">`, map[string]string{}},
		{"file url", `<img data-src="file:///etc/passwd">`, map[string]string{}},
		{"template", `<img data-src="{{image}}">`, map[string]string{}},
		{"empty", `<img data-src="  ">`, map[string]string{}},
		{"second attr", `<img data-src="" data-lazy-src="x.png">`, map[string]string{"src": "x.png"}},
		{"bad srcset candidate", `<img data-srcset="a.jpg 1x, javascript:x 2x">`, map[string]string{}},
	}
	for _, c := range cases {
		doc := jsoffDoc(t, c.html)
		img := firstTag(doc, "img", nil)
		got := editsOf(img)
		if len(got) != len(c.want) {
			t.Errorf("%s: edits %v, want %v", c.name, got, c.want)
			continue
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%s: %s=%q, want %q", c.name, k, got[k], v)
			}
		}
	}
}

func TestLazyEditsPictureAndBg(t *testing.T) {
	doc := jsoffDoc(t, `<picture><source data-srcset="a.webp 1x" type="image/webp"><img data-src="a.jpg"></picture>
<div id=bg data-bg="/hero.jpg" style="color:red;"></div><div id=bg2 data-background-image='url("x\".jpg")'></div>
<div id=bad data-bg="javascript:1"></div><video><source data-srcset="v.mp4"></video>`)
	src := firstTag(doc, "source", nil)
	if got := editsOf(src); got["srcset"] != "a.webp 1x" {
		t.Errorf("source: %v", got)
	}
	if got := editsOf(doc.GetElementByID("bg")); got["style"] != `color:red; background-image: url("/hero.jpg")` {
		t.Errorf("bg: %v", got)
	}
	if got := editsOf(doc.GetElementByID("bg2")); got["style"] != `background-image: url("x\\\".jpg")` {
		t.Errorf("bg2: %q", got["style"])
	}
	if got := editsOf(doc.GetElementByID("bad")); len(got) != 0 {
		t.Errorf("bad: %v", got)
	}
	if v := firstTag(doc, "source", firstTag(doc, "video", nil)); LazyCandidate(v) {
		t.Errorf("a video source is not a lazy image")
	}
}

func TestHasNoscriptFallback(t *testing.T) {
	cases := []struct {
		html string
		want bool
	}{
		{`<p><img id=t data-src=a.jpg><noscript><img src=a.jpg></noscript></p>`, true},
		{`<p><noscript><img src=a.jpg></noscript> <img id=t data-src=a.jpg></p>`, true},
		{`<div><span><img id=t data-src=a.jpg></span><noscript><img src=a.jpg></noscript></div>`, true},
		{`<picture><source data-srcset=a.webp><img id=t data-src=a.jpg></picture><noscript><img src=a.jpg></noscript>`, true},
		{`<p><img id=t data-src=a.jpg><noscript>Enable JavaScript</noscript></p>`, false},
		{`<p><img id=t data-src=a.jpg> text <b>x</b></p><noscript><img src=pixel.gif></noscript>`, false},
		{`<p><img id=t data-src=a.jpg></p>`, false},
	}
	for _, c := range cases {
		doc := jsoffDoc(t, c.html)
		if got := HasNoscriptFallback(doc.GetElementByID("t")); got != c.want {
			t.Errorf("%s: %v, want %v", c.html, got, c.want)
		}
	}
}

func TestLazySettled(t *testing.T) {
	p := NewParser(ParseOptions{URL: "https://example.com/", Document: dom.NewDocument()})
	p.Write(`<div><a><img id=t data-src=a.jpg>`)
	doc := p.doc
	img := doc.GetElementByID("t")
	if LazySettled(img) {
		t.Fatal("settled at the insertion point")
	}
	p.Write(`<noscript>`)
	if LazySettled(img) {
		t.Fatal("settled while the noscript after it is open")
	}
	p.Write(`<img src=a.jpg></noscript>x`)
	if !LazySettled(img) {
		t.Fatal("not settled after the noscript closed")
	}
	p.Close()
}

func TestDetectShell(t *testing.T) {
	long := strings.Repeat("Lorem ipsum dolor sit amet, consectetur adipiscing elit. ", 40)
	cases := []struct {
		name, html string
		empty      bool
	}{
		{"cra", `<html><head><script src=/static/js/main.js></script></head><body><noscript>You need to enable JavaScript to run this app.</noscript><div id="root"></div></body></html>`, true},
		{"next ssr", `<body><div id="__next"><h1>News</h1><p>` + long + `</p></div><script src=/_next/main.js></script></body>`, false},
		{"bare", `<body><script>var x=1</script><div class=loading>Loading…</div></body>`, true},
		{"static", `<body><h1>Title</h1><p>` + long + `</p></body>`, false},
		{"no scripts", `<body></body>`, false},
		{"json only", `<body><script type="application/json">{}</script></body>`, false},
		{"angular", `<body><header>Shop Menu Account Cart Help</header><app-root></app-root><script src=main.js type=module></script></body>`, true},
		{"image gallery", `<body><script src=a.js></script><img src=1.jpg><img src=2.jpg><img src=3.jpg><img src=4.jpg></body>`, false},
		{"noscript nag on article", `<body><noscript>Please enable JavaScript for the best experience</noscript><article>` + long + `</article><script src=a.js></script></body>`, false},
		{"google enablejs", `<body><style>x{}</style><div>Activez JavaScript pour continuer à rechercher sur Google. ` + strings.Repeat("Liens utiles. ", 40) + `</div><script nonce=x>var a</script></body>`, true},
		{"bot wall", `<body><h1>JavaScript is disabled</h1><p>In order to continue, we need to verify that you’re not a robot. ` + strings.Repeat("This requires JavaScript. ", 20) + `</p><img src=logo.png><script src=c.js></script></body>`, true},
		{"x noscript", `<body><noscript><div>JavaScript is not available. We’ve detected that JavaScript is disabled in this browser.</div></noscript><div id=react-root></div><script src=a.js></script></body>`, true},
		{"skeleton with search box", `<body><header><input placeholder=Search><button>Go</button><svg><path d="M0"/></svg><svg></svg><svg></svg></header><div class=skeleton></div><script src=a.js></script></body>`, true},
		{"article mentions javascript", `<body><article><h1>Why I turned off JavaScript</h1><p>Here is how to enable JavaScript again. ` + long + long + `</p></article><script src=a.js></script></body>`, false},
		{"hidden text", `<body><div hidden>` + long + `</div><script src=a.js></script></body>`, true},
	}
	for _, c := range cases {
		s := DetectShell(jsoffDoc(t, c.html))
		if s.Empty() != c.empty {
			t.Errorf("%s: Empty()=%v, want %v (%+v)", c.name, s.Empty(), c.empty, s)
		}
	}
}

func TestDetectShellBounded(t *testing.T) {
	src := "<body><script src=a.js></script>" + strings.Repeat("<div>", 600) + "x" + strings.Repeat("<i>y</i>", 50000)
	s := DetectShell(jsoffDoc(t, src))
	if s.Text > shellTextCap {
		t.Fatalf("text %d over the cap", s.Text)
	}
}

func TestWallPhrase(t *testing.T) {
	for in, want := range map[string]string{
		"please   enable\njavascript":            "enable javascript",
		"verify you\u2019re not a robot":         "verify you're not a robot",
		"javascript aktivieren, um fortzufahren": "javascript aktivieren",
		"a perfectly normal page":                "",
	} {
		if got := wallPhrase(in); got != want {
			t.Errorf("wallPhrase(%q) = %q, want %q", in, got, want)
		}
	}
}

func FuzzLazyEdits(f *testing.F) {
	f.Add(`<img data-src="/a.jpg" data-srcset="a.jpg 1x,b.jpg 2x" srcset="data:x" data-sizes="50vw">`)
	f.Add(`<div data-bg='url("a\".jpg")' style="a:b"></div><picture><source data-lazy-srcset="x 1x"><img data-original=y></picture><noscript><img src=y></noscript>`)
	f.Add(`<body><noscript>enable javascript</noscript><div id=app></div><script></script>`)
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 1<<16 {
			return
		}
		doc := jsoffDoc(t, src)
		doc.Descendants(func(n *dom.Node) bool {
			if n.Type == dom.ElementNode && LazyCandidate(n) {
				LazySettled(n)
				HasNoscriptFallback(n)
				for _, e := range LazyEdits(n) {
					if e.Remove {
						n.RemoveAttribute(e.Name)
					} else {
						n.SetAttribute(e.Name, e.Value)
					}
				}
			}
			return true
		})
		DetectShell(doc).Empty()
	})
}

// TestLazySrcsetEveryCandidate: a lazy srcset is checked to its end, not
// its first 64 candidates (the engine skips candidates with bad
// descriptors, so a later one may be used).
func TestLazySrcsetEveryCandidate(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 70; i++ {
		sb.WriteString("/p.png bad, ")
	}
	bad := sb.String() + "data:image/png;base64,AAAA 1x"
	good := sb.String() + "/last.png 1x"
	doc := jsoffDoc(t, `<img id=bad data-srcset="`+bad+`"><img id=good data-srcset="`+good+`">`)
	if got := editsOf(doc.GetElementByID("bad")); got["srcset"] != "" {
		t.Errorf("promoted a srcset with a data: candidate past the 64th")
	}
	if got := editsOf(doc.GetElementByID("good")); got["srcset"] != good {
		t.Errorf("good srcset not promoted: %v", got)
	}
}

// TestLazyBgUnbalancedStyle: data-bg is not appended to a style that ends
// inside a string, comment or block (the URL would be read as CSS).
func TestLazyBgUnbalancedStyle(t *testing.T) {
	for _, st := range []string{`--x: "`, `--x: 'a`, `--x: /* a`, `--x: (a`, `--x: [`, `--x: {`, `--x: a\`, "--x: \"a\nb\"", `--x: (]`, `--x: )`} {
		if cssBalanced(st) {
			t.Errorf("cssBalanced(%q) = true", st)
		}
	}
	for _, st := range []string{``, `color: red;`, `--x: "a;b(" ; font: 'x\'y'`, `--x: /* " */ 1`, `--x: f(a [b] {c})`, `--x: a\\`, `content: "\""`} {
		if !cssBalanced(st) {
			t.Errorf("cssBalanced(%q) = false", st)
		}
	}
	doc := jsoffDoc(t, `<div id=d style='--x: "' data-bg='/x);color:red;--y:('></div>`)
	if got := editsOf(doc.GetElementByID("d")); len(got) != 0 {
		t.Errorf("edited an unbalanced style: %v", got)
	}
}
