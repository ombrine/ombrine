package layout

import "testing"

// TextClientRects clips line fragments to the selected offsets
// (Range.getBoundingClientRect of "doi:" in "aaaa bbbb doi:" wrapped
// before "doi:" covered the whole text node).
func TestTextClientRectsPartial(t *testing.T) {
	p := layoutHTML(t, `<!DOCTYPE html><style>body{margin:0;font:16px/20px DejaVu Sans} #w{width:200px}</style>
<div id="w">aaaa bbbb doi:<span id="s">10.1016/0315</span></div>`, 800, 600)
	txt := p.doc.GetElementByID("w").FirstChild
	all := p.tr.TextClientRects(txt, 0, 1<<30)
	if len(all) != 2 {
		t.Fatalf("whole node: %d rects %v, want 2 (one per line)", len(all), all)
	}
	rs := p.tr.TextClientRects(txt, 10, 14)
	s := p.box("s")
	if len(rs) != 1 || rs[0].Min.Y != s.Min.Y || rs[0].Min.X != 0 || !near(rs[0].Max.X, s.Min.X) {
		t.Errorf("doi: rects %v, want one rect on the line of %v ending at its left", rs, s)
	}
	rs = p.tr.TextClientRects(txt, 1, 2)
	if len(rs) != 1 || rs[0].Min.X <= 0 || rs[0].W() <= 0 || rs[0].W() >= all[0].W()/4 || rs[0].Min.Y != 0 {
		t.Errorf("second char: %v (first frag %v)", rs, all[0])
	}
	rs = p.tr.TextClientRects(txt, 12, 12)
	if len(rs) != 1 || rs[0].W() != 0 || rs[0].Min.Y != s.Min.Y {
		t.Errorf("collapsed: %v", rs)
	}
}
