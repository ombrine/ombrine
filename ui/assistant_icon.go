package ui

import (
	"math"

	"browser/gfx"
)

// The assistant's glyph: a rounded speech bubble (outline, its tail at
// the lower left) holding a small fin, after the copper fin of the
// product logo. Monochrome, in the colour it is given (toolbar icon
// tokens). It is drawn on whole chrome pixels so that the outer edges
// stay crisp at 1x and 2x; size is the glyph's box (16 or 20 px).
func paintAssistGlyph(p *painter, cx, cy, size float64, col gfx.Paint) {
	u := size / 16
	cx, cy = math.Round(cx), math.Round(cy)
	snap := func(v float64) float64 { return math.Round(v*u*2) / 2 } // half pixels
	whole := func(v float64) float64 { return math.Round(v * u) }

	// bubble body: x0..x1, y0..y1, corner radius rad, outline width t
	x0, x1 := cx-whole(8), cx+whole(8)
	y0, y1 := cy-whole(7), cy+whole(4)
	rad := snap(4)
	t := math.Max(1.5, snap(1.5))
	// tail: its base on the bottom edge, its tip below and to the left
	tb0, tb1 := x0+whole(3), x0+whole(7)
	tipX, tipY := x0+whole(2), cy+whole(7.5)

	var g gfx.Path
	g.MoveTo(x0+rad, y0)
	g.LineTo(x1-rad, y0)
	g.ArcTo(x1, y0, x1, y0+rad, rad)
	g.LineTo(x1, y1-rad)
	g.ArcTo(x1, y1, x1-rad, y1, rad)
	g.LineTo(tb1, y1)
	g.LineTo(tipX, tipY)
	g.LineTo(tb0, y1)
	g.LineTo(x0+rad, y1)
	g.ArcTo(x0, y1, x0, y1-rad, rad)
	g.LineTo(x0, y0+rad)
	g.ArcTo(x0, y0, x0+rad, y0, rad)
	g.Close()
	// the inside (even-odd: a hole)
	ir := rad - t
	g.MoveTo(x0+t+ir, y0+t)
	g.LineTo(x1-t-ir, y0+t)
	g.ArcTo(x1-t, y0+t, x1-t, y0+t+ir, ir)
	g.LineTo(x1-t, y1-t-ir)
	g.ArcTo(x1-t, y1-t, x1-t-ir, y1-t, ir)
	g.LineTo(x0+t+ir, y1-t)
	g.ArcTo(x0+t, y1-t, x0+t, y1-t-ir, ir)
	g.LineTo(x0+t, y0+t+ir)
	g.ArcTo(x0+t, y0+t, x0+t+ir, y0+t, ir)
	g.Close()
	p.c.Fill(&g, gfx.EvenOdd, col)

	// the fin: a leaf rising to the right, its lower side fuller
	ax, ay := cx-4*u, cy+0.5*u
	bx, by := cx+4*u, cy-3.5*u
	mx, my := (ax+bx)/2, (ay+by)/2
	dx, dy := bx-ax, by-ay
	l := math.Hypot(dx, dy)
	nx, ny := -dy/l, dx/l // perpendicular, pointing down and right
	var f gfx.Path
	f.MoveTo(ax, ay)
	f.QuadTo(mx+5*u*nx, my+5*u*ny, bx, by)
	f.QuadTo(mx-1.4*u*nx, my-1.4*u*ny, ax, ay)
	f.Close()
	p.c.Fill(&f, gfx.NonZero, col)
}
