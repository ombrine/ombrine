package engine

import (
	"testing"

	"browser/platform"
)

// A hover color change repaints only the region of the items that changed
// (not whole bands): a form control in another band is repainted as its
// own rectangle only (it used to force a repaint of its whole band at
// every relayout), and a change in a carousel slide clipped out of view
// repaints nothing. The frames stay
// pixel-identical to direct painting.
func TestTileCacheHoverRepaintsLocally(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<!DOCTYPE html><style>
body{margin:0;font:16px sans-serif}
#car{position:absolute;top:300px;left:20px;width:600px;height:150px;overflow:hidden;background:#eef}
#slide{position:absolute;left:2000px;top:10px;width:300px;height:120px;background:#c84}
#lnk{position:absolute;top:620px;left:40px}
#lnk:hover{color:red}
</style>
<input id=in value="search" style="position:absolute;top:10px;left:300px;width:400px">
<div id=car><div id=slide>hidden slide</div></div>
<a id=lnk href="#x">hover me</a>
<div style="height:3000px"></div>`})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	x, y := tp.center("lnk")
	tp.do(func(d *Doc) {
		ds, p := d.ds, d.ds.p
		ds.scrollTo(0, 0)
		tileStep(t, d, "first frame", true)
		tileStep(t, d, "settled", true)

		st := p.tiles.stats
		p.handleInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
		if ds.doc.Hovered() == nil {
			t.Fatal("link not hovered")
		}
		tileStep(t, d, "hover", true)
		// the link's region, and the input's (form controls are
		// repainted on every content change)
		if n, px := p.tiles.stats.bandsPainted-st.bandsPainted, p.tiles.stats.regionPixels-st.regionPixels; n != 0 || px > 60000 {
			t.Errorf("hover repainted %d bands and %d pixels of regions, want only small regions", n, px)
		}

		st = p.tiles.stats
		ds.doc.GetElementByID("slide").SetAttribute("style", "background:#48c")
		tileStep(t, d, "hidden slide change", true)
		if n, px := p.tiles.stats.bandsPainted-st.bandsPainted, p.tiles.stats.regionPixels-st.regionPixels; n != 0 || px > 25000 {
			t.Errorf("a change clipped out of view repainted %d bands and %d pixels of regions, want only the input's", n, px)
		}

		ds.doc.GetElementByID("in").SetValue("typed")
		tileStep(t, d, "form value", true)
		p.handleInput(platform.MouseEvent{X: 5, Y: 5, Kind: platform.MouseMove})
		tileStep(t, d, "unhover", true)
	})
}
