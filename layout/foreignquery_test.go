package layout

import (
	"math"
	"strings"
	"testing"

	"browser/dom"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
	"browser/svg"
)

// withSVGHooks wires the svg hooks as the engine does, for one test.
func withSVGHooks(t *testing.T) {
	t.Helper()
	oldR, oldH, oldS, oldI, oldW, oldZ := svg.RenderForeignObject, svg.HitTestForeignObject, RenderSVG, SVGHitTest, SVGHitTestWith, SVGIntrinsicSize
	t.Cleanup(func() {
		svg.RenderForeignObject, svg.HitTestForeignObject, RenderSVG, SVGHitTest, SVGHitTestWith, SVGIntrinsicSize = oldR, oldH, oldS, oldI, oldW, oldZ
	})
	RenderSVG, SVGHitTest, SVGIntrinsicSize = svg.Render, svg.HitTest, svg.IntrinsicSize
	InstallSVGHooks()
}

// foreignQueryPage mirrors testdata/oracle/svg/foreignobject-geometry.html;
// the expected rects below are Chromium's.
const foreignQueryPage = `<!doctype html><style>body{margin:0;font:16px/20px sans-serif} .box{height:240px;position:relative}</style>
<div class=box style="padding:20px"><svg width="48" height="48" viewBox="0 0 48 48"><foreignObject id=Afo x="4" y="4" width="40" height="40"><div id="Aw" style="width:40px;height:40px"><img id="Ai" style="display:block;width:40px;height:40px"></div></foreignObject><rect x="1" y="2" width="10" height="10"/></svg></div>
<div class=box><svg width="96" height="96" viewBox="0 0 48 48" style="display:block"><foreignObject x="4" y="4" width="40" height="40"><div id="Bw" style="margin-left:10px;width:20px;height:10px"></div></foreignObject></svg></div>
<div class=box><svg width="200" height="200" style="display:block"><g transform="translate(20,10) scale(2)"><foreignObject x="5" y="5" width="50" height="30" transform="rotate(90 30 20)"><div id="Cw" style="width:20px;height:10px;margin-left:5px"></div></foreignObject></g></svg></div>
<div class=box><svg width="100" height="100" style="display:block;border:2px solid black;padding:3px;transform:translate(7px,3px) scale(0.5);transform-origin:0 0"><foreignObject x="10" y="10" width="60" height="60"><div id="Dw" style="width:20px;height:10px;transform:translateX(5px)"></div></foreignObject></svg></div>
<div class=box><svg width="200" height="200" style="display:block"><foreignObject x="10" y="10" width="150" height="150"><div style="padding:5px"><svg id=Esvg width="100" height="100" viewBox="0 0 50 50" style="display:block"><foreignObject x="5" y="5" width="40" height="40"><div id="Ew" style="width:10px;height:10px"></div></foreignObject><rect id=Er x="1" y="2" width="4" height="3"/></svg></div></foreignObject></svg></div>
<div class=box><svg width="100" height="100" style="display:block"><defs><foreignObject x="10" y="10" width="60" height="60"><div id="Fw" style="width:20px;height:10px"></div></foreignObject></defs><foreignObject x="10" y="10" width="60" height="60" style="display:none"><div id="Fn" style="width:20px;height:10px"></div></foreignObject></svg></div>
<div class=box><svg width="200" height="200" style="display:block"><foreignObject x="10" y="10" width="150" height="150"><div id=Gs style="width:50px;height:40px;overflow:hidden;border:1px solid"><div style="height:100px;width:30px"></div></div><div id=Ga style="position:absolute;left:7px;top:9px;width:5px;height:5px"></div><div id=Gr style="position:relative;left:3px;margin-top:2px"><div id=Grc style="width:5px;height:5px"></div></div></foreignObject></svg></div>
<div class=box><svg width="100" height="50" viewBox="0 0 50 50" style="display:block"><foreignObject x="0" y="0" width="50" height="50"><div id="Iw" style="width:10px;height:10px"></div></foreignObject></svg></div>`

func foreignQueryTree(t *testing.T) (*dom.Document, *Tree) {
	t.Helper()
	withSVGHooks(t)
	doc := html.ParseString(foreignQueryPage, html.ParseOptions{})
	r := style.NewResolver(doc)
	return doc, Layout(doc, r, resource.Null{}, Viewport{W: 800, H: 800, DPR: 1})
}

