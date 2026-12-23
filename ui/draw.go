package ui

import (
	"image"
	"image/color"
	"math"

	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
)

// painter draws chrome widgets onto a canvas in chrome px (scaled by the
// UI scale factor).
type painter struct {
	c     *gfx.Canvas
	face  text.Face
	bold  text.Face
	size  float64
	scale float64
}

func rgb(r, g, b uint8) gfx.Solid { return gfx.SolidRGBA(r, g, b, 255) }

var (
	colChrome    = rgb(222, 225, 230)
	colToolbar   = rgb(247, 248, 250)
	colTabActive = rgb(247, 248, 250)
	colTabIdle   = rgb(210, 213, 219)
	colBorder    = rgb(190, 193, 198)
	colText      = rgb(32, 33, 36)
	colTextDim   = rgb(95, 99, 104)
	colIcon      = rgb(70, 72, 77)
	colIconOff   = rgb(175, 178, 182)
	colField     = rgb(255, 255, 255)
	colFocus     = rgb(26, 115, 232)
	colSel       = gfx.SolidRGBA(26, 115, 232, 70)
	colHover     = gfx.SolidRGBA(0, 0, 0, 22)
	colProgress  = rgb(26, 115, 232)
)

func (p *painter) rect(r geom.Rect, paint gfx.Paint) { p.c.FillRect(r, paint) }

func roundRect(r geom.Rect, rad float64) *gfx.Path {
	var path gfx.Path
	path.RoundRect(r.Min.X, r.Min.Y, r.W(), r.H(), gfx.UniformRadii(rad))
	return &path
}

func (p *painter) round(r geom.Rect, rad float64, paint gfx.Paint) {
	p.c.Fill(roundRect(r, rad), gfx.NonZero, paint)
}

func (p *painter) strokeRound(r geom.Rect, rad, w float64, paint gfx.Paint) {
	p.c.Stroke(roundRect(r, rad), gfx.StrokeStyle{Width: w}, paint)
}

func (p *painter) measure(s string) float64 {
	if s == "" {
		return 0
	}
	return text.Measure(p.face, p.size, s, text.ShapeOptions{})
}

// maxPaintRunes bounds the text painter.text shapes: more glyphs than
// this never fit in a window, and shaping megabytes of page-controlled
// text would stall the UI goroutine.
const maxPaintRunes = 8192

// text draws s with its baseline at y, clipped to maxW (ellipsis).
func (p *painter) text(s string, x, y, maxW float64, paint gfx.Paint) {
	if s == "" {
		return
	}
	s = clipRunes(s, maxPaintRunes)
	if maxW > 0 && p.measure(s) > maxW {
		r := []rune(s)
		lo, hi := 0, len(r)
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if p.measure(string(r[:mid])+"…") <= maxW {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		s = string(r[:lo]) + "…"
	}
	g := text.Shape(p.face, p.size, s, text.ShapeOptions{})
	text.DrawText(p.c, g, geom.Pt(x, y), paint)
}

func (p *painter) baseline(top, h float64) float64 {
	m := text.MetricsAt(p.face, p.size)
	return top + (h-(m.Ascent+m.Descent))/2 + m.Ascent
}

func (p *painter) line(x0, y0, x1, y1, w float64, paint gfx.Paint) {
	var path gfx.Path
	path.MoveTo(x0, y0)
	path.LineTo(x1, y1)
	p.c.Stroke(&path, gfx.StrokeStyle{Width: w, Cap: gfx.RoundCap, Join: gfx.RoundJoin}, paint)
}

// arrow draws a back (dir=-1) or forward (dir=1) arrow centred at cx,cy.
func (p *painter) arrow(cx, cy float64, dir float64, paint gfx.Paint) {
	var path gfx.Path
	tip := cx + 6*dir
	path.MoveTo(cx-6*dir, cy)
	path.LineTo(tip, cy)
	path.MoveTo(tip-5*dir, cy-5)
	path.LineTo(tip, cy)
	path.LineTo(tip-5*dir, cy+5)
	p.c.Stroke(&path, gfx.StrokeStyle{Width: 1.8, Cap: gfx.RoundCap, Join: gfx.RoundJoin}, paint)
}

func (p *painter) reloadIcon(cx, cy float64, paint gfx.Paint) {
	var path gfx.Path
	path.Arc(cx, cy, 6, -math.Pi*0.35, math.Pi*1.45, false)
	p.c.Stroke(&path, gfx.StrokeStyle{Width: 1.8, Cap: gfx.RoundCap}, paint)
	// arrow head at the start of the arc
	ax, ay := cx+6*math.Cos(-math.Pi*0.35), cy+6*math.Sin(-math.Pi*0.35)
	var head gfx.Path
	head.MoveTo(ax+3.5, ay-0.5)
	head.LineTo(ax-1, ay-3.5)
	head.LineTo(ax-0.5, ay+2.5)
	head.Close()
	p.c.Fill(&head, gfx.NonZero, paint)
}

func (p *painter) cross(cx, cy, r, w float64, paint gfx.Paint) {
	p.line(cx-r, cy-r, cx+r, cy+r, w, paint)
	p.line(cx-r, cy+r, cx+r, cy-r, w, paint)
}

func (p *painter) plus(cx, cy, r, w float64, paint gfx.Paint) {
	p.line(cx-r, cy, cx+r, cy, w, paint)
	p.line(cx, cy-r, cx, cy+r, w, paint)
}

// blit copies src into dst at (x, y), clipped.
func blit(dst *image.RGBA, src *image.RGBA, x, y int) {
	if src == nil {
		return
	}
	r := src.Rect.Add(image.Pt(x-src.Rect.Min.X, y-src.Rect.Min.Y)).Intersect(dst.Rect)
	if r.Empty() {
		return
	}
	for yy := r.Min.Y; yy < r.Max.Y; yy++ {
		so := src.PixOffset(r.Min.X-x+src.Rect.Min.X, yy-y+src.Rect.Min.Y)
		do := dst.PixOffset(r.Min.X, yy)
		copy(dst.Pix[do:do+r.Dx()*4], src.Pix[so:so+r.Dx()*4])
	}
}

func fill(dst *image.RGBA, r image.Rectangle, c color.RGBA) {
	r = r.Intersect(dst.Rect)
	if r.Empty() {
		return
	}
	row := make([]byte, r.Dx()*4)
	for i := 0; i < len(row); i += 4 {
		row[i], row[i+1], row[i+2], row[i+3] = c.R, c.G, c.B, c.A
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		o := dst.PixOffset(r.Min.X, y)
		copy(dst.Pix[o:o+len(row)], row)
	}
}

// star draws a five-pointed star of outer radius r centred at cx,cy,
// filled or outlined.
func (p *painter) star(cx, cy, r float64, filled bool, paint gfx.Paint) {
	var path gfx.Path
	for i := 0; i < 10; i++ {
		rad := r
		if i%2 == 1 {
			rad = r * 0.45
		}
		a := -math.Pi/2 + float64(i)*math.Pi/5
		x, y := cx+rad*math.Cos(a), cy+rad*math.Sin(a)
		if i == 0 {
			path.MoveTo(x, y)
		} else {
			path.LineTo(x, y)
		}
	}
	path.Close()
	if filled {
		p.c.Fill(&path, gfx.NonZero, paint)
		return
	}
	p.c.Stroke(&path, gfx.StrokeStyle{Width: 1.4, Join: gfx.RoundJoin}, paint)
}
