package layout

import (
	"math"
	"testing"

	"browser/css"
	"browser/gfx/text"
	"browser/resource"
)

// hasEllipsis reports whether any line of b ends in a generated ellipsis.
func hasEllipsis(b *Box) bool {
	for _, ln := range b.lines {
		for _, fr := range ln.frags {
			if fr.gen == "\u2026" {
				return true
			}
		}
	}
	return false
}

// A shrink-to-fit box exactly as wide as its own text must not ellipsize
// it: intrinsic sizing must round each text item like the line builder
// (dogfood: github/gitlab/npm file names, vercel/canva buttons, ddg).
func TestEllipsisShrinkToFitExact(t *testing.T) {
	words := []string{"test", "LICENSE", ".github", "NeedsDecision", "Osm2vectortiles", "About",
		"Deploy <b>now</b> today", "Talk <i>to</i> sales <b>now</b>", "Read the report"}
	styles := []string{"display:inline-block", "float:left", "position:absolute", "display:inline-block;letter-spacing:.37px",
		"display:inline-block;font-size:13.3px", "display:inline-block;word-spacing:1.1px"}
	for _, st := range styles {
		for _, w := range words {
			p := layoutHTML(t, reset+`<div><span id=a style="`+st+`;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">`+w+`</span></div>`, 800, 600)
			b := p.tr.BoxOf(p.doc.GetElementByID("a"))
			if hasEllipsis(b) {
				t.Errorf("%s %q: ellipsized although the box is its max-content width %v", st, w, b.W)
			}
			if f := b.W * 64; math.Abs(f-math.Round(f)) > 1e-6 {
				t.Errorf("%s %q: width %v is not in 1/64 px units", st, w, b.W)
			}
		}
	}
}

