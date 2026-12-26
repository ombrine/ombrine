package gfx

import (
	"image"
	"image/color"
	"math"
	"testing"

	"browser/internal/geom"
)

// TestGradientHardStopsExact verifies that hard stops (equal-offset transitions)
// and narrow bands are not shifted or lost due to 1024-entry LUT quantization.
func TestGradientHardStopsExact(t *testing.T) {
	// 1. Hard stop at t = 1/3 on a 1200 px wide linear gradient: exact cut at x = 400.
	// With a 1024-entry LUT, lut[341] (t=1/3) is red and pixel x=400 (t=400.5/1200=0.33375)
	// rounds to index 341 (red instead of blue).
	c, img := newCanvas(1200, 4)
	g := NewLinearGradient(0, 0, 1200, 0)
	g.AddColorStop(0, color.NRGBA{255, 0, 0, 255})
	g.AddColorStop(1.0/3.0, color.NRGBA{255, 0, 0, 255})
	g.AddColorStop(1.0/3.0, color.NRGBA{0, 0, 255, 255})
	g.AddColorStop(1, color.NRGBA{0, 0, 255, 255})
	c.FillRect(geom.RectXYWH(0, 0, 1200, 4), g)

	left := img.RGBAAt(399, 2)
	right := img.RGBAAt(400, 2)
	if left != (color.RGBA{255, 0, 0, 255}) {
		t.Errorf("x=399 (t<1/3): got %v, want red", left)
	}
	if right != (color.RGBA{0, 0, 255, 255}) {
		t.Errorf("x=400 (t>1/3): got %v, want blue (LUT quantization shifted hard stop)", right)
	}

	// 2. Narrow 1px white divider in a 2000px gradient (width 0.0005 < 1/1024):
	// pixel x=1000 has center 1000.5 -> t=0.50025 inside [0.5000, 0.5005].
	c2, img2 := newCanvas(2000, 2)
	g2 := NewLinearGradient(0, 0, 2000, 0)
	g2.AddColorStop(0, color.NRGBA{0, 0, 0, 255})
	g2.AddColorStop(0.5000, color.NRGBA{0, 0, 0, 255})
	g2.AddColorStop(0.5000, color.NRGBA{255, 255, 255, 255})
	g2.AddColorStop(0.5005, color.NRGBA{255, 255, 255, 255})
	g2.AddColorStop(0.5005, color.NRGBA{0, 0, 0, 255})
	g2.AddColorStop(1, color.NRGBA{0, 0, 0, 255})
	c2.FillRect(geom.RectXYWH(0, 0, 2000, 2), g2)

	if got := img2.RGBAAt(999, 1); got != (color.RGBA{0, 0, 0, 255}) {
		t.Errorf("x=999: got %v, want black", got)
	}
	if got := img2.RGBAAt(1000, 1); got != (color.RGBA{255, 255, 255, 255}) {
		t.Errorf("x=1000 (narrow 1px band): got %v, want white", got)
	}
	if got := img2.RGBAAt(1001, 1); got != (color.RGBA{0, 0, 0, 255}) {
		t.Errorf("x=1001: got %v, want black", got)
	}

	// 3. Hard-stop conic gradient at t = 1/3.
	c3, img3 := newCanvas(400, 400)
	cg := NewConicGradient(0, 200, 200)
	cg.AddColorStop(0, color.NRGBA{255, 0, 0, 255})
	cg.AddColorStop(1.0/3.0, color.NRGBA{255, 0, 0, 255})
	cg.AddColorStop(1.0/3.0, color.NRGBA{0, 255, 0, 255})
	cg.AddColorStop(1, color.NRGBA{0, 255, 0, 255})
	c3.FillRect(geom.RectXYWH(0, 0, 400, 400), cg)

	// Angle just past 2π/3 (t = 1/3 + 0.0004) at radius 180.
	ang := (1.0/3.0 + 0.0004) * 2 * math.Pi
	px := int(math.Floor(200 + 180*math.Cos(ang)))
	py := int(math.Floor(200 + 180*math.Sin(ang)))
	if got := img3.RGBAAt(px, py); got != (color.RGBA{0, 255, 0, 255}) {
		t.Errorf("conic just past 1/3 at (%d,%d): got %v, want green", px, py, got)
	}

	// 4. Hard-stop gradient with >64 stops (40 stripes = 80 stops) stays exact via binary search.
	c4, img4 := newCanvas(1200, 2)
	g4 := NewLinearGradient(0, 0, 1200, 0)
	const stripes = 40
	for i := 0; i < stripes; i++ {
		t0 := float64(i) / stripes
		t1 := float64(i+1) / stripes
		col := color.NRGBA{255, 0, 0, 255}
		if i%2 == 1 {
			col = color.NRGBA{0, 0, 255, 255}
		}
		g4.AddColorStop(t0, col)
		g4.AddColorStop(t1, col)
	}
	c4.FillRect(geom.RectXYWH(0, 0, 1200, 2), g4)
	for i := 0; i < stripes; i++ {
		want := color.RGBA{255, 0, 0, 255}
		if i%2 == 1 {
			want = color.RGBA{0, 0, 255, 255}
		}
		// Check pixels just inside the left and right edges of every stripe (width 30px).
		xL := i*30 + 0
		xR := (i+1)*30 - 1
		if got := img4.RGBAAt(xL, 1); got != want {
			t.Errorf("stripe %d left edge x=%d: got %v, want %v", i, xL, got, want)
		}
		if got := img4.RGBAAt(xR, 1); got != want {
			t.Errorf("stripe %d right edge x=%d: got %v, want %v", i, xR, got, want)
		}
	}
}

