package canvas

import (
	"image"
	"sync/atomic"
	"testing"

	"golang.org/x/image/font/gofont/gomono"

	"browser/gfx/text"
)

func hasNonZeroAlpha(img *image.RGBA) bool {
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] != 0 {
			return true
		}
	}
	return false
}

// TestWebFontUnloadedDrawsFallbackWithoutLoading verifies Chrome / HTML Canvas 2D
// behavior: drawing or measuring text whose CSS font-family names an unloaded
// web font in its block period draws the visible fallback font and does NOT
// start loading the web font. Once the web font is loaded externally, canvas
// uses it.
func TestWebFontUnloadedDrawsFallbackWithoutLoading(t *testing.T) {
	root := text.NewFontDB()
	root.SetSystemFontDirs(nil)
	doc := root.NewDocumentDB()

	var needCalls atomic.Int32
	wf, err := doc.AddPendingWebFont("CanvasPendingWeb", text.WebFontDescriptor{
		Block: true,
	}, func() {
		needCalls.Add(1)
	})
	if err != nil {
		t.Fatal(err)
	}

	c := NewContext2D(200, 60, doc, Options{})
	c.SetFillStyle("#000")
	c.SetFont(`32px "CanvasPendingWeb", sans-serif`)

	// Unloaded web font: canvas must NOT trigger a load and must draw visible fallback.
	_ = c.MeasureText("Hello")
	c.FillText("Hello", 10, 45)
	if n := needCalls.Load(); n != 0 {
		t.Errorf("canvas triggered %d web font load requests, want 0", n)
	}
	if wf.Status() != text.WebFaceUnloaded {
		t.Errorf("web font status = %v, want unloaded", wf.Status())
	}
	if !hasNonZeroAlpha(c.img) {
		t.Errorf("canvas drew invisible text for unloaded web font (want visible fallback)")
	}

	// Loading web font in block period (started elsewhere, e.g. DOM / FontFace.load()):
	// canvas must STILL draw visible fallback, not invisible text.
	wf.MarkLoading()
	c.ClearRect(0, 0, 200, 60)
	c.FillText("Hello", 10, 45)
	if !hasNonZeroAlpha(c.img) {
		t.Errorf("canvas drew invisible text while web font is in block period (want visible fallback)")
	}
	fallbackWidth := c.MeasureText("iiiiii").Width

	// Once loaded externally (e.g. FontFace.load() completes), canvas picks up
	// the loaded web font (Go Mono has much wider 'i' than Go Regular).
	if err := wf.SetData(gomono.TTF); err != nil {
		t.Fatal(err)
	}
	loadedWidth := c.MeasureText("iiiiii").Width
	if !(loadedWidth > fallbackWidth+5) {
		t.Errorf("after web font loads, canvas measureText width = %.2f, fallback = %.2f (expected loaded monospace face to be used)", loadedWidth, fallbackWidth)
	}
}
