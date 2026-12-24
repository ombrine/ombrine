package layout

import (
	"image"
	"image/color"
	"math"
	"testing"

	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
	"browser/svg"
)

func foreignDoc(t *testing.T, inner string) (*dom.Document, *style.Resolver, *dom.Node) {
	t.Helper()
	src := `<!doctype html><style>body{margin:0;font:16px/20px sans-serif}</style>` +
		`<svg width=300 height=200><foreignObject id=fo x=30 y=40 width=100 height=50>` + inner + `</foreignObject></svg>`
	doc := html.ParseString(src, html.ParseOptions{})
	fo := doc.GetElementByID("fo")
	if fo == nil {
		t.Fatal("no foreignObject")
	}
	return doc, style.NewResolver(doc), fo
}

func isRed(c color.RGBA) bool  { return c.R > 200 && c.G < 50 && c.B < 50 && c.A > 200 }
func isBlue(c color.RGBA) bool { return c.B > 200 && c.R < 50 && c.G < 50 && c.A > 200 }

const redDiv = `<div id=d style="background:rgb(255,0,0);width:50px;height:20px"></div>`

func TestForeignObjectPaint(t *testing.T) {
	_, r, fo := foreignDoc(t, redDiv)
	img := image.NewRGBA(image.Rect(0, 0, 300, 200))
	c := gfx.NewCanvas(img)
	box := geom.RectXYWH(30, 40, 100, 50)
	PaintForeignObject(c, fo, r, resource.Null{}, box)
	if c.Transform() != geom.Identity {
		t.Errorf("transform not restored: %v", c.Transform())
	}
	for _, p := range []image.Point{{31, 41}, {78, 41}, {31, 58}, {78, 58}} {
		if !isRed(img.RGBAAt(p.X, p.Y)) {
			t.Errorf("pixel %v = %v, want red", p, img.RGBAAt(p.X, p.Y))
		}
	}
	for _, p := range []image.Point{{28, 45}, {82, 45}, {35, 62}, {35, 38}} {
		if isRed(img.RGBAAt(p.X, p.Y)) {
			t.Errorf("pixel %v is red, want empty", p)
		}
	}
}

func TestForeignObjectPaintScaled(t *testing.T) {
	_, r, fo := foreignDoc(t, redDiv)
	img := image.NewRGBA(image.Rect(0, 0, 300, 200))
	c := gfx.NewCanvas(img)
	c.SetTransform(geom.Scale(2, 2))
	box := geom.RectXYWH(10, 10, 100, 50)
	PaintForeignObject(c, fo, r, resource.Null{}, box)
	// div at (10,10)-(60,30) user space = (20,20)-(120,60) device
	for _, p := range []image.Point{{21, 21}, {118, 21}, {21, 58}, {118, 58}} {
		if !isRed(img.RGBAAt(p.X, p.Y)) {
			t.Errorf("pixel %v = %v, want red", p, img.RGBAAt(p.X, p.Y))
		}
	}
	for _, p := range []image.Point{{18, 30}, {123, 30}, {50, 63}} {
		if isRed(img.RGBAAt(p.X, p.Y)) {
			t.Errorf("pixel %v is red, want empty", p)
		}
	}
}

func TestForeignObjectHitTest(t *testing.T) {
	doc, r, fo := foreignDoc(t, redDiv+`<p id=p style="margin:0;pointer-events:none;height:10px;background:blue"></p>`)
	box := geom.RectXYWH(30, 40, 100, 50)
	d := doc.GetElementByID("d")
	if h := HitTestForeignObject(fo, r, resource.Null{}, box, geom.Pt(35, 45)); h != d {
		t.Errorf("hit = %v, want div", h)
	}
	// right of the div: only the foreignObject's own area
	if h := HitTestForeignObject(fo, r, resource.Null{}, box, geom.Pt(100, 45)); h != nil {
		t.Errorf("hit beside div = %v, want nil", h)
	}
	// pointer-events: none
	if h := HitTestForeignObject(fo, r, resource.Null{}, box, geom.Pt(35, 65)); h != nil {
		t.Errorf("hit on pointer-events:none = %v, want nil", h)
	}
	if h := HitTestForeignObject(fo, r, resource.Null{}, box, geom.Pt(5, 5)); h != nil {
		t.Errorf("hit outside = %v, want nil", h)
	}
}

func TestForeignObjectContainingBlock(t *testing.T) {
	_, r, fo := foreignDoc(t, `<div style="position:relative;width:20px;height:5px"></div>`+
		`<div style="position:absolute;right:0;bottom:0;width:10px;height:10px;background:rgb(0,0,255)"></div>`+
		`<div style="position:fixed;left:0;top:0;width:10px;height:10px;background:rgb(255,0,0)"></div>`+
		`<div style="width:200%;height:5px"></div>`)
	img := image.NewRGBA(image.Rect(0, 0, 300, 200))
	c := gfx.NewCanvas(img)
	PaintForeignObject(c, fo, r, resource.Null{}, geom.RectXYWH(30, 40, 100, 50))
	if px := img.RGBAAt(125, 85); !isBlue(px) {
		t.Errorf("abspos bottom-right pixel = %v, want blue", px)
	}
	if px := img.RGBAAt(35, 45); !isRed(px) {
		t.Errorf("fixed top-left pixel = %v, want red", px)
	}
	// no viewport scrollbars for overflowing content
	if px := img.RGBAAt(128, 60); px.A != 0 {
		t.Errorf("unexpected paint at right edge: %v", px)
	}
}

