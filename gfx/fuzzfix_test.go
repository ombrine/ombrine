package gfx

import (
	"image"
	"image/color"
	"runtime"
	"testing"
)

// Regression (lab fuzz campaign): many long dashed subpaths with tiny
// dashes produced millions of dash pieces (300+ MB) in one stroke. The
// whole path now shares a dash budget.
func TestDashBudgetAcrossSubpaths(t *testing.T) {
	p := &Path{}
	for i := 0; i < 50; i++ {
		y := float64(i)
		p.MoveTo(0, y)
		p.LineTo(1e5, y)
	}
	out := StrokeToPath(p, StrokeStyle{Width: 1, Dash: []float64{0.2, 0.2}}, 0)
	if n := len(out.Points()); n > 4*maxDashPieces*8 {
		t.Fatalf("dashed stroke produced %d points", n)
	}
}

// Regression (lab fuzz campaign): a shape far outside the canvas whose
// shadow offset brings the shadow back into view made paintWithShadow
// allocate the bounding box of clip and shadow source (gigabytes).
func TestShadowHugeOffsetBounded(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 50, 50))
	c := NewCanvas(img)
	c.SetShadow(Shadow{OffsetX: -1e6, OffsetY: -1e6, Blur: 4, Color: color.NRGBA{255, 0, 0, 255}})
	p := &Path{}
	p.Rect(1e6, 1e6, 20, 20) // shadow lands on (0,0)-(20,20)
	p.Rect(30, 30, 5, 5)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	c.Fill(p, NonZero, color.NRGBA{0, 0, 255, 255})
	runtime.ReadMemStats(&after)
	if d := after.TotalAlloc - before.TotalAlloc; d > 16<<20 {
		t.Fatalf("shadow fill allocated %d MiB", d>>20)
	}
	if got := img.RGBAAt(10, 10); got.R == 0 {
		t.Errorf("shadow not drawn at (10,10): %v", got)
	}
	if got := img.RGBAAt(32, 32); got.B == 0 {
		t.Errorf("shape not drawn at (32,32): %v", got)
	}
}
