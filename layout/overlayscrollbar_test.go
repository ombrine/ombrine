package layout

import (
	"image"
	"testing"

	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// With Viewport.OverlayScrollbars (a mobile viewport, as Chrome for
// Android), scroll containers reserve no scrollbar space, custom
// ::-webkit-scrollbar sizes included, and paint no bars: an off-canvas
// menu with overflow-y: scroll keeps its full width and shows no
// horizontal scrollbar.
func TestOverlayScrollbarsMobile(t *testing.T) {
	src := `<!doctype html><style>body{margin:0}
.box{width:72px;height:60px;overflow:scroll;background:#fff}
.box>i{display:block;width:200px;height:200px}
.w8::-webkit-scrollbar{width:8px;height:8px}
</style><div id=a class=box><i></i></div><div id=b class="box w8"><i></i></div>`
	for _, overlay := range []bool{false, true} {
		doc := html.ParseString(src, html.ParseOptions{})
		r := style.NewResolver(doc)
		vp := Viewport{W: 400, H: 300, DPR: 1, ClassicScrollbars: true, OverlayScrollbars: overlay}
		tr := Layout(doc, r, resource.Null{}, vp)
		if tr.err != nil {
			t.Fatal(tr.err)
		}
		for id, classic := range map[string][2]float64{"a": {57, 45}, "b": {64, 52}} {
			_, _, cw, ch := tr.ScrollInfo(doc.GetElementByID(id))
			want := classic
			if overlay {
				want = [2]float64{72, 60}
			}
			if cw != want[0] || ch != want[1] {
				t.Errorf("overlay=%v #%s: client %vx%v, want %vx%v", overlay, id, cw, ch, want[0], want[1])
			}
		}
		img := image.NewRGBA(image.Rect(0, 0, 80, 130))
		tr.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, 80, 130))
		// the bottom right corner of #a: a scrollbar corner or white
		if c := img.RGBAAt(68, 56); overlay != (c.R == 255 && c.G == 255 && c.B == 255) {
			t.Errorf("overlay=%v: pixel in #a's scrollbar corner %v", overlay, c)
		}
	}
}
