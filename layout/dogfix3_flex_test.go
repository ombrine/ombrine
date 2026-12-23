package layout

import (
	"testing"

	"browser/css"
)

// The content size suggestion of a column flex item is measured with
// percentage heights resolving against an indefinite size (as in Blink):
// nested column containers with height:100% (a government site's result
// card) shrink to fit their footer instead of overflowing it.
func TestFlexColumnNestedPercentShrink(t *testing.T) {
	p := layoutHTML(t, `<!DOCTYPE html><html><head><meta charset="utf-8"><style>body{margin:0;font:14px/20px sans-serif}
.card{display:flex;flex-direction:column;height:204px;width:400px;border:2px solid #333;margin-bottom:10px}
.body{display:flex;flex:1 1 auto;flex-direction:column;height:100%}
.content{display:flex;flex-direction:column;height:100%;padding:32px 0 4px;background:#cde}
.start{height:36px;margin-bottom:4px;background:#9bd}.title{height:28px;background:#7ac}
.end{display:flex;flex-direction:column;height:100%;margin-top:16px;padding-top:8px;background:#adf}
.end p{margin:0;height:20px}
.footer{padding:4px 0 32px;height:16px;background:#fc8}
</style></head>
<body>
<div class="card"><div class="body"><div class="content" id="c1"><div class="start">start</div><div class="title">title</div><div class="end" id="e1"><p>detail</p></div></div><div class="footer" id="f1">footer (button)</div></div></div>
<div class="card"><div class="body"><div class="content" id="c2"><div class="start">start</div><div class="title">title</div><div class="end" id="e2" style="height:auto"><p>detail</p></div></div><div class="footer">footer (button)</div></div></div>
<div class="card"><div class="body"><div class="content" id="c3" style="min-height:0"><div class="start">start</div><div class="title">title</div><div class="end" id="e3"><p>detail</p></div></div><div class="footer">footer (button)</div></div></div>
<div class="card"><div class="body"><div class="content" id="c4"><div class="start" id="st4">start</div><div class="title" id="ti4">title</div><div class="end" id="e4" style="display:block"><p>detail</p></div></div><div class="footer">footer (button)</div></div></div>
<div class="card"><div class="body"><div class="content" id="c7"><div class="start">start</div><div class="title">title</div><div class="end" id="e7" style="height:50%"><p>detail</p></div></div><div class="footer">footer (button)</div></div></div>
<div class="card"><div class="body"><div class="content" id="c8" style="display:block"><div class="start">start</div><div class="title">title</div><div class="end" id="e8"><p>detail</p></div></div><div class="footer">footer (button)</div></div></div>
</body></html>`, 800, 600)
	want := map[string][4]float64{"c1": {2, 2, 400, 152}, "e1": {2, 94, 400, 56}, "f1": {2, 154, 400, 52}, "c2": {2, 220, 400, 152},
		"e3": {2, 530, 400, 56}, "c4": {2, 656, 400, 152}, "st4": {2, 688, 400, 20}, "ti4": {2, 712, 400, 20}, "e4": {2, 748, 400, 56},
		"c7": {2, 874, 400, 152}, "e7": {2, 972, 400, 50}, "c8": {2, 1092, 400, 152}, "e8": {2, 1208, 400, 124}}
	for _, id := range []string{"c1", "e1", "f1", "c2", "e3", "c4", "st4", "ti4", "e4", "c7", "e7", "c8", "e8"} {
		w := want[id]
		p.expect(id, w[0], w[1], w[2], w[3])
	}
}

// Whitespace-only text runs of a flex container are not rendered even
// under white-space:pre (CSS Flexbox §4): a video site's view-count box
// holding only template whitespace indented its sibling and added a band.
func TestFlexPreservedWhitespaceRunDropped(t *testing.T) {
	p := layoutHTML(t, reset+`<style>.row{display:flex;white-space:pre;width:400px} .row span{display:block}
.g{display:grid;white-space:pre-wrap;grid-template-columns:auto auto;width:400px}</style>
<div class="row" id="r1"><div id="vc" style="display:flex">
    <i style="display:none">x</i>
    </div><span id="t">2.5M views</span></div>
<div class="row" id="r2">
    <span id=a>a</span>
    <span>b</span>
</div>
<div class="g" id="g">
  <span id=ga>a</span>
  <span id=gb>b</span>
</div>`, 800, 600)
	p.expect("vc", 0, 0, 0, 20)
	if r := p.box("t"); r.Min.X != 0 {
		t.Errorf("#t x = %v, want 0", r.Min.X)
	}
	if r := p.box("r1"); r.H() != 20 {
		t.Errorf("#r1 h = %v, want 20", r.H())
	}
	if r := p.box("a"); r.Min.X != 0 {
		t.Errorf("#a x = %v, want 0", r.Min.X)
	}
	if r := p.box("r2"); r.H() != 20 {
		t.Errorf("#r2 h = %v, want 20", r.H())
	}
	if a, b := p.box("ga"), p.box("gb"); a.Min.Y != b.Min.Y || a.Min.X != 0 {
		t.Errorf("grid items %v %v, want one row from x=0", a, b)
	}
}

// An appearance:none checkbox/radio is a plain inline-block with
// ::before/::after boxes (a toggle switch's knob), 0x0 when empty, as in
// Blink.
func TestAppearanceNoneCheckboxPseudo(t *testing.T) {
	p := layoutHTML(t, reset+`<style>input{appearance:none;margin:0;font:13px/15px sans-serif}
#c4{position:relative;width:30px;height:10px} #c4::before{content:"";position:absolute;left:2px;top:2px;width:5px;height:5px;background:blue}
#c5::after{content:"";display:block;width:13px;height:15px} #c3{border:2px solid red}</style>
<div>a<input type=checkbox id=c1>b</div>
<div>a<input type=radio id=c3>b</div>
<div>a<input type=checkbox id=c4>b</div>
<div>a<input type=checkbox id=c5>b</div>`, 800, 600)
	if r := p.box("c1"); r.W() != 0 || r.H() != 0 {
		t.Errorf("#c1 %v, want 0x0", r)
	}
	if r := p.box("c3"); r.W() != 4 || r.H() != 4 {
		t.Errorf("#c3 %v, want 4x4", r)
	}
	if r := p.box("c5"); r.W() != 13 || r.H() != 15 {
		t.Errorf("#c5 %v, want 13x15", r)
	}
	b := p.tr.boxOf[p.doc.GetElementByID("c4")]
	if b == nil || b.kind == kindReplaced || len(b.Kids) == 0 {
		t.Fatalf("#c4 box %v: want a non-replaced box with a ::before child", b)
	}
	k := b.Kids[0]
	if k.pseudo != css.PseudoBefore || k.W != 5 {
		t.Errorf("#c4 first child pseudo %v w %v", k.pseudo, k.W)
	}
}

// A submit button's label honours text-indent in its intrinsic width.
func TestSubmitTextIndentWidth(t *testing.T) {
	p := layoutHTML(t, reset+`<input type=submit id=a value=Go style="font:16px sans-serif;padding:0 8px;border:0">
<input type=submit id=b value=Go style="font:16px sans-serif;padding:0 8px;border:0;text-indent:-1000px">`, 800, 600)
	if a, b := p.box("a"), p.box("b"); a.W() <= 16 || b.W() != 16 {
		t.Errorf("widths %v %v, want >16 and 16", a.W(), b.W())
	}
}
