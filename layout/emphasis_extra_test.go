package layout

import (
	"image"
	"testing"

	"browser/gfx"
	"browser/internal/geom"
)

// TestEmphasisTextShadow verifies that text-emphasis marks cast text-shadow
// (matching Blink).
func TestEmphasisTextShadow(t *testing.T) {
	// Text is transparent, mark is transparent, shadow is solid red shifted
	// right by 40px and down by 0px so it lands cleanly in x=[40..120),
	// above the text ascent (y in 0..10).
	src := `<!doctype html><style>body{margin:0;font:20px/40px "DejaVu Sans";background:#fff}</style>` +
		`<div style="color:transparent;text-emphasis:dot transparent;text-shadow:40px 0 0 #ff0000">ab</div>`
	p := layoutHTML(t, src, 200, 60)
	img := image.NewRGBA(image.Rect(0, 0, 200, 60))
	p.tr.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, 200, 60))
	redAbove := 0
	for y := 0; y <= 10; y++ {
		for x := 35; x < 120; x++ {
			c := img.RGBAAt(x, y)
			if c.R > 200 && c.G < 50 && c.B < 50 {
				redAbove++
			}
		}
	}
	if redAbove == 0 {
		t.Errorf("no red text-shadow pixels from emphasis marks above the ascent (y=0..10, x=35..120)")
	}
}

// TestEmphasisSelectionRecolor verifies that emphasis marks using the default
// currentcolor recolor to ::selection color for selected text.
func TestEmphasisSelectionRecolor(t *testing.T) {
	src := `<!doctype html><style>body{margin:0;font:20px/40px "DejaVu Sans";background:#fff}
::selection{background:#ffff00;color:#00aa00}</style>` +
		`<div id=d style="color:#ff0000;text-emphasis:dot">ab</div>`
	p := layoutHTML(t, src, 200, 60)
	txt := p.doc.GetElementByID("d").FirstChild
	p.tr.Selection = &Selection{StartNode: txt, StartOffset: 0, EndNode: txt, EndOffset: 1}
	img := image.NewRGBA(image.Rect(0, 0, 200, 60))
	p.tr.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, 200, 60))
	// Above the ascent (y=0..10): the first character's mark should be green
	// (selected), and the second character's mark should stay red.
	greenAbove, redAbove := 0, 0
	for y := 0; y <= 10; y++ {
		for x := 0; x < 80; x++ {
			c := img.RGBAAt(x, y)
			if c.G > 130 && c.R < 50 && c.B < 50 {
				greenAbove++
			}
			if c.R > 200 && c.G < 50 && c.B < 50 {
				redAbove++
			}
		}
	}
	if greenAbove == 0 {
		t.Errorf("selected emphasis mark was not recolored green (greenAbove=0, redAbove=%d)", redAbove)
	}
	if redAbove == 0 {
		t.Errorf("unselected emphasis mark lost its red color (greenAbove=%d, redAbove=0)", greenAbove)
	}
}
