package layout

import (
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/resource"
	"browser/style"
)

func TestAnchorRepro(t *testing.T) {
	src := `<!doctype html><style>html,body{margin:0}body{font:16px/20px sans-serif}
#b{anchor-name:--btn;margin:200px 0 0 300px;width:120px;height:32px;display:block}
#o{position:fixed;position-anchor:--btn;top:anchor(bottom);left:anchor(left);width:100px;height:50px}
#p{position:absolute;position-anchor:--btn;position-area:bottom span-right;width:100px;height:40px}
#q{position:fixed;position-anchor:--btn;top:calc(anchor(bottom) + 4px);left:anchor(right);position-try-fallbacks:flip-block;width:60px;height:30px}
</style><body><button id=b>master</button><div id=o></div><div id=p></div><div id=q></div>`
	p := layoutHTML(t, src, 800, 600)
	p.expect("o", 300, 232, 100, 50)
	p.expect("p", 300, 232, 100, 40)
	p.expect("q", 420, 236, 60, 30)
	// not enough room below: flip-block puts #q above the button
	p = layoutHTML(t, src, 800, 250)
	p.expect("q", 420, 200-4-30, 60, 30)
}

func TestAnchorPositionArea(t *testing.T) {
	src := `<!doctype html><style>body{margin:0}
#cb{position:relative;width:400px;height:300px}
#a{anchor-name:--a;position:absolute;left:100px;top:100px;width:100px;height:50px}
.t{position:absolute;position-anchor:--a;width:20px;height:10px}
#tl{position-area:top left}
#c{position-area:center}
#br{position-area:bottom right}
#sa{position-area:top span-all}
#st{position-area:bottom center;justify-self:stretch;width:auto}
#ac{position-anchor:--a;justify-self:anchor-center;top:0}
#sz{width:anchor-size(width);height:anchor-size(--a height)}
</style><div id=cb><div id=a></div><div id=tl class=t></div><div id=c class=t></div><div id=br class=t></div>
<div id=sa class=t></div><div id=st class=t></div><div id=ac class=t></div><div id=sz class=t></div></div>`
	p := layoutHTML(t, src, 800, 600)
	p.expect("tl", 80, 90, 20, 10)
	p.expect("c", 140, 120, 20, 10)
	p.expect("br", 200, 150, 20, 10)
	p.expect("sa", 140, 90, 20, 10)
	p.expect("st", 100, 150, 100, 10)
	p.expect("ac", 140, 0, 20, 10)
	p.expect("sz", 0, 0, 100, 50)
}

func TestAnchorFallbacks(t *testing.T) {
	src := `<!doctype html><style>body{margin:0}
#cb{position:relative;width:300px;height:300px}
#a{anchor-name:--a;position:absolute;left:250px;top:10px;width:40px;height:20px}
.t{position:absolute;position-anchor:--a;width:60px;height:20px}
#f1{left:anchor(right);top:anchor(top);position-try-fallbacks:flip-inline}
#f2{position-area:right;position-try-fallbacks:--l}
@position-try --l { position-area: left; width: 30px }
#f3{top:anchor(top);left:anchor(right);position-try-fallbacks:flip-x, flip-y}
#hid{left:anchor(--missing right, 0px);position-visibility:anchors-valid;top:anchor(--missing top)}
</style><div id=cb><div id=a></div><div id=f1 class=t></div><div id=f2 class=t></div><div id=f3 class=t></div><div id=hid class=t></div></div>`
	p := layoutHTML(t, src, 800, 600)
	p.expect("f1", 190, 10, 60, 20)
	p.expect("f2", 220, 10, 30, 20)
	p.expect("f3", 190, 10, 60, 20)
}

func TestAnchorVisibilityAndScroll(t *testing.T) {
	src := `<!doctype html><style>body{margin:0}
#cb{position:relative;width:300px;height:300px}
#sc{overflow:hidden;width:100px;height:100px}
#a{anchor-name:--a;margin-top:200px;width:40px;height:20px}
#b{anchor-name:--b;width:40px;height:20px}
.t{position:absolute;width:10px;height:10px;top:anchor(bottom);left:anchor(left)}
#t1{position-anchor:--a}
#t2{position-anchor:--a;position-visibility:always}
#t3{position-anchor:--b}
#t4{position-anchor:--missing;position-visibility:anchors-valid}
</style><div id=cb><div id=sc><div id=b></div><div id=a></div></div><div id=t1 class=t></div><div id=t2 class=t></div><div id=t3 class=t></div><div id=t4 class=t></div></div>`
	p := layoutHTML(t, src, 800, 600)
	box := func(id string) *Box { return p.tr.boxOf[p.doc.GetElementByID(id)] }
	if !box("t1").anc().hidden {
		t.Errorf("#t1: anchor clipped by #sc, want hidden")
	}
	if box("t2").anc().hidden || box("t3").anc().hidden {
		t.Errorf("#t2/#t3 hidden")
	}
	if !box("t4").anc().hidden {
		t.Errorf("#t4: no anchor, want hidden")
	}
	if box("t3").anc().scroll != box("sc") {
		t.Errorf("#t3 should follow #sc's scrolling")
	}
	p.expect("t3", 0, 20, 10, 10)
}

