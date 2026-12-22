package gfx

import (
	"math"

	"browser/internal/geom"
)

// maxCullDepth bounds the curve subdivision of CullCurves.
const maxCullDepth = 40

// CullCurves returns a path that covers the same area and outline as p
// inside r but is cheap to flatten: curves are split until each piece either
// misses r, and is replaced by its chord, or is no larger than a few times r.
// The chord of a piece lies in the piece's control box, so it misses r too:
// winding numbers and stroke coverage inside r are unchanged as long as r is
// grown by the stroke's reach. Arc lengths change, so callers must not use
// it before dashing. p is returned unchanged when no curve is much larger
// than r (the common case), or when r is empty or not finite.
//
// Without it a glyph at a font size of 1e8 px is flattened into thousands
// of segments per curve even though only a few pixels of it are visible
// (lab fuzz finding: 500 glyphs took 20s and allocated 17 GB to stroke).
func (p *Path) CullCurves(r geom.Rect) *Path {
	if p == nil || r.Empty() || !finite(r.Min.X) || !finite(r.Min.Y) || !finite(r.Max.X) || !finite(r.Max.Y) {
		return p
	}
	// per axis: r is often very anisotropic (text squeezed by maxWidth)
	limX, limY := 4*r.W(), 4*r.H()
	small := func(b geom.Rect) bool { return b.W() <= limX && b.H() <= limY }
	big := func(pts ...geom.Point) bool { return !small(ctrlBox(pts...)) }
	need := false
	var cur geom.Point
	i := 0
	for _, v := range p.verbs {
		switch v {
		case VerbMoveTo, VerbLineTo:
			cur = p.pts[i]
		case VerbQuadTo:
			need = need || big(cur, p.pts[i], p.pts[i+1])
			cur = p.pts[i+1]
		case VerbCubicTo:
			need = need || big(cur, p.pts[i], p.pts[i+1], p.pts[i+2])
			cur = p.pts[i+2]
		}
		if need {
			break
		}
		i += pointsPerVerb[v]
	}
	if !need {
		return p
	}

	q := &Path{}
	var quad func(p0, p1, p2 geom.Point, depth int)
	quad = func(p0, p1, p2 geom.Point, depth int) {
		b := ctrlBox(p0, p1, p2)
		switch {
		case !touches(b, r):
			q.LineTo(p2.X, p2.Y)
		case depth >= maxCullDepth || small(b):
			q.QuadTo(p1.X, p1.Y, p2.X, p2.Y)
		default:
			a, m := mid(p0, p1), mid(p1, p2)
			c := mid(a, m)
			quad(p0, a, c, depth+1)
			quad(c, m, p2, depth+1)
		}
	}
	var cubic func(p0, p1, p2, p3 geom.Point, depth int)
	cubic = func(p0, p1, p2, p3 geom.Point, depth int) {
		b := ctrlBox(p0, p1, p2, p3)
		switch {
		case !touches(b, r):
			q.LineTo(p3.X, p3.Y)
		case depth >= maxCullDepth || small(b):
			q.CubicTo(p1.X, p1.Y, p2.X, p2.Y, p3.X, p3.Y)
		default:
			a, m, c := mid(p0, p1), mid(p1, p2), mid(p2, p3)
			d, e := mid(a, m), mid(m, c)
			f := mid(d, e)
			cubic(p0, a, d, f, depth+1)
			cubic(f, e, c, p3, depth+1)
		}
	}
	i = 0
	for _, v := range p.verbs {
		switch v {
		case VerbMoveTo:
			cur = p.pts[i]
			q.MoveTo(cur.X, cur.Y)
		case VerbLineTo:
			cur = p.pts[i]
			q.LineTo(cur.X, cur.Y)
		case VerbQuadTo:
			quad(cur, p.pts[i], p.pts[i+1], 0)
			cur = p.pts[i+1]
		case VerbCubicTo:
			cubic(cur, p.pts[i], p.pts[i+1], p.pts[i+2], 0)
			cur = p.pts[i+2]
		case VerbClose:
			q.Close()
		}
		i += pointsPerVerb[v]
	}
	return q
}

func mid(a, b geom.Point) geom.Point { return geom.Point{X: (a.X + b.X) / 2, Y: (a.Y + b.Y) / 2} }

// touches reports whether the closed boxes a and b share a boundary point
// (Intersect treats boxes as half-open; a degenerate control box of a
// straight horizontal curve has zero height).
func touches(a, b geom.Rect) bool {
	return a.Min.X <= b.Max.X && b.Min.X <= a.Max.X && a.Min.Y <= b.Max.Y && b.Min.Y <= a.Max.Y
}

func ctrlBox(pts ...geom.Point) geom.Rect {
	b := geom.Rect{Min: pts[0], Max: pts[0]}
	for _, q := range pts[1:] {
		b.Min.X = math.Min(b.Min.X, q.X)
		b.Min.Y = math.Min(b.Min.Y, q.Y)
		b.Max.X = math.Max(b.Max.X, q.X)
		b.Max.Y = math.Max(b.Max.Y, q.Y)
	}
	return b
}
