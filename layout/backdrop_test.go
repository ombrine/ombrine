package layout

import (
	"image"
	"testing"

	"browser/gfx"
	"browser/internal/geom"
)

const backdropPage = reset + `<style>html{background:#fff}
#content{position:absolute;left:20px;top:20px;width:300px;height:120px;
  background:repeating-linear-gradient(90deg,#ff00ff 0 6px,#ffffff 6px 12px)}
#header{position:absolute;left:0;top:0;width:400px;height:200px;backdrop-filter:blur(10px)}
#side{position:absolute;left:0;top:220px;width:300px;height:40px;
  background:repeating-linear-gradient(90deg,#ff00ff 0 6px,#ffffff 6px 12px)}
#half{position:absolute;left:0;top:220px;width:150px;height:40px;backdrop-filter:grayscale(1);border-radius:10px}
</style><div id=content></div><div id=header></div><div id=side></div><div id=half></div>`

func countMagenta(img *image.RGBA, r image.Rectangle) int {
	n := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			o := img.PixOffset(x, y)
			if img.Pix[o] == 255 && img.Pix[o+1] == 0 && img.Pix[o+2] == 255 {
				n++
			}
		}
	}
	return n
}

// backdrop-filter filters what is painted below the element inside its
// border box (a translucent header blurring the content under it).
func TestBackdropFilterPainted(t *testing.T) {
	p := layoutHTML(t, backdropPage, 400, 300)
	img := paintWith(t, p, 400, 300, geom.Identity, geom.Rect{})
	if n := countMagenta(img, image.Rect(0, 0, 400, 200)); n != 0 {
		t.Errorf("%d sharp magenta pixels under the blurred header", n)
	}
	// grayscale: the right half of #side keeps its colour, the rounded
	// corner of #half too
	if n := countMagenta(img, image.Rect(10, 222, 140, 258)); n != 0 {
		t.Errorf("%d magenta pixels under the grayscale backdrop", n)
	}
	if n := countMagenta(img, image.Rect(150, 220, 300, 260)); n == 0 {
		t.Errorf("no magenta outside the backdrop element")
	}
	if n := countMagenta(img, image.Rect(0, 220, 2, 222)); n == 0 {
		t.Errorf("rounded corner of the backdrop element filtered")
	}
	// the display list cannot be split into cached scrolling bands
	if p.tr.ScrollLayerSplit() {
		t.Errorf("ScrollLayerSplit with a backdrop-filter element")
	}
	// a damaged item under the element damages the whole element
	items, _, ok := p.tr.ViewItems(geom.RectXYWH(0, 0, 400, 300))
	if !ok {
		t.Fatal("no view items")
	}
	covered := false
	for _, it := range items {
		if it.Rect.Min.X <= 0 && it.Rect.Min.Y <= 0 && it.Rect.Max.X >= 400 && it.Rect.Max.Y >= 200 {
			covered = true
		}
	}
	if !covered {
		t.Errorf("no item damages the whole backdrop element: %v", items)
	}
	// painting the dirty region of the element alone matches
	full := image.NewRGBA(image.Rect(0, 0, 400, 300))
	copy(full.Pix, img.Pix)
	c := gfx.NewCanvas(full)
	c.ClipRect(geom.RectXYWH(0, 0, 400, 200))
	p.tr.Paint(c, geom.RectXYWH(0, 0, 400, 200))
	if md, n := maxDiff(full, img, 0); n != 0 {
		t.Errorf("repainting the element region differs: max %d, %d pixels", md, n)
	}
}