func rectNear(a, b geom.Rect) bool {
	const eps = 0.01
	return math.Abs(a.Min.X-b.Min.X) < eps && math.Abs(a.Min.Y-b.Min.Y) < eps &&
		math.Abs(a.Max.X-b.Max.X) < eps && math.Abs(a.Max.Y-b.Max.Y) < eps
}

func TestForeignObjectQueryRects(t *testing.T) {
	doc, tr := foreignQueryTree(t)
	for _, c := range []struct {
		id   string
		want geom.Rect
	}{
		{"Aw", geom.RectXYWH(24, 24, 40, 40)},
		{"Ai", geom.RectXYWH(24, 24, 40, 40)},
		{"Bw", geom.RectXYWH(28, 288, 40, 20)},  // viewBox scale 2
		{"Cw", geom.RectXYWH(90, 530, 20, 40)},  // g translate+scale, fo rotate(90)
		{"Dw", geom.RectXYWH(17, 770.5, 10, 5)}, // svg border/padding and CSS transform, div CSS transform
		{"Ew", geom.RectXYWH(25, 1025, 20, 20)}, // nested foreignObject
		{"Gs", geom.RectXYWH(10, 1490, 52, 42)}, // border box
		{"Ga", geom.RectXYWH(17, 1499, 5, 5)},   // abspos: the foreignObject is its containing block
		{"Gr", geom.RectXYWH(13, 1534, 150, 5)}, // relpos
		{"Grc", geom.RectXYWH(13, 1534, 5, 5)},
		{"Iw", geom.RectXYWH(25, 1720, 10, 10)}, // preserveAspectRatio xMidYMid meet
	} {
		n := doc.GetElementByID(c.id)
		r, ok := tr.BorderBox(n)
		if !ok || !rectNear(r, c.want) {
			t.Errorf("%s: BorderBox = %v %v, want %v", c.id, r, ok, c.want)
		}
		if rs := tr.ClientRects(n); len(rs) != 1 || !rectNear(rs[0], c.want) {
			t.Errorf("%s: ClientRects = %v, want [%v]", c.id, rs, c.want)
		}
	}
	for _, id := range []string{"Fw", "Fn"} { // inside <defs>, display: none
		n := doc.GetElementByID(id)
		if r, ok := tr.BorderBox(n); ok {
			t.Errorf("%s: BorderBox = %v, want none", id, r)
		}
		if rs := tr.ClientRects(n); len(rs) != 0 {
			t.Errorf("%s: ClientRects = %v, want none", id, rs)
		}
		if p, r := tr.Offset(n); p != nil || r != (geom.Rect{}) {
			t.Errorf("%s: Offset = %v %v, want nil", id, p, r)
		}
	}
	if tr.outer != nil {
		t.Error("outer matrix left set on the main tree")
	}
}

func TestForeignObjectQueryOffsets(t *testing.T) {
	doc, tr := foreignQueryTree(t)
	afo := doc.GetElementByID("Afo")
	for _, c := range []struct {
		id, parent string // parent "" = the foreignObject
		want       geom.Rect
	}{
		{"Aw", "", geom.RectXYWH(0, 0, 40, 40)},
		{"Ai", "", geom.RectXYWH(0, 0, 40, 40)},
		{"Bw", "", geom.RectXYWH(10, 0, 20, 10)},
		{"Cw", "", geom.RectXYWH(5, 0, 20, 10)},
		{"Dw", "", geom.RectXYWH(0, 0, 20, 10)},
		{"Ew", "", geom.RectXYWH(0, 0, 10, 10)},
		{"Ga", "", geom.RectXYWH(7, 9, 5, 5)},
		{"Gr", "", geom.RectXYWH(3, 44, 150, 5)},
		{"Grc", "Gr", geom.RectXYWH(0, 0, 5, 5)},
	} {
		n := doc.GetElementByID(c.id)
		p, r := tr.Offset(n)
		want := (*dom.Node)(nil)
		if c.parent != "" {
			want = doc.GetElementByID(c.parent)
		} else {
			for want = n.ParentElement(); want != nil && want.LocalName != "foreignObject"; want = want.ParentElement() {
			}
		}
		if p != want || !rectNear(r, c.want) {
			t.Errorf("%s: Offset = %v %v, want %v %v", c.id, p, r, want, c.want)
		}
	}
	if p, _ := tr.Offset(doc.GetElementByID("Aw")); p != afo {
		t.Errorf("Aw offsetParent = %v, want the foreignObject", p)
	}
	if sw, sh, cw, ch := tr.ScrollInfo(doc.GetElementByID("Aw")); sw != 40 || sh != 40 || cw != 40 || ch != 40 {
		t.Errorf("Aw ScrollInfo = %v %v %v %v, want 40 40 40 40", sw, sh, cw, ch)
	}
	if sw, sh, cw, ch := tr.ScrollInfo(doc.GetElementByID("Gs")); sw != 50 || sh != 100 || cw != 50 || ch != 40 {
		t.Errorf("Gs ScrollInfo = %v %v %v %v, want 50 100 50 40", sw, sh, cw, ch)
	}
}

