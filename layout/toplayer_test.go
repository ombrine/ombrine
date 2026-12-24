package layout

import (
	"image"
	"testing"

	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// A modal dialog paints in the top layer, above content with any
// z-index, over its ::backdrop; hit testing skips the inert rest of the
// document and gives the dialog on its backdrop.
func TestTopLayerModalDialog(t *testing.T) {
	doc := html.ParseString(`<!doctype html><style>body{margin:0;background:#fff}
#cover{position:fixed;left:0;top:0;width:800px;height:600px;z-index:1000;background:#0f0;opacity:.5}
dialog{width:200px;height:100px;padding:0;border:0;background:#00f}
dialog::backdrop{background:rgba(0,0,0,.5)}</style>
<button id=behind style="width:300px;height:200px">behind</button>
<div id=cover></div>
<div style="position:relative;z-index:5;opacity:.9"><dialog id=d><span id=in>x</span></dialog></div>`, html.ParseOptions{})
	d := doc.GetElementByID("d")
	behind := doc.GetElementByID("behind")
	lay := func() *Tree {
		tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
		if tr.err != nil {
			t.Fatal(tr.err)
		}
		return tr
	}
	pixel := func(tr *Tree, x, y int) [3]uint8 {
		img := image.NewRGBA(image.Rect(0, 0, 800, 600))
		tr.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, 800, 600))
		c := img.RGBAAt(x, y)
		return [3]uint8{c.R, c.G, c.B}
	}
	hit := func(tr *Tree, x, y float64) *dom.Node {
		n, _ := tr.HitTest(x, y)
		return n
	}
	// before: the cover (z-index 1000) is on top of the button
	tr := lay()
	if n := hit(tr, 150, 100); n != doc.GetElementByID("cover") {
		t.Fatalf("before: hit %v", n)
	}
	doc.GetElementByID("cover").SetAttribute("style", "pointer-events:none")
	tr = lay()
	if n := hit(tr, 150, 100); n != behind {
		t.Fatalf("before: hit %v, want the button", n)
	}

	d.SetAttribute("open", "")
	d.SetModal(true)
	tr = lay()
	r, ok := tr.BorderBox(d)
	if !ok || r.Min.X != 300 || r.Min.Y != 250 || r.W() != 200 || r.H() != 100 {
		t.Fatalf("modal dialog box %v %v, want centered 200x100", r, ok)
	}
	// painted above the cover's z-index and outside its ancestor's
	// stacking context
	if p := pixel(tr, 400, 300); p != [3]uint8{0, 0, 255} {
		t.Errorf("dialog center pixel %v, want blue", p)
	}
	// the backdrop darkens everything else, the cover included
	if p := pixel(tr, 10, 590); p[0] < 50 || p[0] > 80 || p[1] < 110 || p[1] > 145 {
		t.Errorf("backdrop pixel %v, want about (64,128,64)", p)
	}
	// hit testing: the button behind is inert, the backdrop hits the dialog
	if n := hit(tr, 150, 100); n != d {
		t.Errorf("behind the modal dialog: hit %v, want the dialog", n)
	}
	if n := hit(tr, 400, 300); n != d && n != doc.GetElementByID("in") {
		t.Errorf("dialog center: hit %v", n)
	}

	d.RemoveAttribute("open")
	if d.IsModal() {
		t.Fatal("closed dialog still modal")
	}
	tr = lay()
	if n := hit(tr, 150, 100); n != behind {
		t.Errorf("after close: hit %v, want the button", n)
	}
}
