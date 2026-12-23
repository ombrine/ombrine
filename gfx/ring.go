package gfx

import (
	"image"
	"math"

	"browser/internal/geom"
)

// FillRing fills the area between an outer and an inner rounded rectangle
// (a solid CSS border): what Fill of both round rects with EvenOdd paints
// when inner lies inside outer. Under an axis-aligned transform the
// straight parts of the ring are covered analytically and only the four
// corner boxes go through the path rasterizer, instead of sweeping the
// whole box area. Coverage then matches Fill's within one level of
// antialiasing (rounding of the exact area).
func (c *Canvas) FillRing(outer geom.Rect, ro CornerRadii, inner geom.Rect, ri CornerRadii, paint Paint) {
	if c.vec != nil {
		c.vecRing(outer, ro, inner, ri, paint)
		return
	}
	if c.rec != nil {
		b, ok := c.devBox(canonRect(outer), 1)
		pt := c.recPaint(paint)
		c.recDraw(func(c *Canvas) { c.FillRing(outer, ro, inner, ri, pt) }, b, !ok, paintBytes(paint))
		return
	}
	if outer.Empty() {
		return
	}
	// the canvas' scratch path: coverage and Fill are done with it when
	// they return (the recording case returned above)
	path := &c.rpath
	path.Reset()
	addRingPath(path, outer, ro, inner, ri)
	cv, ok := c.ringCoverage(path, outer, ro, inner, ri)
	if !ok {
		c.Fill(path, EvenOdd, paint)
		return
	}
	c.paint(cv, paint)
}

func ringPath(outer geom.Rect, ro CornerRadii, inner geom.Rect, ri CornerRadii) *Path {
	p := NewPath()
	addRingPath(p, outer, ro, inner, ri)
	return p
}

func addRingPath(p *Path, outer geom.Rect, ro CornerRadii, inner geom.Rect, ri CornerRadii) {
	addRoundRect(p, outer, ro)
	if !inner.Empty() {
		addRoundRect(p, inner, ri)
	}
}

func addRoundRect(p *Path, r geom.Rect, radii CornerRadii) {
	if radii.IsZero() {
		p.Rect(r.Min.X, r.Min.Y, r.W(), r.H())
	} else {
		p.RoundRect(r.Min.X, r.Min.Y, r.W(), r.H(), radii)
	}
}

// ringPiece is an integer device rectangle of a ring and how its coverage
// is produced: by the rasterizer (corner) or analytically along y (top
// and bottom straight edges) or x (left and right).
type ringPiece struct {
	r    image.Rectangle
	kind uint8 // 0 corner, 1 y band, 2 x band
	a, b float64
}

const (
	ringCorner = iota
	ringYBand
	ringXBand
)