// TestParallelShadowMatchesDirect verifies pixel-exact parity between parallel
// striped painting and direct painting for shadows crossing many stripes,
// including large blurs (downsampled path), layers, offsets, and unbounded ops.
func TestParallelShadowMatchesDirect(t *testing.T) {
	oldMin := minParallelCost
	minParallelCost = 1
	defer func() { minParallelCost = oldMin }()

	cases := []struct {
		name string
		draw func(c *Canvas)
	}{
		{
			name: "multi-stripe-exact-blur",
			draw: func(c *Canvas) {
				c.FillRect(geom.RectXYWH(0, 0, 256, 256), color.NRGBA{240, 240, 240, 255})
				c.SetShadow(Shadow{OffsetX: 6, OffsetY: 8, Blur: 24, Color: color.NRGBA{20, 40, 80, 160}})
				p := &Path{}
				p.RoundRect(40, 30, 160, 180, UniformRadii(16))
				c.Fill(p, NonZero, color.NRGBA{255, 120, 40, 220})
			},
		},
		{
			name: "large-downsampled-blur",
			draw: func(c *Canvas) {
				c.FillRect(geom.RectXYWH(0, 0, 256, 256), color.NRGBA{255, 255, 255, 255})
				c.SetShadow(Shadow{OffsetX: -10, OffsetY: 12, Blur: 120, Color: color.NRGBA{0, 0, 0, 180}})
				c.FillRect(geom.RectXYWH(60, 50, 120, 120), color.NRGBA{0, 128, 255, 255})
			},
		},
		{
			name: "shadow-with-clip-and-alpha",
			draw: func(c *Canvas) {
				p := &Path{}
				p.Circle(128, 128, 100)
				c.ClipPath(p, NonZero)
				c.SetGlobalAlpha(0.7)
				c.SetShadow(Shadow{OffsetX: 4, OffsetY: 4, Blur: 16, Color: color.NRGBA{100, 0, 100, 200}})
				c.FillRect(geom.RectXYWH(50, 50, 150, 150), color.NRGBA{200, 200, 0, 255})
			},
		},
		{
			name: "shadow-unbounded-op",
			draw: func(c *Canvas) {
				c.FillRect(geom.RectXYWH(0, 0, 256, 256), color.NRGBA{20, 100, 200, 255})
				c.SetCompositeOp(SourceIn)
				c.SetShadow(Shadow{OffsetX: 5, OffsetY: 5, Blur: 12, Color: color.NRGBA{255, 0, 0, 200}})
				c.FillRect(geom.RectXYWH(60, 60, 120, 120), color.NRGBA{0, 255, 0, 200})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			directImg := image.NewRGBA(image.Rect(0, 0, 256, 256))
			cd := NewCanvas(directImg)
			tc.draw(cd)

			parImg := image.NewRGBA(image.Rect(0, 0, 256, 256))
			cp := NewCanvas(parImg)
			cp.BeginParallel(8)
			tc.draw(cp)
			cp.Flush()

			if cp.lastShadowSharedOps != 1 {
				t.Errorf("expected 1 shared multi-stripe shadow op, got %d", cp.lastShadowSharedOps)
			}

			for i := range directImg.Pix {
				if directImg.Pix[i] != parImg.Pix[i] {
					x := (i / 4) % 256
					y := (i / 4) / 256
					t.Fatalf("mismatch at (%d,%d): direct=%v parallel=%v", x, y, directImg.RGBAAt(x, y), parImg.RGBAAt(x, y))
				}
			}
		})
	}
}