func TestAnchorAcceptability(t *testing.T) {
	// a later abspos sibling is not acceptable; the last acceptable box
	// in tree order wins; an anchor inside the positioned box is not
	// acceptable.
	src := `<!doctype html><style>body{margin:0}
#cb{position:relative;width:300px;height:300px}
.a{anchor-name:--a;width:10px;height:10px}
.t{position:absolute;position-anchor:--a;left:anchor(left, 99px);top:anchor(top, 99px);width:5px;height:5px}
</style><div id=cb><div class=a style="margin-left:10px"></div><div class=a style="margin-left:20px"></div>
<div id=t class=t><div class=a style="margin-left:50px"></div></div>
<div class=a style="position:absolute;left:200px;top:0"></div></div>`
	p := layoutHTML(t, src, 800, 600)
	p.expect("t", 20, 10, 5, 5)
}

// The last successful position option is remembered at rendering updates
// (display list builds), not at layouts forced in between.
func TestAnchorLastSuccessful(t *testing.T) {
	src := `<!doctype html><style>body{margin:0}
#anchor{anchor-name:--anchor;width:100px;height:300px}
#anchored{top:anchor(--anchor bottom);width:100px;height:50px;position:absolute;position-try:--bottom}
@position-try --bottom { top: auto; bottom: 0px }
</style><div id=anchor></div><div id=anchored></div>`
	vp := Viewport{W: 400, H: 300, DPR: 1}
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	r.SetMedia(css.MediaEnv{Width: vp.W, Height: vp.H, DPR: 1})
	doc.AddObserver(r.NoteMutation)
	res := resource.Null{}
	tr := Layout(doc, r, res, vp)
	cur := tr
	doc.AddObserver(func(rec dom.MutationRecord) { cur.NoteMutation(rec) })
	a := doc.GetElementByID("anchored")
	if bb, _ := tr.BorderBox(a); bb.Min.Y != 250 {
		t.Fatalf("fallback: y = %v, want 250", bb.Min.Y)
	}
	doc.GetElementByID("anchor").SetAttribute("style", "height:50px")
	tr = Relayout(tr, doc, r, res, vp)
	cur = tr
	if bb, _ := tr.BorderBox(a); bb.Min.Y != 50 {
		t.Errorf("not painted in between: y = %v, want 50 (base style)", bb.Min.Y)
	}
	// painted with the fallback: it stays while it fits
	doc.GetElementByID("anchor").SetAttribute("style", "height:300px")
	tr = Relayout(tr, doc, r, res, vp)
	cur = tr
	tr.RememberPositionOptions()
	doc.GetElementByID("anchor").SetAttribute("style", "height:50px")
	tr = Relayout(tr, doc, r, res, vp)
	cur = tr
	if bb, _ := tr.BorderBox(a); bb.Min.Y != 250 {
		t.Errorf("last successful: y = %v, want 250", bb.Min.Y)
	}
}

// Anchors in the logical space of a vertical writing-mode containing
// block (wpt anchor-position-writing-modes-001).
func TestAnchorVerticalContainer(t *testing.T) {
	for _, c := range []struct{ cont, a1, a2 string }{
		{"writing-mode:vertical-rl", "margin-right:400px", "margin-right:-600px;margin-top:300px"},
		{"writing-mode:vertical-lr", "", "margin-left:300px;margin-top:300px"},
		{"writing-mode:vertical-rl;direction:rtl", "margin-right:400px;margin-bottom:200px", "margin-right:-600px;margin-top:300px"},
	} {
		for _, tgt := range []string{"", "writing-mode:horizontal-tb", "writing-mode:vertical-lr"} {
			src := `<!doctype html><style>body{margin:0}
#container{position:relative;width:600px;height:400px;` + c.cont + `}
#a1{anchor-name:--a1;margin-left:100px;margin-top:100px;width:100px;height:100px;` + c.a1 + `}
#a2{anchor-name:--a2;margin-left:500px;margin-top:100px;width:100px;height:100px;` + c.a2 + `}
#target{position:absolute;left:anchor(--a1 right);top:anchor(--a1 bottom);right:anchor(--a2 left);bottom:anchor(--a2 top);` + tgt + `}
</style><div id=container><div id=a1></div><div id=a2></div><div id=target></div></div>`
			p := layoutHTML(t, src, 800, 600)
			r := p.box("target")
			if !near(r.Min.X, 200) || !near(r.Min.Y, 200) || !near(r.Max.X, 500) || !near(r.Max.Y, 300) {
				t.Errorf("%s / target %q: %v, want (200,200)-(500,300)", c.cont, tgt, r)
			}
		}
	}
}
