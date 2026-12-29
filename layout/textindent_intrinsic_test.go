package layout

import (
	"fmt"
	"testing"
)

// text-indent and the first formatted line: an anonymous block after a
// block sibling is not indented, and intrinsic widths count the indent on
// the lines it applies to (Chromium).
func TestTextIndentFirstLineAndIntrinsic(t *testing.T) {
	const css = `<!doctype html><style>body{margin:0}div{font-size:0;line-height:0}
span{display:inline-block;width:20px;height:10px}.mn{width:min-content}.mx{width:max-content}</style>`
	p := layoutHTML(t, css+`
<div style="width:300px;text-indent:40px"><span id=first></span><div style="height:10px"></div><span id=second></span></div>
<div class=mn id=a style="text-indent:40px"><span></span> <span></span></div>
<div class=mx id=b style="text-indent:40px"><span></span> <span></span></div>
<div class=mx id=c style="text-indent:-10px"><span></span> <span></span></div>
<div class=mx id=d style="text-indent:40px hanging"><span></span> <span></span></div>
<div class=mn id=e style="text-indent:40px hanging"><span></span> <span></span></div>`, 800, 600)
	if x := p.box("first").Min.X; !near(x, 40) {
		t.Errorf("first line x = %v, want 40", x)
	}
	if x := p.box("second").Min.X; !near(x, 0) {
		t.Errorf("anonymous block after a block: x = %v, want 0 (not indented)", x)
	}
	for _, c := range []struct {
		id string
		w  float64
	}{{"a", 60}, {"b", 80}, {"c", 30}, {"d", 40}, {"e", 20}} {
		if w := p.box(c.id).W(); !near(w, c.w) {
			t.Errorf("#%s width %v, want %v", c.id, w, c.w)
		}
	}
}

// Trailing spaces of pre and pre-wrap count in the max-content width (the
// pre-wrap ones hang only conditionally before the end of the block), but not
// in pre-wrap's min-content width; collapsible ones never count.
func TestPreTrailingSpacesMaxContent(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0}div{width:max-content;font:20px monospace}.mn{width:min-content}</style>
<div id=pre style="white-space:pre">ab   </div><div id=bare style="white-space:pre">ab</div><div id=five style="white-space:pre">abcde</div>
<div id=wrap style="white-space:pre-wrap">ab   </div><div id=min class=mn style="white-space:pre-wrap">ab   </div>
<div id=forced style="white-space:pre-wrap">ab   &#10;c</div><div id=line style="white-space:pre-line">ab   </div>
<div id=coll>ab   </div>`, 800, 600)
	bare, five := p.box("bare").W(), p.box("five").W()
	if bare <= 0 || five <= bare {
		t.Fatalf("widths: bare %v, five %v", bare, five)
	}
	for _, c := range []struct {
		id string
		w  float64
	}{{"pre", five}, {"wrap", five}, {"forced", five}, {"min", bare}, {"line", bare}, {"coll", bare}} {
		if w := p.box(c.id).W(); !near(w, c.w) {
			t.Errorf("#%s width %v, want %v", c.id, w, c.w)
		}
	}
}

// pre-wrap spaces before a forced break or the end of the block stay on the
// line, and take part in alignment, as far as they fit; before a soft wrap
// they all hang (CSS Text 3 §4.1.2).
func TestPreWrapConditionallyHangingSpaces(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0}div{font:20px monospace;white-space:pre-wrap;text-align:right;width:74px}</style>
<div><span id=ch>a</span></div>
<div><span id=end>ab  </span></div>
<div><span id=forced>ab  </span>&#10;x</div>
<div><span id=part>abcd    </span></div>
<div><span id=soft>abcd  </span>efgh</div>
<div style="white-space:pre-line"><span id=line>ab  </span></div>`, 800, 600)
	ch := p.box("ch").W()
	edge := p.box("ch").Max.X
	for _, c := range []struct {
		id string
		n  float64 // characters left in the span, flush right
	}{{"end", 4}, {"forced", 4}, {"part", 6}, {"soft", 4}, {"line", 2}} {
		r := p.box(c.id)
		if !near(r.W(), c.n*ch) || !near(r.Max.X, edge) {
			t.Errorf("#%s spans %v..%v, want %v wide ending at %v", c.id, r.Min.X, r.Max.X, c.n*ch, edge)
		}
	}
}