// TestParallelShadowBudgetBounded verifies that many large shadowed ops in one
// recording never retain more than maxSharedShadowBytes simultaneously, fall
// back to per-stripe rendering for excess ops, and match direct painting
// bit-for-bit.
func TestParallelShadowBudgetBounded(t *testing.T) {
	oldMin := minParallelCost
	minParallelCost = 1
	defer func() { minParallelCost = oldMin }()

	oldCap := maxSharedShadowBytes
	maxSharedShadowBytes = 256 << 10 // 256 KiB cap for a fast, strict test
	defer func() { maxSharedShadowBytes = oldCap }()

	drawMany := func(c *Canvas) {
		c.FillRect(geom.RectXYWH(0, 0, 256, 256), color.NRGBA{250, 250, 250, 255})
		// 24 multi-stripe shadowed ops (~30-45 KiB each -> >800 KiB total > 256 KiB cap).
		for i := 0; i < 24; i++ {
			c.SetShadow(Shadow{OffsetX: float64(i%5 - 2), OffsetY: float64(i%3 + 1), Blur: 16, Color: color.NRGBA{0, 0, 0, 40}})
			c.FillRect(geom.RectXYWH(float64(20+i*4), 24, 140, 180), color.NRGBA{uint8(40 + i*8), 100, 200, 80})
		}
	}

	directImg := image.NewRGBA(image.Rect(0, 0, 256, 256))
	drawMany(NewCanvas(directImg))

	parImg := image.NewRGBA(image.Rect(0, 0, 256, 256))
	cp := NewCanvas(parImg)
	cp.BeginParallel(8)
	drawMany(cp)
	cp.Flush()

	if cp.lastShadowSharedBytes <= 0 {
		t.Errorf("expected some shadows to share within budget, got %d bytes", cp.lastShadowSharedBytes)
	}
	if cp.lastShadowSharedBytes > maxSharedShadowBytes {
		t.Errorf("retained shared shadow bytes %d exceeded cap %d", cp.lastShadowSharedBytes, maxSharedShadowBytes)
	}
	if cp.lastShadowSharedOps >= 24 {
		t.Errorf("expected budget cap to force fallback on excess ops, shared %d/24", cp.lastShadowSharedOps)
	}
	for i := range directImg.Pix {
		if directImg.Pix[i] != parImg.Pix[i] {
			x := (i / 4) % 256
			y := (i / 4) / 256
			t.Fatalf("mismatch at (%d,%d): direct=%v parallel=%v", x, y, directImg.RGBAAt(x, y), parImg.RGBAAt(x, y))
		}
	}
}