func TestForeignObjectCache(t *testing.T) {
	doc, r, fo := foreignDoc(t, redDiv)
	box := geom.RectXYWH(30, 40, 100, 50)
	res := resource.Null{}
	tree := func() *Tree {
		e := acquireForeign(fo, r, res, box)
		if e == nil {
			t.Fatal("entry busy")
		}
		defer e.mu.Unlock()
		return e.tree
	}
	t1 := tree()
	if t2 := tree(); t2 != t1 {
		t.Error("tree not reused for unchanged inputs")
	}
	d := doc.GetElementByID("d")
	d.SetAttribute("style", "background:rgb(255,0,0);width:80px;height:20px")
	t3 := tree()
	if t3 == t1 {
		t.Fatal("tree reused after DOM change")
	}
	if b, ok := t3.BorderBox(d); !ok || !near(b.W(), 80) {
		t.Errorf("div box = %v %v, want width 80", b, ok)
	}
	if t4 := acquireForeign(fo, r, res, geom.RectXYWH(0, 0, 60, 50)); t4 == nil || t4.tree == t3 {
		t.Error("tree reused for another box size")
	} else {
		t4.mu.Unlock()
	}
	r.InvalidateStyles()
	if t5 := tree(); t5 == t3 {
		t.Error("tree reused after style invalidation")
	}
	// re-entrant use of a busy entry is refused (no deadlock)
	e := acquireForeign(fo, r, res, box)
	if acquireForeign(fo, r, res, box) != nil {
		t.Error("busy entry acquired twice")
	}
	e.mu.Unlock()
}

func TestForeignObjectNotInMainTree(t *testing.T) {
	doc, r, _ := foreignDoc(t, redDiv)
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	d := doc.GetElementByID("d")
	if tr.boxOf[d] != nil {
		t.Error("foreignObject child has a box in the main tree")
	}
	// geometry queries reach it through the foreignObject (foreignquery.go)
	if r, ok := tr.BorderBox(d); !ok || r != geom.RectXYWH(30, 40, 50, 20) {
		t.Errorf("BorderBox = %v %v, want (30,40) 50x20", r, ok)
	}
}

// TestForeignObjectThroughSVG renders the document with the svg hooks wired
// (svg → foreignObject → nested svg).
func TestForeignObjectThroughSVG(t *testing.T) {
	oldR, oldH, oldS, oldI, oldW := svg.RenderForeignObject, svg.HitTestForeignObject, RenderSVG, SVGHitTest, SVGHitTestWith
	defer func() {
		svg.RenderForeignObject, svg.HitTestForeignObject, RenderSVG, SVGHitTest, SVGHitTestWith = oldR, oldH, oldS, oldI, oldW
	}()
	InstallSVGHooks()
	RenderSVG, SVGHitTest = svg.Render, svg.HitTest
	doc, r, _ := foreignDoc(t, redDiv+`<svg width=20 height=10 style="display:block"><rect id=rc width=20 height=10 fill="rgb(0,0,255)"/></svg>`)
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	img := image.NewRGBA(image.Rect(0, 0, 400, 300))
	tr.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, 400, 300))
	if px := img.RGBAAt(35, 45); !isRed(px) {
		t.Errorf("div pixel = %v, want red", px)
	}
	if px := img.RGBAAt(35, 65); !isBlue(px) {
		t.Errorf("nested svg pixel = %v, want blue", px)
	}
	if n, _ := tr.HitTest(35, 45); n != doc.GetElementByID("d") {
		t.Errorf("HitTest = %v, want div", n)
	}
	if n, _ := tr.HitTest(35, 65); n != doc.GetElementByID("rc") {
		t.Errorf("HitTest nested svg = %v, want rect", n)
	}
}

func TestForeignObjectBadInput(t *testing.T) {
	_, r, fo := foreignDoc(t, redDiv)
	img := image.NewRGBA(image.Rect(0, 0, 10, 10))
	c := gfx.NewCanvas(img)
	for _, b := range []geom.Rect{{}, geom.RectXYWH(0, 0, -5, 5), geom.RectXYWH(0, 0, 1e9, 5)} {
		PaintForeignObject(c, fo, r, nil, b)
		_ = HitTestForeignObject(fo, r, nil, b, geom.Pt(1, 1))
	}
	PaintForeignObject(c, nil, r, nil, geom.RectXYWH(0, 0, 5, 5))
	PaintForeignObject(c, fo, nil, nil, geom.RectXYWH(0, 0, 5, 5))
	_ = HitTestForeignObject(fo, r, nil, geom.RectXYWH(0, 0, 5, 5), geom.Pt(math.Inf(1), 0))
}
