package layout

import "testing"

// A -webkit-line-clamp / text-overflow box sized to its max-content width
// must not ellipsize its exactly fitting line: line widths snap each text
// item's run (not each word) up to 1/64 px, as intrinsic sizes do
// (youtube result titles were all cut with "…").
func TestLineClampExactFitNoEllipsis(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>
body{margin:0;font:18px/26px "DejaVu Sans"}
.row{display:flex;width:700px}
.meta{flex:1 1 0;min-width:0}
h3{margin:0;display:inline-block;max-width:100%;font-weight:normal}
.t{display:-webkit-box;-webkit-box-orient:vertical;-webkit-line-clamp:2;overflow:hidden;text-overflow:ellipsis;max-height:52px}
.box{display:inline-block}
.p{display:inline-block;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
</style><div class="row"><div class="meta"><h3><a class="t" id="t1" href="#x">Tutorial for Beginners | Full Course <span>END</span></a></h3></div><div style="width:40px;flex:none">:</div></div>
<div class="box"><a class="t" id="t2" href="#y">Shrink to fit clamp</a></div>
<div><span class="p" id="t3">Shrink to fit plain text overflow with many words in it</span></div>`, 800, 600)
	for _, id := range []string{"t1", "t2", "t3"} {
		b := p.tr.BoxOf(p.doc.GetElementByID(id))
		if b == nil || len(b.lines) != 1 {
			t.Fatalf("#%s: want one line", id)
		}
		if lineHasEllipsis(b.lines[0]) {
			t.Errorf("#%s: exactly fitting line got an ellipsis", id)
		}
	}
}
