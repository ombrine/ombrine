package layout

import "testing"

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

// white-space: pre keeps trailing spaces in the max-content width (they do
// not hang); pre-wrap ones hang.
func TestPreTrailingSpacesMaxContent(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0}div{width:max-content;font:20px monospace}</style>
<div id=pre style="white-space:pre">ab   </div><div id=bare style="white-space:pre">ab</div><div id=wrap style="white-space:pre-wrap">ab   </div>`, 800, 600)
	pre, bare, wrap := p.box("pre").W(), p.box("bare").W(), p.box("wrap").W()
	if bare <= 0 || pre < bare*2 {
		t.Errorf("pre with trailing spaces %v wide, bare %v: want the spaces counted", pre, bare)
	}
	if !near(wrap, bare) {
		t.Errorf("pre-wrap trailing spaces: %v wide, want %v (hanging)", wrap, bare)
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
