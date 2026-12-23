package layout

import (
	"fmt"
	"image"
	"strings"
	"testing"
	"time"

	"browser/dom"
)

// findTexts returns, per match, the matched text (DOM text between the
// boundaries, joined across text nodes).
func findTexts(t *testing.T, p *page, q string, cs bool) []string {
	t.Helper()
	ms, _ := p.tr.FindText(q, FindTextOptions{CaseSensitive: cs})
	var out []string
	for _, m := range ms {
		out = append(out, matchText(m))
	}
	return out
}

func matchText(m TextMatch) string {
	u16 := func(s string, a, b int) string {
		rs := []rune(s)
		var sb strings.Builder
		k := 0
		for _, r := range rs {
			n := 1
			if r >= 0x10000 {
				n = 2
			}
			if k >= a && k < b {
				sb.WriteRune(r)
			}
			k += n
		}
		return sb.String()
	}
	if m.StartNode == m.EndNode {
		return u16(m.StartNode.Data, m.StartOffset, m.EndOffset)
	}
	var sb strings.Builder
	sb.WriteString(u16(m.StartNode.Data, m.StartOffset, 1<<30))
	root := m.StartNode.Root()
	for n := nextInTree(m.StartNode, root); n != nil && n != m.EndNode; n = nextInTree(n, root) {
		if n.Type == dom.TextNode {
			sb.WriteString(n.Data)
		}
	}
	sb.WriteString(u16(m.EndNode.Data, 0, m.EndOffset))
	return sb.String()
}

func TestFindTextBasics(t *testing.T) {
	cases := []struct {
		src, q string
		cs     bool
		want   []string
	}{
		// across inline element boundaries
		{`<p>foo<b>bar</b> baz</p>`, "foobar", false, []string{"foobar"}},
		{`<p>x<i>fo</i><b>o</b><span>bar</span>y</p>`, "foobar", false, []string{"foobar"}},
		// never across block boundaries, nor inline-blocks
		{`<div>foo</div><div>bar</div>`, "foobar", false, nil},
		{`<div>foo<div>bar</div></div>`, "foobar", false, nil},
		{`<p>foo<span style="display:inline-block">bar</span></p>`, "foobar", false, nil},
		{`<p>foo<span style="display:inline-block">bar</span></p>`, "bar", false, []string{"bar"}},
		// display:none content is not rendered: the text around it joins
		{`<p>foo<span style="display:none">XYZ</span>bar</p>`, "XYZ", false, nil},
		// (the DOM range spans the hidden element)
		{`<p>foo<span style="display:none">XYZ</span>bar</p>`, "foobar", false, []string{"fooXYZbar"}},
		// visibility:hidden text is skipped
		{`<p>foo<span style="visibility:hidden">XYZ</span>bar</p>`, "XYZ", false, nil},
		{`<p style="visibility:hidden">secret <span style="visibility:visible">shown</span></p>`, "secret", false, nil},
		{`<p style="visibility:hidden">secret <span style="visibility:visible">shown</span></p>`, "shown", false, []string{"shown"}},
		// script, style, title are not rendered
		{`<title>needle</title><style>needle{}</style><script>needle</script><p>hay</p>`, "needle", false, nil},
		// generated content is not searchable
		{`<style>p::before{content:"needle"}</style><p>hay</p>`, "needle", false, nil},
		// case and accents
		{`<p>Foo FOO foo</p>`, "foo", false, []string{"Foo", "FOO", "foo"}},
		{`<p>Foo FOO foo</p>`, "foo", true, []string{"foo"}},
		{`<p>Café CAFÉ cafe cafe&#x301;</p>`, "cafe", false, []string{"Café", "CAFÉ", "cafe", "cafe\u0301"}},
		{`<p>Café cafe</p>`, "café", true, nil}, // the query is NFD too: matches "Café" only below
		{`<p>Straße STRASSE</p>`, "straße", false, []string{"Straße"}},
		{`<p>ΣΊΣΥΦΟΣ σίσυφος</p>`, "σισυφος", false, []string{"ΣΊΣΥΦΟΣ", "σίσυφος"}},
		// white space: collapsed, nbsp and <br> are spaces
		{"<p>foo\n   bar foo&nbsp;bar foo<br>bar</p>", "foo bar", false, []string{"foo\n   bar", "foo\u00a0bar", "foobar"}},
		{`<pre>foo    bar</pre>`, "foo bar", false, []string{"foo    bar"}},
		// non-overlapping
		{`<p>aaaa</p>`, "aa", false, []string{"aa", "aa"}},
		// soft hyphens are ignored
		{`<p>hyphen&shy;ation</p>`, "hyphenation", false, []string{"hyphen\u00adation"}},
	}
	for _, c := range cases {
		p := layoutHTML(t, `<!doctype html><body>`+c.src, 800, 600)
		got := findTexts(t, p, c.q, c.cs)
		if fmt.Sprintf("%q", got) != fmt.Sprintf("%q", c.want) {
			t.Errorf("%s: find %q (cs=%v) = %q, want %q", c.src, c.q, c.cs, got, c.want)
		}
	}
	// case-sensitive "café" (precomposed in source and query)
	p := layoutHTML(t, `<!doctype html><p>Café café</p>`, 800, 600)
	if got := findTexts(t, p, "café", true); len(got) != 1 || got[0] != "café" {
		t.Errorf("case-sensitive café: %q", got)
	}
}

