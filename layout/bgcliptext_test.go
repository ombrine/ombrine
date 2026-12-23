package layout

import (
	"image"
	"testing"

	"browser/gfx"
	"browser/internal/geom"
)

// colorBounds returns the bounding box of the pixels of img close to c.
func colorBounds(img *image.RGBA, c [3]uint8) image.Rectangle {
	var r image.Rectangle
	b := img.Bounds()
	near := func(a, b uint8) bool { return int(a)-int(b) < 8 && int(b)-int(a) < 8 }
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			i := img.PixOffset(x, y)
			if near(img.Pix[i], c[0]) && near(img.Pix[i+1], c[1]) && near(img.Pix[i+2], c[2]) && img.Pix[i+3] > 200 {
				r = r.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return r
}

// background-clip: text paints the background only through the glyphs of
// the box's text, its descendants' text and ::before/::after content.
func TestBackgroundClipText(t *testing.T) {
	const css = `<!doctype html><style>html,body{margin:0}body{font:40px/80px "DejaVu Sans",sans-serif;background:#fff}
.t{position:absolute;padding:0 20px;-webkit-background-clip:text;background-clip:text;color:transparent}
#a{left:20px;top:20px;background-color:#c00000}
#a::before{content:"."}
#b{left:20px;top:140px;background-image:linear-gradient(#00c000,#00c000)}
#c{left:300px;top:20px;width:200px;height:80px;background-color:#0000c0}
#d{left:300px;top:140px;color:#000;-webkit-text-fill-color:transparent;background-image:linear-gradient(#c0c000,#c0c000)}
#e{left:20px;top:260px;background-image:linear-gradient(#00c0c0,#00c0c0),linear-gradient(#c000c0,#c000c0);background-clip:text,border-box}
</style><body><span class=t id=a></span><div class=t id=b>.</div><div class=t id=c></div>
<div class=t id=d><span>M</span></div><div class=t id=e>.</div>`
	p := layoutHTML(t, css, 800, 400)
	img := boxPaintPage(p, 800, 400)

	small := func(name string, r, box image.Rectangle) {
		t.Helper()
		if r.Empty() {
			t.Errorf("%s: background not painted at all", name)
			return
		}
		if !r.In(box) || r.Dx() > box.Dx()/2 || r.Dy() > box.Dy()/2 {
			t.Errorf("%s: painted %v, want only the glyph inside %v", name, r, box)
		}
	}
	// inline box whose only text is its ::before content
	small("::before", colorBounds(img, [3]uint8{0xc0, 0, 0}), image.Rect(20, 20, 72, 100))
	// block with a text child
	small("block", colorBounds(img, [3]uint8{0, 0xc0, 0}), image.Rect(20, 140, 72, 220))
	// no text: nothing painted
	if r := colorBounds(img, [3]uint8{0, 0, 0xc0}); !r.Empty() {
		t.Errorf("box without text painted its background at %v", r)
	}
	// descendant text, -webkit-text-fill-color: transparent over a
	// visible color: the gradient shows, the black fill does not
	small("descendant", colorBounds(img, [3]uint8{0xc0, 0xc0, 0}), image.Rect(300, 140, 400, 220))
	if r := colorBounds(img, [3]uint8{0, 0, 0}); !r.Empty() {
		t.Errorf("-webkit-text-fill-color: transparent text was filled at %v", r)
	}
	// mixed layers: the text-clipped top layer is on the glyph only, the
	// border-box bottom layer fills the box
	small("mixed", colorBounds(img, [3]uint8{0, 0xc0, 0xc0}), image.Rect(20, 260, 72, 340))
	if r := colorBounds(img, [3]uint8{0xc0, 0, 0xc0}); r != image.Rect(20, 260, 72, 340) {
		t.Errorf("border-box layer under a text layer painted %v, want %v", r, image.Rect(20, 260, 72, 340))
	}

	// band painting (translated canvas, partial dirty rect) and DPR 2
	// give the same glyph mask
	want := colorBounds(img, [3]uint8{0, 0xc0, 0})
	band := image.NewRGBA(image.Rect(0, 0, 800, 100))
	c := gfx.NewCanvas(band)
	c.SetTransform(geom.Translate(0, -130))
	p.tr.Paint(c, geom.RectXYWH(0, 130, 800, 100))
	if got := colorBounds(band, [3]uint8{0, 0xc0, 0}).Add(image.Pt(0, 130)); got != want {
		t.Errorf("band paint: glyph mask %v, want %v", got, want)
	}
	hi := image.NewRGBA(image.Rect(0, 0, 1600, 800))
	c = gfx.NewCanvas(hi)
	c.SetTransform(geom.Scale(2, 2))
	p.tr.Paint(c, geom.RectXYWH(0, 0, 800, 400))
	got := colorBounds(hi, [3]uint8{0, 0xc0, 0})
	if got.Empty() || got.Dx() > 2*want.Dx()+4 || got.Min.X < 2*want.Min.X-4 || got.Min.Y < 2*want.Min.Y-4 {
		t.Errorf("DPR 2: glyph mask %v, want about 2x %v", got, want)
	}
}