// The same with the newline in the same text as the spaces: the kept ones
// have their full width, and the glyphs end at the edge.
func TestPreWrapSpacesBeforeNewlineInText(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0}div{font:20px monospace;white-space:pre-wrap;text-align:right;width:200px}</style>
<div id=want>abcd</div><div id=two>ab  &#10;x</div><div id=one>abc &#10;x</div>`, 800, 600)
	want := textFrags(p, "want")[0]
	for _, id := range []string{"two", "one"} {
		got := textFrags(p, id)[0]
		end := got.x
		for _, g := range got.glyphs {
			end += g.Advance
		}
		if !near(got.x, want.x) || !near(got.w, want.w) || !near(end, 200) {
			t.Errorf("#%s: x %v, %v wide, glyphs end at %v; want %v, %v, 200", id, got.x, got.w, end, want.x, want.w)
		}
	}
}

// Overflowing spaces alone never cause an ellipsis, also where the width of
// the kept ones is rounded up past the edge.
func TestPreWrapHangingSpacesNoEllipsis(t *testing.T) {
	for w := 60.0; w < 60.3; w += 0.001 {
		p := layoutHTML(t, fmt.Sprintf(`<!doctype html><style>body{margin:0}div{font:20px monospace;white-space:pre-wrap;overflow:hidden;text-overflow:ellipsis;width:%.3fpx}</style>
<div id=a>ab          </div>`, w), 800, 600)
		if n := p.doc.GetElementByID("a"); p.tr.boxOf[n].lines[0].ellX1 != 0 {
			t.Fatalf("ellipsis at width %.3f", w)
		}
	}
}

// A tab that overflows the end of the block hangs and leaves nothing behind:
// the line is measured again without its tab stop, so the text stays one
// fragment. (Letter-spacing makes the tab stop wider than the line breaker's
// estimate, which is what lets the tab onto the line.)
func TestPreWrapOverflowingTabHangs(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0}div{font:20px monospace;letter-spacing:20px;white-space:pre-wrap;text-align:right;width:230px}</style>
<div id=want>a b</div><div id=tab>a b&#9;</div>`, 800, 600)
	want, got := textFrags(p, "want"), textFrags(p, "tab")
	if len(want) != 1 || len(got) != 1 {
		t.Fatalf("%d fragments with the tab, %d without, want 1 each", len(got), len(want))
	}
	if g, w := got[0], want[0]; !near(g.x, w.x) || !near(g.w, w.w) || len(g.glyphs) != len(w.glyphs) {
		t.Errorf("with the tab: x %v, %v wide, %d glyphs; want %v, %v, %d", g.x, g.w, len(g.glyphs), w.x, w.w, len(w.glyphs))
	}
}

// The last character before a newline in the same text has its full width,
// so the line ends at the edge like one without a newline.
func TestNewlineTakesNoWidth(t *testing.T) {
	for _, ws := range []string{"pre", "pre-wrap", "pre-line"} {
		p := layoutHTML(t, `<!doctype html><style>body{margin:0}div{font:20px monospace;text-align:right;width:200px;white-space:`+ws+`}</style>
<div id=want>ab</div><div id=nl>ab&#10;x</div><div id=nls>ab&#10;&#10;&#10;x</div>`, 800, 600)
		want := textFrags(p, "want")[0]
		for _, id := range []string{"nl", "nls"} {
			if got := textFrags(p, id)[0]; !near(got.x, want.x) || !near(got.w, want.w) {
				t.Errorf("%s #%s: x %v, %v wide; want %v, %v", ws, id, got.x, got.w, want.x, want.w)
			}
		}
	}
}

// The size attribute sets the width of text-like inputs only; size=0 is
// invalid (Chromium: both use the default 20).
func TestInputSizeAttributeTypes(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0}input{font:16px monospace;border:0;padding:0;margin:0;display:block}</style>
<input id=t><input id=t5 size=5><input id=t0 size=0><input id=n type=number><input id=n5 type=number size=5>`, 800, 600)
	def := p.box("t").W()
	if w := p.box("t5").W(); w >= def {
		t.Errorf("text size=5 width %v, want < default %v", w, def)
	}
	for _, id := range []string{"t0", "n", "n5"} {
		if w := p.box(id).W(); !near(w, def) {
			t.Errorf("#%s width %v, want the default %v", id, w, def)
		}
	}
}