// Matches come in document order, inline-block content where it occurs.
func TestFindTextOrder(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><p>x1 <span style="display:inline-block">x2</span> x3</p>
<div style="float:right">x4</div><p>x5 <span style="position:absolute">x6</span> x7</p>`, 800, 600)
	ms, _ := p.tr.FindText("x", FindTextOptions{})
	var got []string
	for _, m := range ms {
		got = append(got, strings.TrimSpace(m.StartNode.Data))
	}
	want := []string{"x1", "x2", "x3", "x4", "x5", "x6", "x7"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("match order %v, want %v", got, want)
	}
}

// The match cap stops the search; Step honours its deadline on a large
// document and reports intermediate results.
func TestFindTextCapAndIncremental(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><body>`)
	for i := 0; i < 4000; i++ {
		fmt.Fprintf(&sb, "<p>paragraph %d with a needle and <b>more</b> text</p>", i)
	}
	p := layoutHTML(t, sb.String(), 800, 600)
	ms, capped := p.tr.FindText("needle", FindTextOptions{MaxMatches: 100})
	if len(ms) != 100 || !capped {
		t.Errorf("cap 100: %d matches, capped %v", len(ms), capped)
	}
	ms, capped = p.tr.FindText("needle", FindTextOptions{MaxMatches: 10000})
	if len(ms) != 4000 || capped {
		t.Errorf("no cap: %d matches, capped %v", len(ms), capped)
	}
	f := p.tr.NewTextFinder("NEEDLE", FindTextOptions{MaxMatches: 10000})
	steps, worst := 0, time.Duration(0)
	start := time.Now()
	for {
		t0 := time.Now()
		done := f.Step(t0.Add(200 * time.Microsecond))
		if d := time.Since(t0); d > worst {
			worst = d
		}
		steps++
		if done {
			break
		}
		if steps > 1e6 || time.Since(start) > 20*time.Second {
			t.Fatal("incremental search does not finish")
		}
	}
	if steps < 2 {
		t.Errorf("incremental search finished in %d step", steps)
	}
	if len(f.Matches()) != 4000 {
		t.Errorf("incremental: %d matches", len(f.Matches()))
	}
	if worst > 100*time.Millisecond {
		t.Errorf("a step with a 0.2ms budget took %v", worst)
	}
}