// ringCoverage returns the coverage of path (the ring of outer/ro and
// inner/ri) split into corner boxes and straight bands. ok is false when
// the split does not apply (non axis-aligned transform, a ring too small
// for straight parts, non-finite or huge geometry).
func (c *Canvas) ringCoverage(path *Path, outer geom.Rect, ro CornerRadii, inner geom.Rect, ri CornerRadii) (coverage, bool) {
	m := c.st.ctm
	if m.B != 0 || m.C != 0 || !(m.A > 0) || !(m.D > 0) || inner.Empty() || outer.W() < 0 || outer.H() < 0 {
		return coverage{}, false
	}
	if inner.Min.X < outer.Min.X || inner.Min.Y < outer.Min.Y || inner.Max.X > outer.Max.X || inner.Max.Y > outer.Max.Y {
		return coverage{}, false
	}
	O, I := m.TransformRect(outer), m.TransformRect(inner)
	for _, v := range [8]float64{O.Min.X, O.Min.Y, O.Max.X, O.Max.Y, I.Min.X, I.Min.Y, I.Max.X, I.Max.Y} {
		if !(math.Abs(v) < maxCoord/2) {
			return coverage{}, false
		}
	}
	// the radii RoundRect draws, in device px
	nro, nri := ro.Normalized(outer.W(), outer.H()), ri.Normalized(inner.W(), inner.H())
	if ro.IsZero() {
		nro = CornerRadii{}
	}
	if ri.IsZero() {
		nri = CornerRadii{}
	}
	var rox, roy, rix, riy [4]float64
	for i := 0; i < 4; i++ {
		rox[i], roy[i] = nro[i].X*m.A, nro[i].Y*m.D
		rix[i], riy[i] = nri[i].X*m.A, nri[i].Y*m.D
		if !finite(rox[i]) || !finite(roy[i]) || !finite(rix[i]) || !finite(riy[i]) {
			return coverage{}, false
		}
	}
	fl := func(v float64) int { return int(math.Floor(v)) }
	ce := func(v float64) int { return int(math.Ceil(v)) }
	// corners: 0 top-left, 1 top-right, 2 bottom-right, 3 bottom-left
	topX0 := ce(math.Max(O.Min.X+rox[0], I.Min.X+rix[0]))
	topX1 := fl(math.Min(O.Max.X-rox[1], I.Max.X-rix[1]))
	botX0 := ce(math.Max(O.Min.X+rox[3], I.Min.X+rix[3]))
	botX1 := fl(math.Min(O.Max.X-rox[2], I.Max.X-rix[2]))
	leftY0 := ce(math.Max(O.Min.Y+roy[0], I.Min.Y+riy[0]))
	leftY1 := fl(math.Min(O.Max.Y-roy[3], I.Max.Y-riy[3]))
	rightY0 := ce(math.Max(O.Min.Y+roy[1], I.Min.Y+riy[1]))
	rightY1 := fl(math.Min(O.Max.Y-roy[2], I.Max.Y-riy[2]))
	ox0, oy0, ox1, oy1 := fl(O.Min.X), fl(O.Min.Y), ce(O.Max.X), ce(O.Max.Y)
	ix0, iy0, ix1, iy1 := ce(I.Min.X), ce(I.Min.Y), fl(I.Max.X), fl(I.Max.Y)
	// the pieces must not overlap: straight parts of non-negative length
	// and a hole wide enough to separate opposite bands
	if topX0 > topX1 || botX0 > botX1 || leftY0 > leftY1 || rightY0 > rightY1 || ix0 > ix1 || iy0 > iy1 {
		return coverage{}, false
	}
	pieces := [8]ringPiece{
		{r: image.Rect(ox0, oy0, topX0, leftY0)},
		{r: image.Rect(topX1, oy0, ox1, rightY0)},
		{r: image.Rect(botX1, rightY1, ox1, oy1)},
		{r: image.Rect(ox0, leftY1, botX0, oy1)},
		{r: image.Rect(topX0, oy0, topX1, iy0), kind: ringYBand, a: O.Min.Y, b: I.Min.Y},
		{r: image.Rect(botX0, iy1, botX1, oy1), kind: ringYBand, a: I.Max.Y, b: O.Max.Y},
		{r: image.Rect(ox0, leftY0, ix0, leftY1), kind: ringXBand, a: O.Min.X, b: I.Min.X},
		{r: image.Rect(ix1, rightY0, ox1, rightY1), kind: ringXBand, a: I.Max.X, b: O.Max.X},
	}
	bounds := image.Rect(ox0, oy0, ox1, oy1)
	return coverage{bounds: bounds, emit: func(box image.Rectangle, fn spanFunc) {
		// the device edges of the path, flattened once for the four
		// corners as Fill would flatten them for box
		var lines []geom.Point
		flat := false
		for i := range pieces {
			pc := &pieces[i]
			r := pc.r.Intersect(box)
			if r.Empty() {
				continue
			}
			switch pc.kind {
			case ringCorner:
				if !flat {
					flat = true
					cull := geom.Rect{Min: geom.Pt(float64(box.Min.X), float64(box.Min.Y)), Max: geom.Pt(float64(box.Max.X), float64(box.Max.Y))}
					lines = c.rlines[:0]
					flattenFill(path, m, DefaultTolerance, cull, func(a, b geom.Point) { lines = append(lines, a, b) })
					c.rlines = lines
					if c.shouldStop(len(lines) * 4) {
						return
					}
				}
				ras := &c.ras
				ras.reset(r)
				y0, y1 := float64(r.Min.Y), float64(r.Max.Y)
				for k := 0; k+1 < len(lines); k += 2 {
					a, b := lines[k], lines[k+1]
					// edges above or below the box: addLine drops them
					if a.Y <= y0 && b.Y <= y0 || a.Y >= y1 && b.Y >= y1 {
						continue
					}
					ras.addLine(a, b)
				}
				ras.render(EvenOdd, fn)
			case ringYBand:
				w := r.Dx()
				row := c.ringRow(w)
				for y := r.Min.Y; y < r.Max.Y; y++ {
					if c.shouldStop(w) {
						return
					}
					v := ringCov(float64(y), pc.a, pc.b)
					if v == 0 {
						continue
					}
					for k := range row {
						row[k] = v
					}
					fn(y, r.Min.X, row)
				}
			case ringXBand:
				w := r.Dx()
				row := c.ringRow(w)
				x0, x1 := -1, -1
				for k := range row {
					row[k] = ringCov(float64(r.Min.X+k), pc.a, pc.b)
					if row[k] != 0 {
						if x0 < 0 {
							x0 = k
						}
						x1 = k + 1
					}
				}
				if x0 < 0 {
					continue
				}
				for y := r.Min.Y; y < r.Max.Y; y++ {
					if c.shouldStop(w) {
						return
					}
					fn(y, r.Min.X+x0, row[x0:x1])
				}
			}
		}
	}}, true
}

// ringRow returns a scratch row of n coverage bytes (not shared with the
// rasterizer or the blend buffers).
func (c *Canvas) ringRow(n int) []uint8 {
	if cap(c.rbuf) < n {
		c.rbuf = make([]uint8, n)
	}
	return c.rbuf[:n]
}

// ringCov is the coverage of pixel [p, p+1) by the interval [a, b),
// rounded as the rasterizer rounds areas.
func ringCov(p, a, b float64) uint8 {
	v := overlap(p, p+1, a, b)
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 255
	}
	return uint8(float32(v)*255 + 0.5)
}
