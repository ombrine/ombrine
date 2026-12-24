package svg

import (
	"math"
	"testing"

	"browser/html"
	"browser/internal/geom"
	"browser/style"
)

func TestForeignObjectPlacement(t *testing.T) {
	src := `<!doctype html><body>
<svg id=s width=200 height=200 viewBox="0 0 100 100">
 <g transform="translate(10,5)">
  <foreignObject id=a x=5 y=6 width=20 height=10 transform="scale(2)"></foreignObject>
  <foreignObject id=pct x="10%" y="20%" width="50%" height="25%"></foreignObject>
 </g>
 <defs><foreignObject id=indefs width=10 height=10></foreignObject></defs>
 <mask id=m><foreignObject id=inmask width=10 height=10></foreignObject></mask>
 <g style="display:none"><foreignObject id=hidden width=10 height=10></foreignObject></g>
 <foreignObject id=auto width=10></foreignObject>
 <foreignObject id=zero width=0 height=10></foreignObject>
 <switch><foreignObject id=sw1 requiredExtensions="urn:nope" width=10 height=10></foreignObject><foreignObject id=sw2 width=10 height=10></foreignObject></switch>
 <svg x=50 y=50 width=50 height=50 viewBox="0 0 10 10"><foreignObject id=nested x=1 y=2 width=3 height=4></foreignObject></svg>
 <foreignObject id=outer x=3 y=3 width=50 height=50><svg width=40 height=40><foreignObject id=inner x=1 y=2 width=5 height=6></foreignObject></svg></foreignObject>
</svg></body>`
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	vp := geom.RectXYWH(7, 9, 200, 200) // the <svg> content box in the caller's space
	near := func(a, b geom.Rect) bool {
		return math.Abs(a.Min.X-b.Min.X) < 1e-9 && math.Abs(a.Min.Y-b.Min.Y) < 1e-9 &&
			math.Abs(a.Max.X-b.Max.X) < 1e-9 && math.Abs(a.Max.Y-b.Max.Y) < 1e-9
	}
	for _, c := range []struct {
		id        string
		box, page geom.Rect // page: box mapped through m
	}{
		// viewBox ×2, translate(10,5), scale(2)
		{"a", geom.RectXYWH(5, 6, 20, 10), geom.RectXYWH(7+2*(10+2*5), 9+2*(5+2*6), 80, 40)},
		// percentages of the viewBox
		{"pct", geom.RectXYWH(10, 20, 50, 25), geom.RectXYWH(7+2*(10+10), 9+2*(5+20), 100, 50)},
		{"sw2", geom.RectXYWH(0, 0, 10, 10), geom.RectXYWH(7, 9, 20, 20)},
		// nested svg: x/y 50 and viewBox ×5 inside the outer ×2
		{"nested", geom.RectXYWH(1, 2, 3, 4), geom.RectXYWH(7+2*(50+5), 9+2*(50+10), 30, 40)},
		// an <svg> directly in foreignObject content starts its own fragment:
		// vp is then that inner svg's viewport
		{"inner", geom.RectXYWH(1, 2, 5, 6), geom.RectXYWH(8, 11, 5, 6)},
	} {
		m, box, ok := ForeignObjectPlacement(doc.GetElementByID(c.id), r, nil, vp)
		if !ok || !near(box, c.box) || !near(m.TransformRect(box), c.page) {
			t.Errorf("%s: box %v page %v ok %v, want %v %v", c.id, box, m.TransformRect(box), ok, c.box, c.page)
		}
	}
	for _, id := range []string{"indefs", "inmask", "hidden", "auto", "zero", "sw1", "s"} {
		if _, box, ok := ForeignObjectPlacement(doc.GetElementByID(id), r, nil, vp); ok {
			t.Errorf("%s: placed at %v, want not rendered", id, box)
		}
	}
	if _, _, ok := ForeignObjectPlacement(doc.GetElementByID("a"), r, nil, geom.RectXYWH(math.NaN(), 0, 1, 1)); ok {
		t.Error("NaN viewport accepted")
	}
	if _, _, ok := ForeignObjectPlacement(nil, r, nil, vp); ok {
		t.Error("nil node accepted")
	}
}