func TestFindTextHostile(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><p>a&#x301;&#x301;&#x301; b &#x1F468;&#x200D;&#x1F469; שלום abc <span dir=rtl>مرحبا</span> `+
		strings.Repeat("a", 5000)+`</p><p>`+strings.Repeat("ab", 3000)+`</p>`, 800, 600)
	queries := []string{
		"", " ", "\u0301", "\u0301\u0301", "\xff\xfe", "\U0001F468\u200D", "\U0001F469", "שלום", "مر", "\u200b",
		strings.Repeat("a", 100000) + "b", strings.Repeat("ab", 50000), strings.Repeat("\u0301", 5000), "\x00",
		strings.Repeat("ǅ", 3000),
	}
	for _, q := range queries {
		for _, cs := range []bool{false, true} {
			f := p.tr.NewTextFinder(q, FindTextOptions{CaseSensitive: cs})
			for i := 0; !f.Step(time.Now().Add(time.Millisecond)); i++ {
				if i > 100000 {
					t.Fatalf("query %q does not finish", q[:min(len(q), 20)])
				}
			}
			if len(f.q) > 4*MaxFindQuery {
				t.Errorf("folded query of %d runes", len(f.q))
			}
		}
	}
	if got := findTexts(t, p, "שלום", false); len(got) != 1 {
		t.Errorf("hebrew: %q", got)
	}
	if got := findTexts(t, p, strings.Repeat("a", 1000), false); len(got) != 5 {
		t.Errorf("a*1000 in a*5000: %d matches, want 5", len(got))
	}
}

// Highlights paint below the text: yellow, the active one orange; the
// rectangles cover each part of a match.
func TestHighlightPaint(t *testing.T) {
	src := `<!doctype html><style>html,body{margin:0;background:#fff}p{margin:0;font:20px/30px sans-serif;color:#000}</style>
<p>one needle two <b>nee</b>dle three</p><p>four needle</p>`
	p := layoutHTML(t, src, 600, 200)
	ms, _ := p.tr.FindText("needle", FindTextOptions{})
	if len(ms) != 3 {
		t.Fatalf("%d matches", len(ms))
	}
	for i, m := range ms {
		p.tr.Highlights = append(p.tr.Highlights, Highlight{StartNode: m.StartNode, StartOffset: m.StartOffset,
			EndNode: m.EndNode, EndOffset: m.EndOffset, Active: i == 1})
	}
	p.tr.HighlightGen = 1
	rs := p.tr.HighlightRects()
	per := map[int][]image.Rectangle{}
	for _, r := range rs {
		per[r.Index] = append(per[r.Index], image.Rect(int(r.Rect.Min.X), int(r.Rect.Min.Y), int(r.Rect.Max.X+0.999), int(r.Rect.Max.Y+0.999)))
	}
	if len(per[0]) != 1 || len(per[1]) != 2 || len(per[2]) != 1 {
		t.Fatalf("highlight rects %v", per)
	}
	img := boxPaintPage(p, 600, 200)
	yellow, orange := [3]uint8{255, 255, 0}, [3]uint8{255, 150, 50}
	for i, want := range [][3]uint8{yellow, orange, yellow} {
		for _, r := range per[i] {
			if n := countColor(img, r, want); n < r.Dx()*r.Dy()/4 {
				t.Errorf("match %d rect %v: %d pixels of %v", i, r, n, want)
			}
		}
	}
	if n := countColor(img, img.Rect, orange); n == 0 || countColor(img, per[0][0], orange) > 0 {
		t.Errorf("active color misplaced (%d orange pixels)", n)
	}
	// the text is painted over the highlight
	if n := countColor(img, per[0][0], [3]uint8{0, 0, 0}); n == 0 {
		t.Errorf("no text pixels over the highlight")
	}
	// no highlights: nothing yellow
	p.tr.Highlights, p.tr.HighlightGen = nil, 2
	img = boxPaintPage(p, 600, 200)
	if n := countColor(img, img.Rect, yellow); n != 0 {
		t.Errorf("%d yellow pixels without highlights", n)
	}
	// stale ranges (removed nodes, offsets past the end) never panic
	p.tr.Highlights = []Highlight{{StartNode: ms[0].StartNode, StartOffset: 1 << 40, EndNode: ms[2].EndNode, EndOffset: -5},
		{StartNode: p.doc.Body(), EndNode: p.doc.Body(), EndOffset: 3}, {}}
	p.tr.HighlightGen = 3
	_ = boxPaintPage(p, 600, 200)
	_ = p.tr.HighlightRects()
}

