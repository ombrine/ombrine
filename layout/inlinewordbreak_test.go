package layout

import "testing"

// word-break and line-break of an inline element apply to its text; at the
// boundary between elements those of their common ancestor do. The
// min-content width is that of the longest unbreakable piece.
func TestInlineWordBreak(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0}div{width:min-content;font:20px/20px monospace}
.all{word-break:break-all}.normal{word-break:normal}.keep{word-break:keep-all}.any{line-break:anywhere}
#wrapped{width:100px}</style>
<div id=one>a</div>
<div id=span><span class=all>abcdef</span></div>
<div id=nested><b><span class=all><i>abcdef</i></span></b></div>
<div id=off class=all><span class=normal>abcdef</span></div>
<div id=edges>ab<span class=all>cdef</span>gh</div>
<div id=siblings><span class=all>abc</span><span class=all>def</span></div>
<div id=parent><span class=all><b>abc</b><b>def</b></span></div>
<div id=any>ab <span class=any>cdef</span></div>
<div id=cjk>漢字漢字</div>
<div id=keep><span class=keep>漢字漢字</span></div>
<div id=wrapped><span class=all>abcdefghijkl</span></div>`, 800, 600)
	c := p.box("one").W()
	for _, tc := range []struct {
		id string
		n  float64 // characters in the longest piece
	}{{"span", 1}, {"nested", 1}, {"off", 6}, {"edges", 3}, {"siblings", 2}, {"parent", 1}, {"any", 2}} {
		if w := p.box(tc.id).W(); !near(w, tc.n*c) {
			t.Errorf("#%s width %v, want %v", tc.id, w, tc.n*c)
		}
	}
	if cjk, keep := p.box("cjk").W(), p.box("keep").W(); !near(keep, 4*cjk) {
		t.Errorf("keep-all on a span: width %v, unkept %v", keep, cjk)
	}
	if h := p.box("wrapped").H(); h < 40 {
		t.Errorf("break-all span did not wrap: height %v", h)
	}
}