// Plain (non-positioned) inline boxes get their outline painted, once,
// culled by the union of their fragments (dogfood: invisible focus rings).
func TestOutlineInlineBox(t *testing.T) {
	p := layoutHTML(t, reset+`<div style="width:120px">text <a id=a style="outline:2px solid blue">a link that wraps onto lines</a> <span id=b>none</span></div>`, 800, 600)
	p.tr.buildDisplayList()
	a := p.tr.BoxOf(p.doc.GetElementByID("a"))
	n := 0
	for _, it := range p.tr.dl.items {
		if it.kind == dOutline {
			if it.box != a {
				t.Errorf("outline item for %v", it.box.Style.Display)
				continue
			}
			n++
			if rs := inlineRects(a); len(rs) < 2 || it.rect.H() < rs[0].H()*2 {
				t.Errorf("outline rect %v does not cover the fragments %v", it.rect, rs)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d outline items, want 1", n)
	}
}

// A line whose first atomic inline does not fit beside floats moves down
// below them (CSS 2.1 §9.5; dogfood: OneTrust consent buttons, npm).
func TestInlineBlockBelowFloat(t *testing.T) {
	p := layoutHTML(t, reset+`<div style="width:300px"><div style="float:left;width:100%;height:60px"></div>`+
		`<div style="float:left;width:50%;height:40px"></div><div style="float:left;width:50%;height:40px"></div>`+
		`<div><span id=a style="display:inline-block;width:100%;height:30px"></span><span id=b style="display:inline-block;width:100%;height:30px"></span></div></div>`+
		`<div style="width:300px;position:relative"><div style="float:left;width:150px;height:50px"></div><div><span id=c style="display:inline-block;width:200px;height:20px"></span> <span id=d>x</span></div></div>`+
		`<div style="width:300px;position:relative"><div style="float:left;width:150px;height:50px"></div><span id=e style="display:inline-block;width:100px;height:20px"></span></div>`, 800, 600)
	r := func(id string) (float64, float64) {
		b, _ := p.tr.BorderBox(p.doc.GetElementByID(id))
		return b.Min.X, b.Min.Y
	}
	if x, y := r("a"); x != 0 || y != 100 {
		t.Errorf("a at %v,%v, want 0,100", x, y)
	}
	if x, y := r("b"); x != 0 || y != 135 {
		t.Errorf("b at %v,%v, want 0,135", x, y)
	}
	if x, y := r("c"); x != 0 || y != 220 {
		t.Errorf("c at %v,%v, want below the float at 0,220", x, y)
	}
	if x, y := r("e"); x != 150 || y != 245 {
		t.Errorf("e at %v,%v, want beside the float at 150,245", x, y)
	}
}

// display:-webkit-box with -webkit-box-orient:vertical and
// -webkit-line-clamp is a block container cut after N lines with an
// ellipsis; without the clamp it is a flex container whose inline-level
// children are wrapped together (dogfood: GitLab commit message, Tailwind).
func TestWebkitBoxLineClamp(t *testing.T) {
	p := layoutHTML(t, reset+`<style>.c{display:-webkit-box;-webkit-box-orient:vertical;-webkit-line-clamp:2;overflow:hidden;width:200px}</style>`+
		`<div id=a class=c>Lorem ipsum <b>dolor sit</b> amet, consectetur adipiscing elit, sed do eiusmod tempor incididunt ut labore</div>`+
		`<div id=n class=c><p id=p1 style="margin:5px 0;padding:3px">Lorem</p><p id=p2 style="margin:5px 0;padding:3px">sit amet consectetur adipiscing elit sed do eiusmod</p><p id=p3 style="margin:0">after</p></div>`+
		`<div id=f class=c>two<br>lines</div>`+
		`<div id=h style="display:-webkit-box;width:300px">aa <b id=hb>bb</b> cc<div id=hd>dd</div></div>`+
		`<div id=v style="display:-webkit-box;-webkit-box-orient:vertical;width:300px"><span id=v1>one</span><span id=v2>two</span><div id=v3>three</div></div>`, 800, 600)
	box := func(id string) *Box { return p.tr.BoxOf(p.doc.GetElementByID(id)) }
	a := box("a")
	if a.H != 40 || len(a.lines) < 3 {
		t.Fatalf("clamped box height %v with %d lines, want 40 (2 of >= 3 lines)", a.H, len(a.lines))
	}
	if !lineHasEllipsis(a.lines[1]) || lineHasEllipsis(a.lines[0]) || lineHasEllipsis(a.lines[2]) {
		t.Error("the ellipsis must end the second line only")
	}
	// nested blocks: p2 holds the clamp line and ends after it
	if p2 := box("p2"); p2.H != 26 {
		t.Errorf("p2 height %v, want 26 (one line + padding)", p2.H)
	}
	if n := box("n"); n.H != 5+26+5+26 {
		t.Errorf("clamp box height %v, want 62", n.H)
	}
	if p3, p2 := box("p3"), box("p2"); p3.Y != p2.Y+p2.H+5 {
		t.Errorf("p3 at %v, want after the cut p2 (%v)", p3.Y, p2.Y+p2.H+5)
	}
	// exactly N lines: no ellipsis
	if f := box("f"); f.H != 40 || lineHasEllipsis(f.lines[1]) {
		t.Errorf("unclamped content: height %v, ellipsis %v", f.H, lineHasEllipsis(f.lines[1]))
	}
	// legacy horizontal box: "aa <b>bb</b> cc" is one anonymous item
	if hb, hd := box("hb"), box("hd"); hb.Parent == box("h") || hd.Parent != box("h") {
		t.Error("inline children of -webkit-box must share an anonymous item")
	}
	if v1, v3 := box("v1"), box("v3"); v1.Parent == box("v") || v3.Y <= v1.Parent.Y {
		t.Error("vertical -webkit-box must stack its items")
	}
}

// FontRatios measures the primary font: ch is the advance of "0" (0.6em
// in the monospace fallbacks), ex and cap the font's heights.
func TestFontRatiosMeasure(t *testing.T) {
	db := resource.Null{}.Fonts()
	fr := FontRatios(func() *text.FontDB { return db })
	cs := css.InitialStyle()
	cs.FontFamily = []string{"monospace"}
	r := fr(cs)
	if math.Abs(r.Ch-0.6) > 0.01 || !(r.Ex > 0.3 && r.Ex < 0.7) || !(r.Cap > r.Ex && r.Cap < 0.9) {
		t.Errorf("monospace ratios %+v", r)
	}
	if r2 := fr(cs); r2 != r {
		t.Errorf("cached ratios differ: %+v", r2)
	}
	if r := FontRatios(nil)(cs); r != (css.FontRatios{}) {
		t.Errorf("no font database: %+v, want zero (fallback ratios)", r)
	}
}

// In an RTL document, overflow past the viewport's right (start) edge is
// not scrollable (dogfood: every RTL Wikipedia page had a horizontal
// scrollbar from its 1px skip link).
func TestRTLRootStartOverflow(t *testing.T) {
	src := `<!doctype html><html dir=rtl><body style="margin:0"><a style="display:block;position:absolute;width:1px;height:1px;margin:-1px;overflow:hidden">x</a>` +
		`<div style="position:absolute;right:-300px;width:200px;height:20px"></div><div style="height:2000px"></div></body></html>`
	p := layoutHTML(t, src, 800, 600)
	if cw, _ := p.tr.clientVP(); p.tr.docW != cw {
		t.Errorf("RTL document width %v, want the viewport's %v", p.tr.docW, cw)
	}
	p = layoutHTML(t, `<!doctype html><body style="margin:0"><div style="margin-left:900px;width:10px;height:10px"></div>`, 800, 600)
	if p.tr.docW != 910 {
		t.Errorf("LTR document width %v, want 910", p.tr.docW)
	}
}

// text-overflow: ellipsis in RTL cuts on the left and draws the ellipsis
// there (it used to be skipped).
func TestEllipsisRTL(t *testing.T) {
	p := layoutHTML(t, reset+`<div id=a dir=rtl style="width:100px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis">שלום עולם ירושלים היא בירת ישראל</div>`, 800, 600)
	b := p.tr.BoxOf(p.doc.GetElementByID("a"))
	ln := b.lines[0]
	if !lineHasEllipsis(ln) {
		t.Fatal("no ellipsis")
	}
	e := ln.frags[len(ln.frags)-1]
	if e.x < -0.01 || e.x > e.w {
		t.Errorf("ellipsis at x=%v, want at the left edge", e.x)
	}
	for _, fr := range ln.frags[:len(ln.frags)-1] {
		if fr.kind == fragText && (fr.x < e.x+e.w-0.01 || fr.x+fr.w > 100.01) {
			t.Errorf("text frag [%v,%v] outside the box right of the ellipsis", fr.x, fr.x+fr.w)
		}
	}
}

// Form control text is shaped as bidi text in its direction and aligned
// relative to it (dogfood: reversed, left-aligned RTL search boxes).
func TestFieldBidiText(t *testing.T) {
	p := layoutHTML(t, reset+`<p>x</p>`, 800, 600)
	l := p.tr.lc
	cs := css.InitialStyle()
	f := l.font(cs)
	if runs, w := l.shapeBidiLine(cs, f, "plain text", false); len(runs) != 1 || w <= 0 {
		t.Errorf("LTR text: %d runs, width %v", len(runs), w)
	}
	runs, w := l.shapeBidiLine(cs, f, "abc שלום 123", true)
	if len(runs) < 2 || w <= 0 {
		t.Fatalf("mixed RTL text: %d runs", len(runs))
	}
	sum := 0.0
	for _, g := range runs {
		sum += g.Width()
	}
	if math.Abs(sum-w) > 1e-9 {
		t.Errorf("run widths %v != total %v", sum, w)
	}
	cs.Direction = css.DirectionRtl
	if v := FieldAlignOffset(cs, 50); v != 50 {
		t.Errorf("rtl start offset %v, want 50", v)
	}
	cs.TextAlign = css.TextAlignLeft
	if v := FieldAlignOffset(cs, 50); v != 0 {
		t.Errorf("rtl left offset %v, want 0", v)
	}
	cs.Direction, cs.TextAlign = css.DirectionLtr, css.TextAlignEnd
	if v := FieldAlignOffset(cs, 50); v != 50 {
		t.Errorf("ltr end offset %v, want 50", v)
	}
}

// The inline-end edges of the last inline box on a line belong to that
// line's max-content width: the end-of-paragraph break must not move them
// to a line of their own (dogfood round 2: github's "go / src /"
// breadcrumb wrapped, every shrink-to-fit box ending in a padded span was
// one padding too narrow).
func TestMaxContentKeepsTrailingInlineEnd(t *testing.T) {
	const pre = reset + `<style>.sep{padding:0 8px}h1{display:inline-block;font-size:16px;margin:0}</style>`
	cases := []string{
		`<div id=a style="position:absolute"><span class=sep>/</span><h1>src</h1><span class=sep>/</span></div>`,
		`<div id=a style="position:absolute"><span class=sep>/</span><span>src</span><span class=sep>/</span></div>`,
		`<div id=a style="position:absolute"><h1>src</h1><span class=sep>/</span></div>`,
		`<div id=a style="position:absolute"><span class=sep><h1>src</h1></span></div>`,
		`<div style="display:flex"><div id=a><span class=sep>/</span><h1>src</h1><span class=sep>/</span></div></div>`,
	}
	for _, h := range cases {
		p := layoutHTML(t, pre+h, 800, 600)
		b := p.tr.BoxOf(p.doc.GetElementByID("a"))
		if len(b.lines) > 1 || b.H > 30 {
			t.Errorf("%s: wrapped (h=%v, %d lines)", h, b.H, len(b.lines))
		}
		// the content must fit: no line wider than the box
		for _, ln := range b.lines {
			if ln.width > b.W+0.01 {
				t.Errorf("%s: line %v wider than box %v", h, ln.width, b.W)
			}
		}
	}
}

// Blink/WebKit break between a hyphen-minus and a digit when the hyphen
// follows a letter or digit ("cherry-pick-3f2a"), not after a hyphen that
// may be a minus sign (dogfood: gitlab commit message clamp).
func TestTailorBreaksHyphenDigit(t *testing.T) {
	cases := []struct {
		s    string
		want []int
	}{
		{"pick-3f2a", []int{5, 9}},
		{"xx -12", []int{3, 6}},
		{"ab--12", []int{6}}, // (Blink also breaks between the hyphens)
		{"a-$12", []int{2, 5}},
		{"1-2/a/b-", []int{2, 8}},
		{"x-1", []int{2, 3}},
	}
	for _, c := range cases {
		br := tailorBreaks(c.s, text.LineBreaks(c.s, text.LineBreakOptions{}))
		var got []int
		for _, b := range br {
			got = append(got, b.Pos)
		}
		if len(got) != len(c.want) {
			t.Errorf("%q: breaks %v, want %v", c.s, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%q: breaks %v, want %v", c.s, got, c.want)
				break
			}
		}
	}
}
