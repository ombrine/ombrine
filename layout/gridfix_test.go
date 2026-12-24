package layout

import "testing"

// offset returns the offsetLeft/Top/Width/Height of #id.
func (p *page) offset(id string) (x, y, w, h float64) {
	n := p.doc.GetElementByID(id)
	if n == nil {
		p.t.Fatalf("no element #%s", id)
	}
	_, r := p.tr.Offset(n)
	return r.Min.X, r.Min.Y, r.W(), r.H()
}

func TestCompressibleReplacedMinContent(t *testing.T) {
	// CSS Sizing 3 §5.2.2: a replaced element with a percentage width (or
	// max-width) contributes only its border and padding to min-content;
	// a form control is compressible through a percentage width only
	p := layoutHTML(t, reset+`<div id=a style="width:min-content"><canvas style="width:100%;display:block"></canvas></div>
<div id=b style="width:min-content"><canvas style="max-width:100%;display:block;padding:0 3px"></canvas></div>
<div id=c style="width:min-content"><canvas style="display:block"></canvas></div>
<div id=d style="display:grid;grid-template-columns:min-content 1fr;width:500px"><div id=di><canvas style="width:100%;display:block"></canvas></div><div></div></div>
<div id=e style="display:flex;width:min-content"><div><canvas style="width:100%;display:block"></canvas></div></div>
<div id=f style="width:min-content"><button style="width:100%;display:block">label</button></div>`, 800, 600)
	if w := p.box("a").W(); w != 0 {
		t.Errorf("min-content width with canvas width:100%% = %g, want 0", w)
	}
	if w := p.box("b").W(); w != 6 {
		t.Errorf("min-content width with canvas max-width:100%% = %g, want 6 (padding)", w)
	}
	if w := p.box("c").W(); w != 300 {
		t.Errorf("min-content width with canvas = %g, want 300", w)
	}
	if w := p.box("di").W(); w != 0 {
		t.Errorf("min-content grid track = %g, want 0", w)
	}
	if w := p.box("e").W(); w != 0 {
		t.Errorf("min-content flex container = %g, want 0", w)
	}
	if w := p.box("f").W(); w < 20 {
		t.Errorf("buttons are not compressible: min-content width = %g", w)
	}
}

func TestIframeNoAspectRatio(t *testing.T) {
	// an iframe has a natural size (300x150) but no natural aspect ratio
	p := layoutHTML(t, reset+`<iframe id=a style="width:50px;border:0;display:block"></iframe>`, 800, 600)
	p.expect("a", 0, 0, 50, 150)
}

func TestAbsposGridDescendantArea(t *testing.T) {
	// CSS Grid §9.1: an abspos descendant (not a child) whose containing
	// block is the grid container uses its grid-placement properties; a
	// grid child without insets is statically placed at its grid area
	// (a non-child with auto insets keeps its static position in flow)
	p := layoutHTML(t, reset+`<div style="display:grid;position:relative;grid:50px 60px / 100px 200px;width:300px;height:110px">
<div style="grid-area:2/2"><div id=a style="position:absolute;grid-area:1/2;top:0;left:0;width:10px;height:10px"></div></div>
<div id=b style="position:absolute;grid-area:2/2;width:10px;height:10px"></div></div>`, 800, 600)
	if x, y, _, _ := p.offset("a"); x != 100 || y != 0 {
		t.Errorf("abspos descendant at (%g,%g), want its grid area (100,0)", x, y)
	}
	if x, y, _, _ := p.offset("b"); x != 100 || y != 50 {
		t.Errorf("abspos grid child static position (%g,%g), want (100,50)", x, y)
	}
}

func TestVerticalGridContainer(t *testing.T) {
	// a vertical-rl grid container: rows run right to left along x,
	// columns top to bottom along y
	p := layoutHTML(t, reset+`<div id=g style="writing-mode:vertical-rl;display:grid;position:relative;grid-template-columns:20px 30px;grid-template-rows:5px 6px;border:3px solid">
<div id=a style="grid-area:2/2;width:4px;height:7px"></div><div></div></div>
<div id=h style="writing-mode:vertical-lr;display:grid;position:relative;width:20px;height:20px;grid-template:20px/20px"><div id=b style="width:10px;height:10px;justify-self:end"></div></div>`, 800, 600)
	if _, _, w, h := p.offset("g"); w != 17 || h != 56 {
		t.Errorf("vertical grid size %gx%g, want 17x56", w, h)
	}
	// row 2 is the 6px-wide left one; block-start is its right edge
	if x, y, w, h := p.offset("a"); x != 2 || y != 20 || w != 4 || h != 7 {
		t.Errorf("item at (%g,%g %gx%g), want (2,20 4x7)", x, y, w, h)
	}
	if x, y, _, _ := p.offset("b"); x != 0 || y != 10 {
		t.Errorf("vertical-lr justify-self:end item at (%g,%g), want (0,10)", x, y)
	}
}

func TestPercentWidthCheckboxFlexShrink(t *testing.T) {
	// the content size suggestion of a checkbox with width:100% is its
	// natural size (the percentage acts as auto), so it shrinks
	p := layoutHTML(t, reset+`<div style="display:flex;width:200px"><input type=checkbox id=c style="width:100%"><div id=s style="width:40px;height:20px"></div></div>`, 800, 600)
	if w := p.box("s").W(); w < 20 {
		t.Errorf("sibling width %g, want the checkbox to shrink", w)
	}
}

// TestPctInAnonStretchedItem: a height:100% inline-block next to a block
// sibling sits in an anonymous block, which percentage heights skip: it
// resolves against the stretched grid item's height, also when the
// stretched height equals the item's measured content height, whose
// layout the size cache must not reuse (Chromium: #p 30px tall, #q at
// 30; FuzzIncremental hash-c-intrinsic-track-keywords).
func TestPctInAnonStretchedItem(t *testing.T) {
	p := layoutHTML(t, reset+`<style>.i{display:inline-block;vertical-align:top;height:10px;width:40px}</style>
<div style="display:grid;grid-template-columns:auto auto;width:300px"><div><span class=i></span></div>`+
		`<div id=c><span id=p class=i style="height:100%"><span class=i style="display:block"></span></span><span id=q class=i style="display:grid"></span></div></div>`, 800, 600)
	if h := p.box("c").H(); h != 30 {
		t.Fatalf("#c height %g, want 30", h)
	}
	if h := p.box("p").H(); h != 30 {
		t.Errorf("#p height %g, want 30 (100%% of the stretched item)", h)
	}
	if y := p.box("q").Min.Y; y != 30 {
		t.Errorf("#q at y=%g, want 30", y)
	}
}
