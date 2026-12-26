package layout

import (
	"testing"

	"browser/html"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
)

// TestEmptyBackdropFilterDamage verifies that changing backdrop-filter on an
// element whose group paints no items itself (e.g. a backgroundless table row
// with no cells, as well as a transparent block) produces damage in
// ViewItems/DiffBandItems.
func TestEmptyBackdropFilterDamage(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want geom.Rect
	}{
		{
			name: "transparent_block",
			src: `<!doctype html><style>body{margin:0;background:#fff}
#bg{width:200px;height:100px;background:#ff0000}
#ov{position:absolute;left:10px;top:10px;width:120px;height:60px;backdrop-filter:blur(2px)}
</style><div id=bg></div><div id=ov></div>`,
			want: geom.RectXYWH(10, 10, 120, 60),
		},
		{
			name: "empty_table_row",
			src: `<!doctype html><style>body{margin:0;background:#fff}
#bg{width:200px;height:100px;background:#ff0000}
table{position:absolute;left:10px;top:10px;border-collapse:collapse;border-spacing:0}
#ov{height:60px;backdrop-filter:blur(2px)}
</style><div id=bg></div><table><tr id=ov></tr><tr><td style="width:120px;height:1px;padding:0"></td></tr></table>`,
			want: geom.RectXYWH(10, 10, 120, 60),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := html.ParseString(tc.src, html.ParseOptions{})
			r := style.NewResolver(doc)
			doc.AddObserver(r.NoteMutation)
			vp := Viewport{W: 300, H: 200, DPR: 1}
			tr := Layout(doc, r, resource.Null{}, vp)
			if tr.err != nil {
				t.Fatal(tr.err)
			}
			view := geom.RectXYWH(0, 0, 300, 200)
			before, _, ok := tr.ViewItems(view)
			if !ok {
				t.Fatal("initial ViewItems failed")
			}

			ov := doc.GetElementByID("ov")
			ov.SetAttribute("style", "height:60px;backdrop-filter:blur(12px)")
			r.Settle()
			if !tr.RestylePaint(r.PaintChanges()) {
				tr = Relayout(tr, doc, r, resource.Null{}, vp)
			}
			after, _, ok := tr.ViewItems(view)
			if !ok {
				t.Fatal("after ViewItems failed")
			}
			rects, diffOK := DiffBandItems(before, after)
			if diffOK && len(rects) == 0 {
				t.Fatalf("empty backdrop-filter change produced zero damage rects")
			}
			covered := false
			for _, rc := range rects {
				if rc.Min.X <= tc.want.Min.X && rc.Min.Y <= tc.want.Min.Y && rc.Max.X >= tc.want.Max.X && rc.Max.Y >= tc.want.Max.Y {
					covered = true
				}
			}
			if diffOK && !covered {
				t.Errorf("damage rects %v do not cover backdrop box %v", rects, tc.want)
			}
		})
	}
}