func TestForeignObjectQueryHitTest(t *testing.T) {
	doc, tr := foreignQueryTree(t)
	for _, c := range []struct {
		x, y float64
		id   string
	}{
		{44, 44, "Ai"},
		{30, 290, "Bw"},
		{100, 550, "Cw"},
		{20, 772, "Dw"},
		{35, 1035, "Ew"},
		{19, 1501, "Ga"},
		{30, 1725, "Iw"},
	} {
		if n, _ := tr.HitTest(c.x, c.y); n != doc.GetElementByID(c.id) {
			t.Errorf("HitTest(%v, %v) = %v, want #%s", c.x, c.y, n, c.id)
		}
	}
	// the foreignObject's own area beside its content hits it, as in Chromium
	if n, _ := tr.HitTest(12, 300); n != doc.GetElementByID("Bw").ParentElement() {
		t.Errorf("HitTest beside the content = %v, want the foreignObject", n)
	}
}

func TestForeignObjectSVGViewport(t *testing.T) {
	doc, tr := foreignQueryTree(t)
	// the svg inside the outer foreignObject of box E: at (15, 1015) in the document
	vp, m, ok := tr.SVGViewport(doc.GetElementByID("Esvg"))
	if !ok {
		t.Fatal("SVGViewport: not found")
	}
	if got := m.TransformRect(vp); !rectNear(got, geom.RectXYWH(15, 1015, 100, 100)) {
		t.Errorf("Esvg viewport in the document = %v, want (15,1015) 100x100", got)
	}
	// a shape in it, mapped as webapi does for getBoundingClientRect
	er := doc.GetElementByID("Er")
	got := m.Mul(svg.ScreenCTM(er, tr.r, vp)).TransformRect(svg.BBox(er, tr.r))
	if !rectNear(got, geom.RectXYWH(17, 1019, 8, 6)) {
		t.Errorf("Er = %v, want (17,1019) 8x6", got)
	}
	if _, _, ok := tr.SVGViewport(doc.GetElementByID("Aw")); ok {
		t.Error("SVGViewport of a div")
	}
}

// TestForeignObjectQueryDeepNesting: nesting beyond maxForeignDepth gives
// no geometry and no panic or hang.
func TestForeignObjectQueryDeepNesting(t *testing.T) {
	withSVGHooks(t)
	const depth = 20
	var b strings.Builder
	b.WriteString(`<!doctype html><body style="margin:0">`)
	for i := 0; i < depth; i++ {
		b.WriteString(`<svg width=100 height=100 style="display:block"><foreignObject x=1 y=1 width=99 height=99>`)
	}
	b.WriteString(`<div id=x style="width:5px;height:5px"></div>`)
	for i := 0; i < depth; i++ {
		b.WriteString(`</foreignObject></svg>`)
	}
	doc := html.ParseString(b.String(), html.ParseOptions{})
	tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	x := doc.GetElementByID("x")
	if _, ok := tr.BorderBox(x); ok {
		t.Error("geometry found beyond the nesting limit")
	}
	_ = tr.ClientRects(x)
	_, _ = tr.Offset(x)
	// within the limit: 3 levels at (1,1) each
	doc = html.ParseString(`<!doctype html><body style="margin:0">`+strings.Repeat(`<svg width=100 height=100 style="display:block"><foreignObject x=1 y=1 width=99 height=99>`, 3)+
		`<div id=x style="width:5px;height:5px"></div>`, html.ParseOptions{})
	tr = Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	if r, ok := tr.BorderBox(doc.GetElementByID("x")); !ok || !rectNear(r, geom.RectXYWH(3, 3, 5, 5)) {
		t.Errorf("3 levels: BorderBox = %v %v, want (3,3) 5x5", r, ok)
	}
}
