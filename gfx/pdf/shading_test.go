package pdf

import (
	"bytes"
	"image"
	"image/color"
	"math"
	"testing"

	"browser/gfx"
	"browser/internal/geom"
	"browser/pdfread"
	"browser/pdfrender"
)

func renderPDFAndDirect(t *testing.T, wPx, hPx int, draw func(c *gfx.Canvas)) (pdfBytes []byte, pdfImg, refImg *image.RGBA) {
	t.Helper()
	var buf bytes.Buffer
	doc := New(&buf, Options{NoCompress: true})
	p := doc.BeginPage(float64(wPx)*pxToPt, float64(hPx)*pxToPt)
	draw(p.Canvas())
	if err := p.End(); err != nil {
		t.Fatal(err)
	}
	if err := doc.Close(); err != nil {
		t.Fatal(err)
	}
	pdfBytes = buf.Bytes()

	// Reference raster via gfx directly on white background.
	refImg = image.NewRGBA(image.Rect(0, 0, wPx, hPx))
	rc := gfx.NewCanvas(refImg)
	rc.FillRect(geom.RectXYWH(0, 0, float64(wPx), float64(hPx)), gfx.SolidRGBA(255, 255, 255, 255))
	draw(rc)

	// Render PDF back via pdfread + pdfrender at 1 CSS px = 0.75 pt -> scale = 1/0.75.
	rd, err := pdfread.Open(pdfBytes, pdfread.Options{})
	if err != nil {
		t.Fatalf("pdfread.Open: %v", err)
	}
	rr := pdfrender.New(rd, pdfrender.Options{})
	pdfImg, err = rr.RenderPage(0, pdfrender.RenderOptions{Scale: 1 / pxToPt})
	if err != nil {
		t.Fatalf("pdfrender.RenderPage: %v", err)
	}
	return pdfBytes, pdfImg, refImg
}

func meanAbsDiff(a, b *image.RGBA) float64 {
	w := min(a.Rect.Dx(), b.Rect.Dx())
	h := min(a.Rect.Dy(), b.Rect.Dy())
	var sum float64
	n := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			ia := a.PixOffset(a.Rect.Min.X+x, a.Rect.Min.Y+y)
			ib := b.PixOffset(b.Rect.Min.X+x, b.Rect.Min.Y+y)
			for c := 0; c < 3; c++ {
				sum += math.Abs(float64(a.Pix[ia+c]) - float64(b.Pix[ib+c]))
			}
			n += 3
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

func TestRadialShadingRepeatingDistinctCenters(t *testing.T) {
	cases := []struct {
		name   string
		grad   func() *gfx.RadialGradient
		vector bool
	}{
		{
			name: "repeat-distinct-growing",
			grad: func() *gfx.RadialGradient {
				g := gfx.NewRadialGradient(50, 50, 5, 58, 54, 28)
				g.Spread = gfx.SpreadRepeat
				g.AddColorStop(0, color.NRGBA{255, 0, 0, 255})
				g.AddColorStop(0.5, color.NRGBA{0, 255, 0, 255})
				g.AddColorStop(1, color.NRGBA{0, 0, 255, 255})
				return g
			},
			vector: true,
		},
		{
			name: "reflect-distinct-growing",
			grad: func() *gfx.RadialGradient {
				g := gfx.NewRadialGradient(45, 55, 0, 52, 50, 24)
				g.Spread = gfx.SpreadReflect
				g.AddColorStop(0, color.NRGBA{255, 200, 0, 255})
				g.AddColorStop(1, color.NRGBA{20, 40, 220, 255})
				return g
			},
			vector: true,
		},
		{
			name: "repeat-distinct-shrinking",
			grad: func() *gfx.RadialGradient {
				g := gfx.NewRadialGradient(55, 52, 32, 48, 50, 12)
				g.Spread = gfx.SpreadRepeat
				g.AddColorStop(0, color.NRGBA{220, 30, 30, 255})
				g.AddColorStop(1, color.NRGBA{30, 30, 220, 255})
				return g
			},
			vector: true,
		},
		{
			name: "reflect-concentric-shrinking",
			grad: func() *gfx.RadialGradient {
				g := gfx.NewRadialGradient(50, 50, 30, 50, 50, 10)
				g.Spread = gfx.SpreadReflect
				g.AddColorStop(0, color.NRGBA{255, 255, 255, 255})
				g.AddColorStop(1, color.NRGBA{0, 100, 200, 255})
				return g
			},
			vector: true,
		},
		{
			name: "repeat-cone-fallback",
			grad: func() *gfx.RadialGradient {
				// Non-nested circles (dc=40 > |dr|=10): must fall back to raster cleanly.
				g := gfx.NewRadialGradient(20, 50, 10, 60, 50, 20)
				g.Spread = gfx.SpreadRepeat
				g.AddColorStop(0, color.NRGBA{255, 0, 0, 255})
				g.AddColorStop(1, color.NRGBA{0, 0, 255, 255})
				return g
			},
			vector: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pdfBytes, pdfImg, refImg := renderPDFAndDirect(t, 100, 100, func(c *gfx.Canvas) {
				c.FillRect(geom.RectXYWH(0, 0, 100, 100), tc.grad())
			})
			hasShading := bytes.Contains(pdfBytes, []byte("/ShadingType 3"))
			hasImage := bytes.Contains(pdfBytes, []byte("/Subtype/Image"))
			if tc.vector {
				if !hasShading || hasImage {
					t.Errorf("expected vector /ShadingType 3 without raster fallback (hasShading=%v hasImage=%v)", hasShading, hasImage)
				}
			} else {
				if !hasImage {
					t.Errorf("expected raster fallback for non-nested cone gradient")
				}
			}
			// Compare rendered PDF against direct gfx rasterization.
			diff := meanAbsDiff(pdfImg, refImg)
			if diff > 12 {
				t.Errorf("rendered PDF differs from gfx reference: meanAbsDiff=%.2f", diff)
			}
		})
	}
}
