package layout

import "testing"

// Regression tests for box-level fixes found by the Chromium oracle
// (testdata/oracle). Expected values are Chromium's.

func TestSelfCollapsingBlockPosition(t *testing.T) {
	// the top border edge of a block whose margins collapse through it is
	// placed as if it had a bottom border (CSS2 §8.3.1)
	p := layoutHTML(t, reset+`<div id=a style="height:10px"></div><div id=e style="margin:20px 0 35px"></div><div id=b style="height:10px"></div>
<div id=c style="height:10px"></div><a id=z href="#" style="display:block;height:0;margin:15px 0"></a><div id=d style="height:10px"></div>`, 800, 600)
	p.expect("e", 0, 30, 800, 0)
	p.expectY("b", 45)
	p.expectY("d", 80) // height:0 also collapses through
}

func TestEmptyInlineIsPhantomLine(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0}</style><body><a href="/x"></a><div id=m style="margin:20px;height:40px"></div>`, 800, 600)
	p.expect("m", 20, 20, 760, 40)
	r, _ := p.tr.BorderBox(p.doc.Body())
	if !near(r.Min.Y, 20) || !near(r.H(), 40) {
		t.Errorf("body = %v, want y=20 h=40", r)
	}
}

func TestAspectRatioWidthFromHeight(t *testing.T) {
	p := layoutHTML(t, reset+`<div id=c style="float:left;height:50px;aspect-ratio:3"></div>
<div id=d style="clear:both;width:100px;aspect-ratio:4;overflow:hidden"><div style="height:60px"></div></div>
<div id=e style="width:100px;aspect-ratio:4"><div style="height:60px"></div></div>`, 800, 600)
	p.expect("c", 0, 0, 150, 50)
	p.expect("d", 0, 50, 100, 25) // overflow:hidden: no content-based minimum
	p.expect("e", 0, 75, 100, 60)
}

func TestGridStretchesFormControlsAndRatioBoxes(t *testing.T) {
	p := layoutHTML(t, reset+`<form style="display:grid;grid-template-columns:120px 1fr;gap:8px 12px;width:400px">
<label>N</label><input id=i style="height:28px;box-sizing:border-box;margin:0"></form>
<div style="display:grid;grid-template-columns:200px"><div id=v style="aspect-ratio:2"></div></div>`, 800, 600)
	p.expect("i", 132, 0, 268, 28)
	p.expect("v", 0, 28, 200, 100)
}

func TestAbsposStaticPositions(t *testing.T) {
	p := layoutHTML(t, reset+`<div style="display:flex;position:relative;width:300px;height:50px;justify-content:center;align-items:center"><div style="width:50px;height:20px"></div><div id=a style="position:absolute;width:10px;height:10px"></div></div>
<div dir=rtl style="position:relative;width:300px;height:50px"><div id=r style="position:absolute;width:40px;height:10px"></div></div>
<div style="display:flex;flex-direction:column;position:relative;width:200px;height:100px;justify-content:flex-end;align-items:flex-end"><div id=c style="position:absolute;width:30px;height:20px"></div></div>`, 800, 600)
	p.expect("a", 145, 20, 10, 10)
	p.expect("r", 260, 50, 40, 10)
	p.expect("c", 170, 180, 30, 20)
}

func TestQuirksBodyFillsViewport(t *testing.T) {
	p := layoutHTML(t, `<html><style>html,body{margin:0}#a{height:50%}#d{height:50%}</style><body><div id=a></div><div><div><div id=d></div></div></div></body></html>`, 800, 800)
	p.expect("a", 0, 0, 800, 400)
	p.expect("d", 0, 400, 800, 400) // percentage height quirk: auto-height ancestors are skipped
	p = layoutHTML(t, `<html><style>body{margin:8px;font:16px/20px sans-serif}</style><body><p id=p>x</p></body></html>`, 800, 800)
	p.expectY("p", 8) // quirky UA margin of body's first child is ignored
}

func TestBlockInInlinePaintAndHit(t *testing.T) {
	p := layoutHTML(t, reset+`<a id=l href="/two">x<div id=d style="width:100px;height:30px"></div>y</a>`, 800, 600)
	p.expect("d", 0, 20, 100, 30)
	found := false
	for _, it := range p.tr.dl.items {
		if it.box != nil && it.box.Node == p.doc.GetElementByID("d") && it.kind == dBox {
			found = true
		}
	}
	if !found {
		t.Errorf("block inside an inline box has no display item")
	}
	if n, _ := p.tr.HitTest(10, 30); n != p.doc.GetElementByID("d") {
		t.Errorf("HitTest(10,30) = %v, want the div", n)
	}
	for _, x := range []float64{10, 300} {
		if n := p.tr.LinkAt(x, 30); n != p.doc.GetElementByID("l") {
			t.Errorf("LinkAt(%v,30) = %v, want the link", x, n)
		}
	}
}

func TestColWidthsInColgroup(t *testing.T) {
	p := layoutHTML(t, reset+`<table style="table-layout:fixed;width:400px;border-spacing:0"><col style="width:100px"><col><col style="width:20%">
<tr><td id=a style="padding:0"></td><td id=b style="padding:0"></td><td id=c style="padding:0"></td></tr></table>
<table style="border-spacing:0"><caption style="width:300px">c</caption><tr><td id=w style="padding:0;width:50px"></td></tr></table>`, 800, 600)
	p.expect("a", 0, 0, 100, p.box("a").H())
	p.expect("b", 100, 0, 220, p.box("b").H())
	p.expect("c", 320, 0, 80, p.box("c").H())
	if r := p.box("w"); !near(r.W(), 300) {
		t.Errorf("cell under a wide caption is %.2f wide, want 300", r.W())
	}
}

func TestFlexOrderPaintOrder(t *testing.T) {
	p := layoutHTML(t, reset+`<div style="display:flex"><div id=a style="order:2;margin-left:-50px;width:100px;height:50px"></div><div id=b style="order:1;width:100px;height:50px"></div></div>`, 800, 600)
	if n, _ := p.tr.HitTest(75, 25); n != p.doc.GetElementByID("a") {
		t.Errorf("HitTest(75,25) = %v, want #a (later in order-modified document order)", n)
	}
}

func TestGridTracksAndBoxEdges(t *testing.T) {
	p := layoutHTML(t, reset+`<div id=g style="display:grid;grid-template-columns:30px repeat(auto-fit,20px);width:100px;grid-auto-rows:10px"><div></div><div></div><div></div><div style="grid-row:3"></div></div>
<div id=b style="margin:1px 2px 3px 4px;border:5px solid;padding:6px 7px 8px 9px;overflow:scroll"></div>`, 800, 600)
	cols, rows, ok := p.tr.GridTracks(p.doc.GetElementByID("g"))
	if !ok || len(cols) != 4 || cols[0] != 30 || cols[1] != 20 || cols[3] != 0 || len(rows) != 3 || rows[2] != 10 {
		t.Errorf("GridTracks = %v %v %v", cols, rows, ok)
	}
	if _, _, ok := p.tr.GridTracks(p.doc.GetElementByID("b")); ok {
		t.Errorf("GridTracks of a block: ok")
	}
	m, bo, pd, ok := p.tr.BoxEdges(p.doc.GetElementByID("b"))
	if !ok || m != [4]float64{1, 2, 3, 4} || bo != [4]float64{5, 5, 5, 5} || pd != [4]float64{6, 7, 8, 9} {
		t.Errorf("BoxEdges = %v %v %v %v", m, bo, pd, ok)
	}
}
