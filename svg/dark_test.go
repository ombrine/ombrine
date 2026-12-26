package svg

import (
	"image"
	"testing"

	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/style"
)

func TestSVGForcedDarkMode(t *testing.T) {
	renderRect := func(markup string, forcedDark bool) (r, g, b uint8) {
		doc := html.ParseString(markup, html.ParseOptions{})
		res := style.NewResolver(doc)
		res.ForcedDark = forcedDark
		// Trigger root evaluation so Resolver.darkSkip is computed, as in layout.
		_ = res.Style(doc.DocumentElement())
		var svgEl *dom.Node
		doc.Walk(func(n *dom.Node) bool {
			if n.Type == dom.ElementNode && n.LocalName == "svg" {
				svgEl = n
				return false
			}
			return true
		})
		if svgEl == nil {
			t.Fatal("svg element not found")
		}
		img := image.NewRGBA(image.Rect(0, 0, 20, 20))
		c := gfx.NewCanvas(img)
		Render(c, svgEl, res, nil, geom.RectXYWH(0, 0, 20, 20))
		p := px(img, 10, 10)
		return p.R, p.G, p.B
	}

	lightDoc := `<!doctype html><html><body><svg width="20" height="20"><rect width="20" height="20" fill="#101010"/></svg></body></html>`
	// Without forced dark mode, dark fill stays dark.
	r0, g0, b0 := renderRect(lightDoc, false)
	if r0 > 30 || g0 > 30 || b0 > 30 {
		t.Fatalf("light mode fill = (%d,%d,%d), want dark (~16,16,16)", r0, g0, b0)
	}
	// With forced dark mode on a light page, dark SVG fill is remapped light.
	r1, g1, b1 := renderRect(lightDoc, true)
	if r1 < 180 || g1 < 180 || b1 < 180 {
		t.Fatalf("forced dark mode fill = (%d,%d,%d), want light (>=180)", r1, g1, b1)
	}
	// When the page declares dark color-scheme support, forced dark skips it.
	darkDeclared := `<!doctype html><html><head><meta name="color-scheme" content="dark"></head><body><svg width="20" height="20"><rect width="20" height="20" fill="#101010"/></svg></body></html>`
	r2, g2, b2 := renderRect(darkDeclared, true)
	if r2 > 30 || g2 > 30 || b2 > 30 {
		t.Fatalf("dark-declared page fill = (%d,%d,%d), want dark (~16,16,16)", r2, g2, b2)
	}
}
