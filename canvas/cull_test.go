package canvas

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestStrokeHugeFontBounded is a lab fuzz finding: "1e7pc" (1.6e8 px) text
// squeezed by maxWidth flattened every glyph curve into thousands of
// segments although only a few pixels are visible (500 glyphs: 20s, 17 GB).
func TestStrokeHugeFontBounded(t *testing.T) {
	c := NewContext2D(64, 64, fonts(), DefaultOptions())
	c.SetFont("1e7pc A")
	c.SetLineWidth(3)
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	start := time.Now()
	c.StrokeText(strings.Repeat("&@Bg", 125), 5, 60, 50)
	d := time.Since(start)
	runtime.ReadMemStats(&m1)
	if a := m1.TotalAlloc - m0.TotalAlloc; a > 256<<20 || d > 5*time.Second {
		t.Fatalf("stroking huge text: %v, %d MiB allocated", d, a>>20)
	}
}

// TestStrokeCullMatchesUnculled checks that culling off-screen curves does
// not change the visible pixels of a large stroked curve.
func TestStrokeCullMatchesUnculled(t *testing.T) {
	draw := func(dash bool) *Context2D {
		c := NewContext2D(64, 64, fonts(), DefaultOptions())
		c.SetLineWidth(7)
		if dash {
			c.SetLineDash([]float64{1e9, 1}) // dashed: never culled, one long dash
		}
		c.BeginPath()
		// through the canvas centre at t=0.5, far outside elsewhere
		c.MoveTo(-19968, -19968)
		c.BezierCurveTo(-4968, 9032, 5032, -8968, 20032, 20032)
		c.QuadraticCurveTo(32, -30000, -19968, -19968)
		c.ClosePath()
		c.Stroke()
		return c
	}
	a, b := draw(false), draw(true)
	ia, ib := a.Bitmap(), b.Bitmap()
	diff, painted := 0, 0
	for i := range ia.Pix {
		if i%4 == 3 && ia.Pix[i] != 0 {
			painted++
		}
		d := int(ia.Pix[i]) - int(ib.Pix[i])
		if d > 2 || d < -2 {
			diff++
		}
	}
	if painted == 0 || painted == len(ia.Pix)/4 {
		t.Fatalf("test curve paints %d of %d pixels: not a useful comparison", painted, len(ia.Pix)/4)
	}
	if diff > 0 {
		t.Fatalf("culled stroke differs from unculled in %d channels", diff)
	}
}
