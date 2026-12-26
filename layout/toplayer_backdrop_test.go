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

// TestTopLayerBackdropDecorationsAndEffects verifies that ::backdrop paints
// borders, box-shadow, padding/background-clip, opacity, filter and
// backdrop-filter.
func TestTopLayerBackdropDecorationsAndEffects(t *testing.T) {
	render := func(t *testing.T, cssRules string) *image.RGBA {
		t.Helper()
		src := `<!doctype html><style>body{margin:0;background:#fff}` + cssRules + `</style>` +
			`<div style="position:fixed;inset:0;background:#ff00ff"></div>` +
			`<dialog id=d style="width:40px;height:40px;padding:0;border:0;background:#000"></dialog>`
		doc := html.ParseString(src, html.ParseOptions{})
		d := doc.GetElementByID("d")
		d.SetAttribute("open", "")
		d.SetModal(true)
		tr := Layout(doc, style.NewResolver(doc), resource.Null{}, Viewport{W: 200, H: 150, DPR: 1})
		if tr.err != nil {
			t.Fatal(tr.err)
		}
		img := image.NewRGBA(image.Rect(0, 0, 200, 150))
		tr.Paint(gfx.NewCanvas(img), geom.RectXYWH(0, 0, 200, 150))
		return img
	}

	t.Run("border", func(t *testing.T) {
		img := render(t, `dialog::backdrop{border:10px solid #ff0000;background:#0000ff}`)
		c := img.RGBAAt(5, 5)
		if c.R < 240 || c.G > 10 || c.B > 10 {
			t.Errorf("border pixel (5,5) = %v, want red", c)
		}
		c2 := img.RGBAAt(25, 25)
		if c2.R > 10 || c2.G > 10 || c2.B < 240 {
			t.Errorf("inner pixel (25,25) = %v, want blue", c2)
		}
	})

	t.Run("padding_background_clip", func(t *testing.T) {
		img := render(t, `dialog::backdrop{padding:20px;background:#00ff00;background-clip:content-box}`)
		// (5,5) is inside padding, so background-clip:content-box leaves magenta behind
		c := img.RGBAAt(5, 5)
		if c.R < 240 || c.G > 10 || c.B < 240 {
			t.Errorf("padding pixel (5,5) = %v, want magenta behind", c)
		}
		c2 := img.RGBAAt(30, 30)
		if c2.R > 10 || c2.G < 240 || c2.B > 10 {
			t.Errorf("content pixel (30,30) = %v, want green", c2)
		}
	})

	t.Run("box_shadow", func(t *testing.T) {
		img := render(t, `dialog::backdrop{background:transparent;box-shadow:inset 0 0 0 15px #00ff00}`)
		c := img.RGBAAt(5, 5)
		if c.R > 10 || c.G < 240 || c.B > 10 {
			t.Errorf("inset box-shadow pixel (5,5) = %v, want green", c)
		}
		c2 := img.RGBAAt(30, 30)
		if c2.R < 240 || c2.G > 10 || c2.B < 240 {
			t.Errorf("inner pixel (30,30) = %v, want magenta behind", c2)
		}
	})

	t.Run("opacity", func(t *testing.T) {
		img := render(t, `dialog::backdrop{background:#0000ff;opacity:0.5}`)
		// 50% blue over magenta (#ff00ff) -> (~128, 0, 255)
		c := img.RGBAAt(10, 10)
		if c.R < 100 || c.R > 155 || c.G > 10 || c.B < 240 {
			t.Errorf("opacity pixel (10,10) = %v, want ~50%% blue over magenta", c)
		}
	})

	t.Run("filter", func(t *testing.T) {
		img := render(t, `dialog::backdrop{background:#000000;filter:invert(1)}`)
		c := img.RGBAAt(10, 10)
		if c.R < 240 || c.G < 240 || c.B < 240 {
			t.Errorf("filter invert(1) pixel (10,10) = %v, want white", c)
		}
	})

	t.Run("backdrop_filter", func(t *testing.T) {
		img := render(t, `dialog::backdrop{background:transparent;backdrop-filter:grayscale(1)}`)
		// grayscale of magenta (#ff00ff) has equal R,G,B (not magenta)
		c := img.RGBAAt(10, 10)
		if c.R != c.G || c.G != c.B {
			t.Errorf("backdrop-filter grayscale pixel (10,10) = %v, want gray (R==G==B)", c)
		}
	})
}
