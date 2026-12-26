package gfx

import (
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