// Highlight rectangles follow element scrolling.
func TestHighlightRectsScroll(t *testing.T) {
	src := `<!doctype html><style>body{margin:0}#s{overflow:auto;height:100px;font:20px/20px sans-serif}</style>
<div id=s>` + strings.Repeat("line<br>", 30) + `needle</div>`
	p := layoutHTML(t, src, 600, 400)
	ms, _ := p.tr.FindText("needle", FindTextOptions{})
	if len(ms) != 1 {
		t.Fatalf("%d matches", len(ms))
	}
	m := ms[0]
	p.tr.Highlights = []Highlight{{StartNode: m.StartNode, StartOffset: m.StartOffset, EndNode: m.EndNode, EndOffset: m.EndOffset}}
	p.tr.HighlightGen = 7
	r0 := p.tr.HighlightRects()
	if len(r0) != 1 || r0[0].Rect.Min.Y < 590 {
		t.Fatalf("rects %v", r0)
	}
	y0 := r0[0].Rect.Min.Y
	p.tr.SetScroll(p.doc.GetElementByID("s"), 0, 100)
	r1 := p.tr.HighlightRects()
	if len(r1) != 1 || r1[0].Rect.Min.Y != y0-100 {
		t.Errorf("after scrolling by 100: %v (was %v)", r1, y0)
	}
}

// Revealable hidden content is searchable as in Chromium: the subtree of
// a hidden=until-found element (content-visibility: hidden, no boxes)
// and the closed part of a <details>; display:none and plain
// content-visibility: hidden content is not.
func TestFindTextRevealable(t *testing.T) {
	cases := []struct {
		src    string
		want   []string
		hidden []bool
	}{
		{`<p>needle</p><div hidden=until-found>a needle<b>s</b> <span style="display:none">needle</span></div>`,
			[]string{"needle", "needle"}, []bool{false, true}},
		// across inline elements, never across blocks
		{`<div hidden=until-found>nee<i>dle</i><p>nee</p>dle</div>`, []string{"needle"}, []bool{true}},
		// MediaWiki's collapsed navbox rows: display:block rows in a table
		{`<table><tr><th>needle</th></tr><tr hidden=until-found style="display:block"><td>a needle</td></tr></table>`,
			[]string{"needle", "needle"}, []bool{false, true}},
		// closed details: the summary is rendered, the rest revealable
		{`<details><summary>needle</summary><p>more needle</p>needle</details>`,
			[]string{"needle", "needle", "needle"}, []bool{false, true, true}},
		{`<details open><summary>x</summary>needle</details>`, []string{"needle"}, []bool{false}},
		// not revealable
		{`<div hidden>needle</div><div style="content-visibility:hidden">needle</div>`, nil, nil},
		{`<table><tr hidden><td>needle</td></tr><tbody hidden><tr><td>needle</td></tr></tbody></table>`, nil, nil},
		{`<div hidden=until-found><p style="visibility:hidden">needle</p><script>needle</script></div>`, nil, nil},
	}
	for _, c := range cases {
		p := layoutHTML(t, `<!doctype html><body>`+c.src, 800, 600)
		ms, _ := p.tr.FindText("needle", FindTextOptions{})
		var got []string
		var hid []bool
		for _, m := range ms {
			got = append(got, matchText(m))
			hid = append(hid, m.Hidden)
		}
		if fmt.Sprintf("%q %v", got, hid) != fmt.Sprintf("%q %v", c.want, c.hidden) {
			t.Errorf("%s: %q %v, want %q %v", c.src, got, hid, c.want, c.hidden)
		}
	}
}
