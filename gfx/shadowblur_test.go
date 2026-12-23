package gfx

import (
	"image"
	"image/color"
	"runtime"
	"testing"

	"browser/internal/geom"
)

// shadowScene fills a few text-like bars with a canvas shadow.
func shadowScene(c *Canvas, blur float64) {
	c.SetShadow(Shadow{OffsetX: 7, OffsetY: -5, Blur: blur, Color: color.NRGBA{200, 20, 20, 180}})
	for i := 0; i < 4; i++ {
		c.FillRect(geom.RectXYWH(30+float64(i)*41, 100+float64(i)*23, 37, 14), color.NRGBA{0, 0, 0, 255})
	}
}

func maxDiff(a, b *image.RGBA) int {
	worst := 0
	for i := range a.Pix {
		worst = max(worst, int(a.Pix[i])-int(b.Pix[i]), int(b.Pix[i])-int(a.Pix[i]))
	}
	return worst
}

// TestShadowClipIndependent: a shadow is computed for the clip box only,
// and raster stripes (each with its own clip box) give the pixels of
// direct painting, at full and at reduced resolution.
func TestShadowClipIndependent(t *testing.T) {
	old := minParallelCost
	minParallelCost = 0
	defer func() { minParallelCost = old }()
	for _, blur := range []float64{0, 3, 40, 150, 1000} {
		a := image.NewRGBA(image.Rect(0, 0, 300, 260))
		b := image.NewRGBA(a.Rect)
		shadowScene(NewCanvas(a), blur)
		cb := NewCanvas(b)
		cb.BeginParallel(7)
		shadowScene(cb, blur)
		cb.Flush()
		if d := maxDiff(a, b); d != 0 {
			t.Fatalf("blur %v: stripes differ from direct painting by %d", blur, d)
		}
		// painting through a small clip gives the same pixels there
		cc := image.NewRGBA(a.Rect)
		c := NewCanvas(cc)
		c.ClipRect(geom.RectXYWH(60, 90, 50, 40))
		shadowScene(c, blur)
		for y := 90; y < 130; y++ {
			for x := 60; x < 110; x++ {
				if a.RGBAAt(x, y) != cc.RGBAAt(x, y) {
					t.Fatalf("blur %v: pixel (%d,%d) through a clip %v, without %v", blur, x, y, cc.RGBAAt(x, y), a.RGBAAt(x, y))
				}
			}
		}
	}
}

// TestShadowLowResolution compares downsampled large blurs with the full
// resolution blur.
func TestShadowLowResolution(t *testing.T) {
	old := shadowExactSigma
	defer func() { shadowExactSigma = old }()
	for _, blur := range []float64{70, 200, 600} {
		a := image.NewRGBA(image.Rect(0, 0, 400, 300))
		b := image.NewRGBA(a.Rect)
		shadowExactSigma = 1e9
		shadowScene(NewCanvas(a), blur)
		shadowExactSigma = old
		shadowScene(NewCanvas(b), blur)
		d := maxDiff(a, b)
		t.Logf("blur %v: downsampled shadow differs by up to %d", blur, d)
		if d > 4 {
			t.Fatalf("blur %v: downsampled shadow differs by %d", blur, d)
		}
	}
}

// TestShadowLargeBlurMemory: a line of text with a 1000 px text-shadow
// used to allocate the run grown by 1500 px on every side, in four
// buffers (~150 MiB), and again in every raster stripe.
func TestShadowLargeBlurMemory(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 800, 600))
	c := NewCanvas(img)
	c.SetShadow(Shadow{Blur: MaxShadowBlur, Color: color.NRGBA{255, 0, 0, 255}})
	var ms runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms)
	before := ms.TotalAlloc
	c.FillRect(geom.RectXYWH(0, 0, 790, 24), color.NRGBA{0, 0, 0, 255})
	runtime.ReadMemStats(&ms)
	if n := ms.TotalAlloc - before; n > 24<<20 {
		t.Fatalf("one shadowed fill allocated %d MiB", n>>20)
	}
	if img.RGBAAt(400, 200).A == 0 {
		t.Fatal("no shadow 180 px below the bar")
	}
}
