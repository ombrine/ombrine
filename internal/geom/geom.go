// Package geom holds the small 2D geometry types shared by every subsystem
// (rasterizer, layout, SVG, canvas). Keep it dependency-free.
//
// Point and Rect (Min/Max corners; RectXYWH builds one from x, y, w, h)
// are in unit-agnostic float64 coordinates: CSS px in layout, user units
// in SVG and canvas. Matrix is a 2D affine transform in canvas a..f
// order, (x, y) -> (A*x + C*y + E, B*x + D*y + F), with Translate, Scale,
// Rotate, SkewX and SkewY constructors. m.Mul(n) applies n first;
// m.Then(n) applies m first.
package geom

import "math"

// Point is a 2D point in float64 user units.
type Point struct{ X, Y float64 }

func Pt(x, y float64) Point            { return Point{x, y} }
func (p Point) Add(q Point) Point       { return Point{p.X + q.X, p.Y + q.Y} }
func (p Point) Sub(q Point) Point       { return Point{p.X - q.X, p.Y - q.Y} }
func (p Point) Mul(s float64) Point     { return Point{p.X * s, p.Y * s} }
func (p Point) Dot(q Point) float64     { return p.X*q.X + p.Y*q.Y }
func (p Point) Cross(q Point) float64   { return p.X*q.Y - p.Y*q.X }
func (p Point) Len() float64            { return math.Hypot(p.X, p.Y) }
func (p Point) Eq(q Point) bool         { return p.X == q.X && p.Y == q.Y }
func (p Point) Lerp(q Point, t float64) Point {
	return Point{p.X + (q.X-p.X)*t, p.Y + (q.Y-p.Y)*t}
}

// Rect is an axis-aligned rectangle. Min is inclusive, Max exclusive.
type Rect struct{ Min, Max Point }

func RectXYWH(x, y, w, h float64) Rect { return Rect{Point{x, y}, Point{x + w, y + h}} }
func (r Rect) X() float64              { return r.Min.X }
func (r Rect) Y() float64              { return r.Min.Y }
func (r Rect) W() float64              { return r.Max.X - r.Min.X }
func (r Rect) H() float64              { return r.Max.Y - r.Min.Y }
func (r Rect) Empty() bool             { return r.Min.X >= r.Max.X || r.Min.Y >= r.Max.Y }
func (r Rect) Contains(p Point) bool {
	return p.X >= r.Min.X && p.X < r.Max.X && p.Y >= r.Min.Y && p.Y < r.Max.Y
}
func (r Rect) Translate(dx, dy float64) Rect {
	return Rect{Point{r.Min.X + dx, r.Min.Y + dy}, Point{r.Max.X + dx, r.Max.Y + dy}}
}
func (r Rect) Inset(top, right, bottom, left float64) Rect {
	return Rect{Point{r.Min.X + left, r.Min.Y + top}, Point{r.Max.X - right, r.Max.Y - bottom}}
}
func (r Rect) Intersect(s Rect) Rect {
	o := Rect{
		Point{math.Max(r.Min.X, s.Min.X), math.Max(r.Min.Y, s.Min.Y)},
		Point{math.Min(r.Max.X, s.Max.X), math.Min(r.Max.Y, s.Max.Y)},
	}
	if o.Empty() {
		return Rect{}
	}
	return o
}
func (r Rect) Union(s Rect) Rect {
	if r.Empty() {
		return s
	}
	if s.Empty() {
		return r
	}
	return Rect{
		Point{math.Min(r.Min.X, s.Min.X), math.Min(r.Min.Y, s.Min.Y)},
		Point{math.Max(r.Max.X, s.Max.X), math.Max(r.Max.Y, s.Max.Y)},
	}
}

// Matrix is a 2D affine transform in the same layout as the Canvas/SVG
// matrix(a, b, c, d, e, f):
//
//	| A C E |
//	| B D F |
//	| 0 0 1 |
type Matrix struct{ A, B, C, D, E, F float64 }

var Identity = Matrix{1, 0, 0, 1, 0, 0}

func Translate(tx, ty float64) Matrix { return Matrix{1, 0, 0, 1, tx, ty} }
func Scale(sx, sy float64) Matrix     { return Matrix{sx, 0, 0, sy, 0, 0} }
func Rotate(rad float64) Matrix {
	s, c := math.Sincos(rad)
	return Matrix{c, s, -s, c, 0, 0}
}
func SkewX(rad float64) Matrix { return Matrix{1, 0, math.Tan(rad), 1, 0, 0} }
func SkewY(rad float64) Matrix { return Matrix{1, math.Tan(rad), 0, 1, 0, 0} }

// Mul returns m×n: the transform that applies n first, then m.
func (m Matrix) Mul(n Matrix) Matrix {
	return Matrix{
		A: m.A*n.A + m.C*n.B,
		B: m.B*n.A + m.D*n.B,
		C: m.A*n.C + m.C*n.D,
		D: m.B*n.C + m.D*n.D,
		E: m.A*n.E + m.C*n.F + m.E,
		F: m.B*n.E + m.D*n.F + m.F,
	}
}

// Then returns the transform that applies m first, then n.
func (m Matrix) Then(n Matrix) Matrix { return n.Mul(m) }

func (m Matrix) Apply(p Point) Point {
	return Point{m.A*p.X + m.C*p.Y + m.E, m.B*p.X + m.D*p.Y + m.F}
}

// ApplyVec transforms a vector (ignores translation).
func (m Matrix) ApplyVec(p Point) Point { return Point{m.A*p.X + m.C*p.Y, m.B*p.X + m.D*p.Y} }

func (m Matrix) Det() float64 { return m.A*m.D - m.B*m.C }

func (m Matrix) Invert() (Matrix, bool) {
	det := m.Det()
	if det == 0 || math.IsNaN(det) || math.IsInf(det, 0) {
		return Matrix{}, false
	}
	id := 1 / det
	return Matrix{
		A: m.D * id,
		B: -m.B * id,
		C: -m.C * id,
		D: m.A * id,
		E: (m.C*m.F - m.D*m.E) * id,
		F: (m.B*m.E - m.A*m.F) * id,
	}, true
}

func (m Matrix) IsIdentity() bool { return m == Identity }

// TransformRect returns the bounding box of r after transformation.
func (m Matrix) TransformRect(r Rect) Rect {
	p := [4]Point{m.Apply(r.Min), m.Apply(Point{r.Max.X, r.Min.Y}), m.Apply(r.Max), m.Apply(Point{r.Min.X, r.Max.Y})}
	out := Rect{p[0], p[0]}
	for _, q := range p[1:] {
		out.Min.X, out.Min.Y = math.Min(out.Min.X, q.X), math.Min(out.Min.Y, q.Y)
		out.Max.X, out.Max.Y = math.Max(out.Max.X, q.X), math.Max(out.Max.Y, q.Y)
	}
	return out
}

// ScaleFactor approximates the uniform scale of m (used for flattening tolerances).
func (m Matrix) ScaleFactor() float64 { return math.Sqrt(math.Abs(m.Det())) }
